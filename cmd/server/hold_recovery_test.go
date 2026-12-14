package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/capability"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/migrations"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestHoldRecoveryAcrossGatewayRestart(t *testing.T) {
	if os.Getenv("SOLOAPI_HOLD_RECOVERY_TEST_CHILD") == "1" {
		main()
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable"
	}
	pool, err := db.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatal(err)
	}

	wsID, appID := uuid.New(), uuid.New()
	slug := "restart-test-" + wsID.String()
	if err := db.WithTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO workspaces (id, slug, name) VALUES ($1, $2, 'Restart test')`, wsID, slug); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO apps (id, workspace_id, slug, name, kind, is_default)
			VALUES ($1, $2, 'solomux', 'SoloMux', 'solomux', true)`, appID, wsID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(cleanup, `DELETE FROM workspaces WHERE id = $1 AND slug = $2`, wsID, slug); err != nil {
			t.Error(err)
		}
	})
	user, session, err := auth.NewService(pool).Register(ctx, wsID, appID, "restart@example.test", "RestartTest123!", "Restart test")
	if err != nil {
		t.Fatal(err)
	}

	const startingBalance = 10_000_000
	const requestCharge = 120_000
	const consumedTaskCharge = 80_000
	ledger := billing.NewLedger(pool)
	wallet, err := ledger.Credit(ctx, billing.CreditInput{
		WorkspaceID: wsID, AppID: appID, UserID: user.UserID, AmountNanoUSD: startingBalance, IdempotencyKey: slug,
	})
	if err != nil {
		t.Fatal(err)
	}
	var taskHolds []billing.WalletHold
	for _, label := range []string{"used", "unused"} {
		hold, err := ledger.Reserve(ctx, billing.ReserveInput{
			WorkspaceID: wsID, AppID: appID, UserID: user.UserID, HoldType: billing.HoldTask,
			AmountNanoUSD: 200_000, IdempotencyKey: slug + label,
		})
		if err != nil {
			t.Fatal(err)
		}
		taskHolds = append(taskHolds, hold)
	}
	if _, err := ledger.ConsumeTaskHold(ctx, billing.ConsumeTaskHoldInput{
		HoldID: taskHolds[0].ID, RequestID: "used-task-budget", ChargeNanoUSD: consumedTaskCharge,
	}); err != nil {
		t.Fatal(err)
	}

	atUpstream := make(chan string, 2)
	sendUsage := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) != 1 {
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		switch body.Messages[0].Content {
		case "pending":
			atUpstream <- "pending"
			select {
			case <-sendUsage:
			case <-r.Context().Done():
				return
			}
		case "abandon":
			atUpstream <- "abandon"
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"recovery","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":100,"completion_tokens":20}}`)
	}))
	t.Cleanup(upstream.Close)

	master := []byte("0123456789abcdef0123456789abcdef")
	store := capability.NewStore(pool, master)
	provider, err := store.CreateProvider(ctx, capability.CreateProviderInput{
		WorkspaceID: wsID, Slug: "restart-provider", Name: "Restart provider", Protocol: "openai", BaseURL: upstream.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	model, err := store.CreateCapability(ctx, capability.CreateCapabilityInput{
		WorkspaceID: wsID, Kind: "model", Slug: "restart-model", Name: "Restart model",
		InputPriceNanoUSD: 1_000_000_000, OutputPriceNanoUSD: 1_000_000_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateRoute(ctx, model.ID, provider.ID, model.Slug, "/v1/chat/completions", 10, 100); err != nil {
		t.Fatal(err)
	}

	lan, stopGateway := startRecoveryTestGateway(t, ctx, dsn, master)
	client := &http.Client{Timeout: 10 * time.Second}
	post := func(origin, path, bearer, payload string) (int, []byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+path, strings.NewReader(payload))
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-SoloAPI-Workspace-Slug", slug)
		resp, err := client.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		return resp.StatusCode, raw, err
	}

	status, raw, err := post(lan, "/api/v1/api-keys", session, `{"name":"restart-key","daily_limit_nano_usd":3000000}`)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("create API key: %d %s %v", status, raw, err)
	}
	var key struct {
		ID  uuid.UUID `json:"id"`
		Key string    `json:"key"`
	}
	if err := json.Unmarshal(raw, &key); err != nil {
		t.Fatal(err)
	}
	chat := func(origin, content string) (int, []byte, error) {
		return post(origin, "/v1/chat/completions", key.Key,
			`{"model":"restart-model","messages":[{"role":"user","content":"`+content+`"}]}`)
	}
	if status, raw, err := chat(lan, "completed"); err != nil || status != http.StatusOK {
		t.Fatalf("completed request: %d %s %v", status, raw, err)
	}

	requestDone := make(chan struct{}, 2)
	for _, phase := range []string{"pending", "abandon"} {
		go func() {
			_, _, _ = chat(lan, phase)
			requestDone <- struct{}{}
		}()
	}
	for range 2 {
		select {
		case <-atUpstream:
		case <-ctx.Done():
			t.Fatal("requests did not reach upstream")
		}
	}

	// Make the pending request commit its usage before it can debit the wallet.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `SELECT id FROM wallets WHERE id = $1 FOR UPDATE`, wallet.ID); err != nil {
		t.Fatal(err)
	}
	close(sendUsage)
	waitRecoveryCondition(t, ctx, "durable pending request charge", func() bool {
		var count int
		err := pool.QueryRow(ctx, `SELECT count(*) FROM wallet_holds WHERE wallet_id = $1
			AND status = 'settling' AND pending_charge_nano_usd = $2`, wallet.ID, requestCharge).Scan(&count)
		return err == nil && count == 1
	})
	stopGateway()
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case <-requestDone:
		case <-ctx.Done():
			t.Fatal("old gateway requests did not exit")
		}
	}

	// Advance the abandoned request and task leases without waiting in real time.
	if _, err := pool.Exec(ctx, `UPDATE wallet_holds SET expires_at = NOW() - interval '1 second'
		WHERE wallet_id = $1 AND status = 'active'`, wallet.ID); err != nil {
		t.Fatal(err)
	}
	checkWallet := func() bool {
		got, err := ledger.GetWallet(ctx, wsID, appID, user.UserID)
		if err != nil || got.ReservedNanoUSD != 0 || got.BalanceNanoUSD != startingBalance-2*requestCharge-consumedTaskCharge {
			return false
		}
		var debits, released int
		err = pool.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM ledger_entries WHERE wallet_id = $1 AND entry_type = 'settle'),
			(SELECT count(*) FROM wallet_holds WHERE wallet_id = $1 AND status = 'released')`, wallet.ID).Scan(&debits, &released)
		return err == nil && debits == 3 && released == 2
	}

	restarted, stopRestarted := startRecoveryTestGateway(t, ctx, dsn, master)
	waitRecoveryCondition(t, ctx, "recovery to settle recorded charges and release abandoned holds", checkWallet)
	status, raw, err = post(restarted, "/v1/tasks", key.Key, `{"budget_nano_usd":2800000}`)
	if err != nil || status != http.StatusPaymentRequired || !bytes.Contains(raw, []byte("daily_limit_exceeded")) {
		t.Fatalf("restarted gateway forgot the key's spend: %d %s %v", status, raw, err)
	}
	stopRestarted()

	_, stopAgain := startRecoveryTestGateway(t, ctx, dsn, master)
	stopAgain()
	if recovered, err := billing.NewLedger(pool).RecoverStaleHolds(ctx); err != nil || recovered != 0 {
		t.Fatalf("repeating recovery found extra work: %d, %v", recovered, err)
	}
	if !checkWallet() {
		t.Fatal("another restart changed recovered debits")
	}
	if err := ledger.ReconcileWallet(ctx, wallet.ID); err != nil {
		t.Fatal(err)
	}
}

