package reference_journeys_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/account"
	"github.com/JiugeLi/soloapi/internal/analytics"
	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/capability"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/internal/gateway"
	"github.com/JiugeLi/soloapi/internal/payment"
	"github.com/JiugeLi/soloapi/migrations"
)

type slideDeck struct {
	Title  string   `json:"title"`
	Slides []string `json:"slides"`
}

func doReq(t *testing.T, h http.Handler, method, path, token string, headers map[string]string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Host = "default.local"
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// fundDeckWallet exercises the same checkout and confirmation routes used by
// the buyer and operator. Only the local manual channel is configured.
func fundDeckWallet(t *testing.T, r http.Handler, owner, buyer, key string, appID, userID uuid.UUID) uuid.UUID {
	t.Helper()
	const base = "/api/v1/payment/"
	post := func(path, token string, body any, want int) []byte {
		t.Helper()
		rec := doReq(t, r, http.MethodPost, base+path, token, nil, body)
		if rec.Code != want {
			t.Fatalf("POST %s: got %d, want %d: %s", path, rec.Code, want, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	post("accounts", owner, map[string]any{"provider": "manual", "name": "Offline demo"}, http.StatusCreated)
	raw := post("packages", owner, map[string]any{
		"app_id": appID, "name": "Deck demo credit", "credit_nano_usd": billing.NanoUSDPerUSD,
		"price_minor": 100, "currency": "USD",
	}, http.StatusCreated)
	var pkg payment.CreditPackage
	if err := json.Unmarshal(raw, &pkg); err != nil || pkg.ID == uuid.Nil || pkg.AppID != appID {
		t.Fatalf("invalid App package: %v", err)
	}

	checkout := func() payment.RechargeOrder {
		t.Helper()
		raw := post("checkout", buyer, map[string]any{
			"package_id": pkg.ID, "provider": "manual", "idempotency_key": "demo-deck-checkout",
		}, http.StatusCreated)
		var result payment.CheckoutResult
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		return result.Order
	}
	order := checkout()
	if order.ID == uuid.Nil || order.Status != "pending" || order.Provider != "manual" ||
		order.AppID != appID || order.UserID != userID || order.CreditNanoUSD != billing.NanoUSDPerUSD {
		t.Fatal("expected a pending manual order for the deck buyer")
	}
	if retry := checkout(); retry.ID != order.ID {
		t.Fatal("checkout retry created a different order")
	}

	checkBuyerOrder := func(status string) {
		t.Helper()
		rec := doReq(t, r, http.MethodGet, base+"orders/"+order.ID.String(), buyer, nil, nil)
		var result struct {
			Order payment.RechargeOrder `json:"order"`
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("buyer order lookup: %d", rec.Code)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.Order.ID != order.ID || result.Order.Status != status {
			t.Fatalf("buyer expected order %s in state %s, got %s in state %s", order.ID, status, result.Order.ID, result.Order.Status)
		}
	}
	path := "orders/" + order.ID.String() + "/mark-paid"
	confirm := map[string]any{"expected_price_minor": 100, "expected_currency": "USD"}
	post(path, buyer, confirm, http.StatusForbidden)
	post(path, owner, map[string]any{"expected_price_minor": 99, "expected_currency": "USD"}, http.StatusBadRequest)
	checkBuyerOrder("pending")
	// A pending order and rejected confirmations must not fund a task.
	denied := doReq(t, r, http.MethodPost, "/v1/tasks", key, nil, map[string]any{"budget_nano_usd": 50_000_000})
	if denied.Code != http.StatusPaymentRequired || !bytes.Contains(denied.Body.Bytes(), []byte("insufficient_balance")) {
		t.Fatalf("unfunded task: %d %s", denied.Code, denied.Body.String())
	}
	for range 2 {
		var paid payment.RechargeOrder
		raw := post(path, owner, confirm, http.StatusOK)
		if err := json.Unmarshal(raw, &paid); err != nil || paid.ID != order.ID || paid.Status != "paid" {
			t.Fatalf("expected the same paid order after confirmation: %v", err)
		}
	}
	checkBuyerOrder("paid")
	return order.ID
}

func TestReferenceJourneys_SoloPPTAndSecondTextApp(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable"
	}
	ctx := context.Background()
	pool, err := db.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect test db: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("migrate test db: %v", err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE workspaces CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	masterKey := []byte("0123456789abcdef0123456789abcdef")
	authSvc := auth.NewService(pool)
	ledger := billing.NewLedger(pool)
	acc := account.NewHandler(pool)
	rt := account.NewRuntimeHandler(pool, authSvc, ledger)
	capStore := capability.NewStore(pool, masterKey)
	writer := analytics.NewWriter(pool)
	gw := gateway.NewHandler(pool, capStore, ledger, writer, masterKey)

	r := chi.NewRouter()
	r.Use(authSvc.WorkspaceMiddleware)
	authSvc.RegisterRoutes(r)
	ledger.RegisterRoutes(r, authSvc)
	payment.NewService(pool, ledger, masterKey).RegisterRoutes(r, authSvc)
	acc.RegisterRoutes(r, authSvc)
	rt.RegisterRoutes(r)
	capStore.RegisterRoutes(r, authSvc)
	writer.RegisterRoutes(r, authSvc)
	gw.RegisterRoutes(r, authSvc)

	// Deterministic offline synthetic upstream provider.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		bodyStr := string(raw)
		w.Header().Set("Content-Type", "application/json")

		switch {
		case bytes.Contains(raw, []byte("outline")):
			_, _ = io.WriteString(w, `{"id":"chatcmpl-outline","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"1. Problem\n2. Solution"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":500,"total_tokens":1500}}`)
		case bytes.Contains(raw, []byte("slides")):
			deckJSON, _ := json.Marshal(slideDeck{
				Title:  "SoloAPI Reference Deck",
				Slides: []string{"Slide 1: Problem", "Slide 2: Solution"},
			})
			resp := map[string]any{
				"id":     "chatcmpl-slides",
				"object": "chat.completion",
				"choices": []map[string]any{{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": string(deckJSON)},
					"finish_reason": "stop",
				}},
				"usage": map[string]any{"prompt_tokens": 2000, "completion_tokens": 1000, "total_tokens": 3000},
			}
			_ = json.NewEncoder(w).Encode(resp)
		default:
			_ = bodyStr
			_, _ = io.WriteString(w, `{"id":"chatcmpl-text","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"Concise summary."},"finish_reason":"stop"}],"usage":{"prompt_tokens":500,"completion_tokens":250,"total_tokens":750}}`)
		}
	}))
	defer upstream.Close()

	// 1. Bootstrap installation owner + workspace + provider + metered model
	initRec := doReq(t, r, http.MethodPost, "/api/v1/setup/init", "", nil, map[string]any{
		"workspace_name": "Reference WS",
		"workspace_slug": "ref-ws",
		"email":          "owner@ref.test",
		"password":       "StrongPass123!",
		"display_name":   "Owner",
	})
	if initRec.Code != http.StatusCreated {
		t.Fatalf("setup init: %d %s", initRec.Code, initRec.Body.String())
	}
	var initRes auth.SetupInitResult
	_ = json.Unmarshal(initRec.Body.Bytes(), &initRes)

	provRec := doReq(t, r, http.MethodPost, "/api/v1/providers", initRes.Token, nil, map[string]any{
		"slug":     "mock-openai",
		"name":     "Mock OpenAI",
		"protocol": "openai",
		"base_url": upstream.URL,
		"api_key":  "sk-mock-upstream",
	})
	if provRec.Code != http.StatusCreated {
		t.Fatalf("create provider: %d %s", provRec.Code, provRec.Body.String())
	}
	var prov capability.Provider
	_ = json.Unmarshal(provRec.Body.Bytes(), &prov)

	// $1.00 / 1M input tokens, $2.00 / 1M output tokens
	capRec := doReq(t, r, http.MethodPost, "/api/v1/capabilities", initRes.Token, nil, map[string]any{
		"kind":                  "model",
		"slug":                  "ref-model",
		"name":                  "Reference Model",
		"input_price_nano_usd":  1_000_000_000,
		"output_price_nano_usd": 2_000_000_000,
	})
	if capRec.Code != http.StatusCreated {
		t.Fatalf("create capability: %d %s", capRec.Code, capRec.Body.String())
	}
	var capItem capability.Capability
	_ = json.Unmarshal(capRec.Body.Bytes(), &capItem)

	routeRec := doReq(t, r, http.MethodPost, "/api/v1/capabilities/"+capItem.ID.String()+"/routes", initRes.Token, nil, map[string]any{
		"provider_id":    prov.ID.String(),
		"upstream_model": "mock-gpt",
		"upstream_path":  "/v1/chat/completions",
		"priority":       10,
	})
	if routeRec.Code != http.StatusCreated {
		t.Fatalf("create route: %d %s", routeRec.Code, routeRec.Body.String())
	}

	// =========================================================================
	// Journey A: App 1 — SoloPPT-inspired multi-call task + artifact validation
	// =========================================================================
	app1Rec := doReq(t, r, http.MethodPost, "/api/v1/workspaces/"+initRes.WorkspaceID.String()+"/apps", initRes.Token, nil, map[string]any{
		"slug": "soloppt-demo",
		"name": "SoloPPT Demo",
	})
	if app1Rec.Code != http.StatusCreated {
		t.Fatalf("create app1: %d %s", app1Rec.Code, app1Rec.Body.String())
	}
	var app1 struct {
		ID uuid.UUID `json:"id"`
	}
	_ = json.Unmarshal(app1Rec.Body.Bytes(), &app1)

	// Register end-user in App 1, create API key, and purchase $1.00 of test credit.
	reg1 := doReq(t, r, http.MethodPost, "/api/v1/auth/register", "", nil, map[string]any{
		"app_id":       app1.ID.String(),
		"email":        "alice@example.com",
		"password":     "AlicePass123!",
		"display_name": "Alice",
	})
	if reg1.Code != http.StatusCreated {
		t.Fatalf("register app1 user: %d %s", reg1.Code, reg1.Body.String())
	}
	var user1 struct {
		Token string `json:"token"`
		User  struct {
			ID uuid.UUID `json:"user_id"`
		} `json:"user"`
	}
	_ = json.Unmarshal(reg1.Body.Bytes(), &user1)

	key1Rec := doReq(t, r, http.MethodPost, "/api/v1/api-keys", user1.Token, nil, map[string]any{
		"name": "soloppt-key",
	})
	if key1Rec.Code != http.StatusCreated {
		t.Fatalf("create app1 key: %d %s", key1Rec.Code, key1Rec.Body.String())
	}
	var key1 struct {
		Key string `json:"key"`
	}
	_ = json.Unmarshal(key1Rec.Body.Bytes(), &key1)

	orderID := fundDeckWallet(t, r, initRes.Token, user1.Token, key1.Key, app1.ID, user1.User.ID)

	// Create Task with $0.05 budget
	taskRec := doReq(t, r, http.MethodPost, "/v1/tasks", key1.Key, nil, map[string]any{
		"budget_nano_usd": 50_000_000,
	})
	if taskRec.Code != http.StatusCreated {
		t.Fatalf("create task: %d %s", taskRec.Code, taskRec.Body.String())
	}
	var taskRes struct {
		TaskID string `json:"task_id"`
	}
	_ = json.Unmarshal(taskRec.Body.Bytes(), &taskRes)
	taskHdr := map[string]string{"X-SoloAPI-Task-Id": taskRes.TaskID}

	// Call 1: Outline (1000 in + 500 out = 2,000,000 nano-USD)
	c1 := doReq(t, r, http.MethodPost, "/v1/chat/completions", key1.Key, taskHdr, map[string]any{
		"model":    "ref-model",
		"messages": []map[string]any{{"role": "user", "content": "generate outline"}},
	})
	if c1.Code != http.StatusOK {
		t.Fatalf("outline call: %d %s", c1.Code, c1.Body.String())
	}

	// Call 2: Slides (2000 in + 1000 out = 4,000,000 nano-USD)
	c2 := doReq(t, r, http.MethodPost, "/v1/chat/completions", key1.Key, taskHdr, map[string]any{
		"model":    "ref-model",
		"messages": []map[string]any{{"role": "user", "content": "generate slides"}},
	})
	if c2.Code != http.StatusOK {
		t.Fatalf("slides call: %d %s", c2.Code, c2.Body.String())
	}
	var chatResp struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(c2.Body.Bytes(), &chatResp); err != nil || len(chatResp.Choices) == 0 {
		t.Fatalf("decode slides response: %v body=%s", err, c2.Body.String())
	}
	html, err := renderDeck(chatResp.Choices[0].Message.Content)
	if err != nil {
		t.Fatalf("expected valid slide deck artifact, got: %v", err)
	}

	// Concurrent replay of task completion must settle exactly once (6,000,000 nano-USD)
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := doReq(t, r, http.MethodPost, "/v1/tasks/"+taskRes.TaskID+"/complete", key1.Key, nil, nil)
			if rec.Code != http.StatusOK {
				t.Errorf("concurrent complete failed: %d %s", rec.Code, rec.Body.String())
			}
		}()
	}
	wg.Wait()

	if t.Failed() {
		return
	}
	downloads := httptest.NewServer(deckDownload(authSvc, initRes.WorkspaceID, app1.ID, user1.User.ID, taskRes.TaskID, html))
	defer downloads.Close()
	fetchDeck(t, downloads, taskRes.TaskID, "", http.StatusUnauthorized)
	fetchDeck(t, downloads, uuid.NewString(), user1.Token, http.StatusNotFound)
	_, otherSession, err := authSvc.Register(ctx, initRes.WorkspaceID, app1.ID, "bob@example.com", "BobPass123!", "Bob")
	if err != nil {
		t.Fatal(err)
	}
	fetchDeck(t, downloads, taskRes.TaskID, otherSession, http.StatusNotFound)
	saved := fetchDeck(t, downloads, taskRes.TaskID, user1.Token, http.StatusOK)
	saveAndCheckDeck(t, saved)
	if !bytes.Equal(saved, fetchDeck(t, downloads, taskRes.TaskID, user1.Token, http.StatusOK)) {
		t.Fatal("repeat download changed the artifact")
	}

	w1, err := ledger.GetWallet(ctx, initRes.WorkspaceID, app1.ID, user1.User.ID)
	if err != nil {
		t.Fatalf("get app1 wallet: %v", err)
	}
	wantApp1Balance := billing.NanoUSDPerUSD - 6_000_000
	if w1.BalanceNanoUSD != wantApp1Balance || w1.ReservedNanoUSD != 0 {
		t.Fatalf("app1 wallet mismatch: got balance=%d reserved=%d, want balance=%d reserved=0",
			w1.BalanceNanoUSD, w1.ReservedNanoUSD, wantApp1Balance)
	}
	if err := ledger.ReconcileWallet(ctx, w1.ID); err != nil {
		t.Fatalf("reconcile app1 wallet: %v", err)
	}

	// =========================================================================
	// Journey B: App 2 — Single-request text service + same-email isolation
	// =========================================================================
	app2Rec := doReq(t, r, http.MethodPost, "/api/v1/workspaces/"+initRes.WorkspaceID.String()+"/apps", initRes.Token, nil, map[string]any{
		"slug": "quick-text-demo",
		"name": "Quick Text Demo",
	})
	if app2Rec.Code != http.StatusCreated {
		t.Fatalf("create app2: %d %s", app2Rec.Code, app2Rec.Body.String())
	}
	var app2 struct {
		ID uuid.UUID `json:"id"`
	}
	_ = json.Unmarshal(app2Rec.Body.Bytes(), &app2)

	// Same email "alice@example.com" in App 2 is an independent user & wallet.
	reg2 := doReq(t, r, http.MethodPost, "/api/v1/auth/register", "", nil, map[string]any{
		"app_id":       app2.ID.String(),
		"email":        "alice@example.com",
		"password":     "AliceApp2Pass123!",
		"display_name": "Alice App 2",
	})
	if reg2.Code != http.StatusCreated {
		t.Fatalf("register app2 user: %d %s", reg2.Code, reg2.Body.String())
	}
	var user2 struct {
		Token string `json:"token"`
		User  struct {
			ID uuid.UUID `json:"user_id"`
		} `json:"user"`
	}
	_ = json.Unmarshal(reg2.Body.Bytes(), &user2)
	if user2.User.ID == user1.User.ID {
		t.Fatal("expected distinct user IDs across Apps for the same email")
	}

	if rec := doReq(t, r, http.MethodGet, "/api/v1/payment/orders/"+orderID.String(), user2.Token, nil, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("App 2 should not see App 1 order, got %d", rec.Code)
	}
	fetchDeck(t, downloads, taskRes.TaskID, user2.Token, http.StatusNotFound)

	key2Rec := doReq(t, r, http.MethodPost, "/api/v1/api-keys", user2.Token, nil, map[string]any{
		"name": "text-key",
	})
	if key2Rec.Code != http.StatusCreated {
		t.Fatalf("create app2 key: %d %s", key2Rec.Code, key2Rec.Body.String())
	}
	var key2 struct {
		Key string `json:"key"`
	}
	_ = json.Unmarshal(key2Rec.Body.Bytes(), &key2)

	if _, err := ledger.Credit(ctx, billing.CreditInput{
		WorkspaceID:    initRes.WorkspaceID,
		AppID:          app2.ID,
		UserID:         user2.User.ID,
		AmountNanoUSD:  billing.NanoUSDPerUSD,
		EntryType:      "admin_credit",
		IdempotencyKey: "test-credit-app2",
	}); err != nil {
		t.Fatalf("topup app2: %v", err)
	}

	// Cross-App isolation: App 2 key cannot use App 1's task ID.
	crossRec := doReq(t, r, http.MethodPost, "/v1/chat/completions", key2.Key, taskHdr, map[string]any{
		"model":    "ref-model",
		"messages": []map[string]any{{"role": "user", "content": "hijack task"}},
	})
	if crossRec.Code == http.StatusOK {
		t.Fatalf("expected App 2 key using App 1 task to be denied, got 200")
	}

	// Single-request text service call in App 2 (500 in + 250 out = 1,000,000 nano-USD)
	textRec := doReq(t, r, http.MethodPost, "/v1/chat/completions", key2.Key, nil, map[string]any{
		"model":    "ref-model",
		"messages": []map[string]any{{"role": "user", "content": "summarize"}},
	})
	if textRec.Code != http.StatusOK {
		t.Fatalf("app2 text call: %d %s", textRec.Code, textRec.Body.String())
	}

	w2, err := ledger.GetWallet(ctx, initRes.WorkspaceID, app2.ID, user2.User.ID)
	if err != nil {
		t.Fatalf("get app2 wallet: %v", err)
	}
	wantApp2Balance := billing.NanoUSDPerUSD - 1_000_000
	if w2.BalanceNanoUSD != wantApp2Balance || w2.ReservedNanoUSD != 0 {
		t.Fatalf("app2 wallet mismatch: got balance=%d reserved=%d, want balance=%d reserved=0",
			w2.BalanceNanoUSD, w2.ReservedNanoUSD, wantApp2Balance)
	}
	if err := ledger.ReconcileWallet(ctx, w2.ID); err != nil {
		t.Fatalf("reconcile app2 wallet: %v", err)
	}

	flushCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	writer.Close(flushCtx)

	// Match the order credit and the task debit through the buyer's wallet.
	var credits int
	var funded int64
	err = pool.QueryRow(ctx, `
		SELECT count(*), COALESCE(sum(amount_nano_usd),0)
		FROM ledger_entries WHERE wallet_id=$1 AND entry_type='recharge'
		AND reference_type='recharge_order' AND reference_id=$2`, w1.ID, orderID.String()).Scan(&credits, &funded)
	if err != nil {
		t.Fatal(err)
	}
	if credits != 1 || funded != billing.NanoUSDPerUSD {
		t.Fatalf("order %s: %d recharge entries totaling %d", orderID, credits, funded)
	}
	// The same task ID must identify both metered calls and one settled hold.
	var calls, debits int
	var charges, debit int64
	err = pool.QueryRow(ctx, `
		SELECT count(*), COALESCE(sum(charge_nano_usd),0)
		FROM request_logs WHERE task_id=$1 AND app_id=$2 AND user_id=$3 AND status_code=200`,
		taskRes.TaskID, app1.ID, user1.User.ID).Scan(&calls, &charges)
	if err != nil {
		t.Fatal(err)
	}
	err = pool.QueryRow(ctx, `
		SELECT count(*), COALESCE(sum(amount_nano_usd),0)
		FROM ledger_entries WHERE wallet_id=$1 AND entry_type='settle'
		AND reference_type='wallet_hold' AND reference_id=$2`, w1.ID, taskRes.TaskID).Scan(&debits, &debit)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || charges != 6_000_000 || debits != 1 || debit != -charges {
		t.Fatalf("task %s: %d calls charged %d, %d settlements totaling %d", taskRes.TaskID, calls, charges, debits, debit)
	}
	t.Logf("order %s: %d credit of %d nano-USD, wallet %s balance %d", orderID, credits, funded, w1.ID, w1.BalanceNanoUSD)
	t.Logf("task %s: %d calls, %d debit of %d nano-USD, two verified downloads", taskRes.TaskID, calls, debits, -debit)
}