func startRecoveryTestGateway(t *testing.T, ctx context.Context, dsn string, master []byte) (string, func()) {
	t.Helper()
	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := socket.Addr().(*net.TCPAddr).Port
	origin := "http://" + socket.Addr().String()
	if err := socket.Close(); err != nil {
		t.Fatal(err)
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestHoldRecoveryAcrossGatewayRestart$")
	cmd.Env = append(os.Environ(),
		"SOLOAPI_HOLD_RECOVERY_TEST_CHILD=1", "ENV=dev", "PORT="+strconv.Itoa(port),
		"DATABASE_URL="+dsn, "PUBLIC_ORIGIN="+origin, "MASTER_ENCRYPTION_KEY="+hex.EncodeToString(master),
	)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() {
			t.Log(output.String())
		}
	})
	t.Cleanup(stop)

	client := &http.Client{Timeout: 200 * time.Millisecond}
	waitRecoveryCondition(t, ctx, "restarted gateway to become healthy", func() bool {
		resp, err := client.Get(origin + "/healthz")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	return origin, stop
}

func waitRecoveryCondition(t *testing.T, ctx context.Context, description string, condition func() bool) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for !condition() {
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", description)
		case <-ctx.Done():
			t.Fatalf("waiting for %s: %v", description, ctx.Err())
		}
	}
}
