package billing_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/migrations"
)

func setupTestDB(t *testing.T) (*pgxpool.Pool, uuid.UUID, uuid.UUID, uuid.UUID) {
	t.Helper()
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

	// Clean isolation per test run
	_, err = pool.Exec(ctx, `TRUNCATE workspaces CASCADE`)
	if err != nil {
		t.Fatalf("truncate workspaces: %v", err)
	}

	wsID := uuid.New()
	appID := uuid.New()
	userID := uuid.New()
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, slug, name, is_default) VALUES ($1, $2, 'Test WS', true);
	`, wsID, "ws-"+wsID.String()[:8])
	if err != nil {
		t.Fatalf("insert workspace: %v", err)
	}
	_, err = pool.Exec(ctx, `
		INSERT INTO apps (id, workspace_id, slug, name, kind, is_default) VALUES ($1, $2, 'solomux', 'SoloMux', 'solomux', true);
	`, appID, wsID)
	if err != nil {
		t.Fatalf("insert app: %v", err)
	}
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, workspace_id, app_id, email, password_hash, system_role)
		VALUES ($1, $2, $3, 'tester@example.com', 'hash', 'owner');
	`, userID, wsID, appID)
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}

	return pool, wsID, appID, userID
}

func TestConcurrentReserveChaos(t *testing.T) {
	pool, wsID, appID, userID := setupTestDB(t)
	ctx := context.Background()
	ledger := billing.NewLedger(pool)

	// Credit $10.00
	w, err := ledger.Credit(ctx, billing.CreditInput{
		WorkspaceID:    wsID,
		AppID:          appID,
		UserID:         userID,
		AmountNanoUSD:  10 * billing.NanoUSDPerUSD,
		EntryType:      "admin_credit",
		IdempotencyKey: "init-10-usd",
	})
	if err != nil {
		t.Fatalf("credit failed: %v", err)
	}

	// Idempotent duplicate credit must not double-credit.
	wDup, err := ledger.Credit(ctx, billing.CreditInput{
		WorkspaceID:    wsID,
		AppID:          appID,
		UserID:         userID,
		AmountNanoUSD:  10 * billing.NanoUSDPerUSD,
		EntryType:      "admin_credit",
		IdempotencyKey: "init-10-usd",
	})
	if err != nil || wDup.BalanceNanoUSD != 10*billing.NanoUSDPerUSD {
		t.Fatalf("idempotent credit failed: balance=%d err=%v", wDup.BalanceNanoUSD, err)
	}

	// 100 goroutines concurrently trying to reserve $1 each on a $10 wallet.
	const workers = 100
	var (
		succeeded atomic.Int32
		insuff    atomic.Int32
		wg        sync.WaitGroup
		mu        sync.Mutex
		holds     []billing.WalletHold
	)

	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			h, err := ledger.Reserve(ctx, billing.ReserveInput{
				WorkspaceID:    wsID,
				AppID:          appID,
				UserID:         userID,
				HoldType:       billing.HoldRequest,
				AmountNanoUSD:  1 * billing.NanoUSDPerUSD,
				IdempotencyKey: fmt.Sprintf("chaos-req-%d", idx),
			})
			if err == nil {
				succeeded.Add(1)
				mu.Lock()
				holds = append(holds, h)
				mu.Unlock()
			} else if errors.Is(err, billing.ErrInsufficientBalance) {
				insuff.Add(1)
			} else {
				t.Errorf("unexpected error on goroutine %d: %v", idx, err)
			}
		}(i)
	}
	wg.Wait()

	if succeeded.Load() != 10 || insuff.Load() != 90 {
		t.Fatalf("expected 10 succeeded and 90 insufficient, got %d / %d", succeeded.Load(), insuff.Load())
	}

	if err := ledger.ReconcileWallet(ctx, w.ID); err != nil {
		t.Fatalf("reconcile after reserve: %v", err)
	}

	// Settle 5 holds at $0.40 each ($2.00 total) and release 5 holds.
	for i, h := range holds {
		if i < 5 {
			if _, err := ledger.SettleHold(ctx, h.ID, 400_000_000, "settle-"+h.ID.String()); err != nil {
				t.Fatalf("settle %d: %v", i, err)
			}
		} else {
			if _, err := ledger.ReleaseHold(ctx, h.ID); err != nil {
				t.Fatalf("release %d: %v", i, err)
			}
		}
	}

	finalWallet, err := ledger.GetWallet(ctx, wsID, appID, userID)
	if err != nil {
		t.Fatalf("get final wallet: %v", err)
	}
	if finalWallet.BalanceNanoUSD != 8*billing.NanoUSDPerUSD || finalWallet.ReservedNanoUSD != 0 {
		t.Fatalf("expected balance=8 USD reserved=0, got balance=%d reserved=%d", finalWallet.BalanceNanoUSD, finalWallet.ReservedNanoUSD)
	}
	if err := ledger.ReconcileWallet(ctx, w.ID); err != nil {
		t.Fatalf("reconcile final: %v", err)
	}
}

func TestTaskLevelHoldAndSettlement(t *testing.T) {
	pool, wsID, appID, userID := setupTestDB(t)
	ctx := context.Background()
	ledger := billing.NewLedger(pool)

	w, err := ledger.Credit(ctx, billing.CreditInput{
		WorkspaceID:    wsID,
		AppID:          appID,
		UserID:         userID,
		AmountNanoUSD:  10 * billing.NanoUSDPerUSD,
		EntryType:      "admin_credit",
		IdempotencyKey: "task-init",
	})
	if err != nil {
		t.Fatalf("credit: %v", err)
	}

	// Reserve $5.00 task budget.
	hold, err := ledger.Reserve(ctx, billing.ReserveInput{
		WorkspaceID:    wsID,
		AppID:          appID,
		UserID:         userID,
		HoldType:       billing.HoldTask,
		AmountNanoUSD:  5 * billing.NanoUSDPerUSD,
		IdempotencyKey: "task-budget-1",
	})
	if err != nil {
		t.Fatalf("reserve task: %v", err)
	}

	// Perform 10 sub-calls of $0.25 each ($2.50 total) without touching wallets table.
	for i := range 10 {
		h, err := ledger.ConsumeTaskHold(ctx, billing.ConsumeTaskHoldInput{
			HoldID:         hold.ID,
			CapabilityKind: "tool",
			CapabilitySlug: "web.search",
			RequestID:      fmt.Sprintf("sub-%d", i),
			ChargeNanoUSD:  250_000_000,
			CostNanoUSD:    100_000_000,
		})
		if err != nil {
			t.Fatalf("consume %d: %v", i, err)
		}
		hold = h
	}
	if hold.ConsumedNanoUSD != 2_500_000_000 {
		t.Fatalf("expected consumed=2.50 USD, got %d", hold.ConsumedNanoUSD)
	}

	// Attempting to consume $2.51 more must fail with ErrBudgetExceeded.
	if _, err := ledger.ConsumeTaskHold(ctx, billing.ConsumeTaskHoldInput{
		HoldID:         hold.ID,
		CapabilityKind: "model",
		CapabilitySlug: "solo-auto",
		RequestID:      "sub-overflow",
		ChargeNanoUSD:  2_510_000_000,
	}); !errors.Is(err, billing.ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded, got %v", err)
	}

	// Settle task hold using accumulated consumed_nano_usd (pass actualNanoUSD = -1).
	settled, err := ledger.SettleHold(ctx, hold.ID, -1, "settle-task-1")
	if err != nil {
		t.Fatalf("settle task hold: %v", err)
	}
	if settled.ActualNanoUSD != 2_500_000_000 {
		t.Fatalf("expected actual=2.50 USD, got %d", settled.ActualNanoUSD)
	}

	finalWallet, err := ledger.GetWallet(ctx, wsID, appID, userID)
	if err != nil {
		t.Fatalf("get wallet: %v", err)
	}
	// $10.00 - $2.50 = $7.50, reserved = 0
	if finalWallet.BalanceNanoUSD != 7_500_000_000 || finalWallet.ReservedNanoUSD != 0 {
		t.Fatalf("unexpected wallet state: %+v", finalWallet)
	}
	if err := ledger.ReconcileWallet(ctx, w.ID); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
}

func TestConcurrentRedeemCodeRace(t *testing.T) {
	pool, wsID, appID, userID := setupTestDB(t)
	ctx := context.Background()
	ledger := billing.NewLedger(pool)

	exp := time.Now().UTC().Add(time.Hour)
	rawCode, _, err := ledger.CreateRedemptionCode(ctx, wsID, appID, userID, 3*billing.NanoUSDPerUSD, 1, &exp)
	if err != nil {
		t.Fatalf("create redemption code: %v", err)
	}

	const racers = 20
	var (
		won  atomic.Int32
		lost atomic.Int32
		wg   sync.WaitGroup
	)
	for range racers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := ledger.RedeemCode(ctx, wsID, appID, userID, rawCode)
			if err == nil {
				won.Add(1)
			} else if errors.Is(err, billing.ErrRedeemInvalid) {
				lost.Add(1)
			} else {
				t.Errorf("unexpected redeem error: %v", err)
			}
		}()
	}
	wg.Wait()

	if won.Load() != 1 || lost.Load() != 19 {
		t.Fatalf("expected 1 winner and 19 losers, got %d / %d", won.Load(), lost.Load())
	}

	w, err := ledger.GetWallet(ctx, wsID, appID, userID)
	if err != nil {
		t.Fatalf("get wallet: %v", err)
	}
	if w.BalanceNanoUSD != 3*billing.NanoUSDPerUSD {
		t.Fatalf("expected 3 USD credited once, got %d", w.BalanceNanoUSD)
	}
	if err := ledger.ReconcileWallet(ctx, w.ID); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
}

func TestSettlementPreservesOtherReservations(t *testing.T) {
	pool, wsID, appID, userID := setupTestDB(t)
	ctx := context.Background()
	ledger := billing.NewLedger(pool)
	wallet, err := ledger.Credit(ctx, billing.CreditInput{
		WorkspaceID: wsID, AppID: appID, UserID: userID,
		AmountNanoUSD: 100, IdempotencyKey: "overage-credit",
	})
	if err != nil {
		t.Fatal(err)
	}

	request := billing.ReserveInput{
		WorkspaceID: wsID, AppID: appID, UserID: userID,
		AmountNanoUSD: 20, IdempotencyKey: "request-a",
	}
	first, err := ledger.Reserve(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	request.AmountNanoUSD = 70
	request.IdempotencyKey = "request-b"
	second, err := ledger.Reserve(ctx, request)
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for _, item := range []struct {
		id        uuid.UUID
		requested int64
		expected  int64
	}{
		{first.ID, 90, 30},
		{second.ID, 70, 70},
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 2 {
				settled, err := ledger.SettleHold(ctx, item.id, item.requested, "")
				if err != nil || settled.ActualNanoUSD != item.expected {
					t.Errorf("settle %s: got charge %d and error %v, want charge %d", item.id, settled.ActualNanoUSD, err, item.expected)
				}
			}
		}()
	}
	wg.Wait()

	got, err := ledger.GetWallet(ctx, wsID, appID, userID)
	if err != nil || got.BalanceNanoUSD != 0 || got.ReservedNanoUSD != 0 {
		t.Fatalf("expected zero balance and reserves, got %+v, %v", got, err)
	}
	if err := ledger.ReconcileWallet(ctx, wallet.ID); err != nil {
		t.Fatal(err)
	}
	var debits int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM ledger_entries WHERE wallet_id = $1 AND entry_type = 'settle'`, wallet.ID).Scan(&debits); err != nil || debits != 2 {
		t.Fatalf("expected one debit per hold, got %d, %v", debits, err)
	}
}

func TestMigration0008UpgradeFrom0007(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable"
	}
	ctx := context.Background()
	pool, err := db.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect test db: %v", err)
	}
	defer pool.Close()

	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	if _, err := pool.Exec(ctx, `CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW())`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	var pre []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") && e.Name() < "0008" {
			pre = append(pre, e.Name())
		}
	}
	sort.Strings(pre)
	for _, fname := range pre {
		raw, err := migrations.FS.ReadFile(fname)
		if err != nil {
			t.Fatalf("read %s: %v", fname, err)
		}
		if _, err := pool.Exec(ctx, string(raw)); err != nil {
			t.Fatalf("apply %s: %v", fname, err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, fname); err != nil {
			t.Fatalf("record %s: %v", fname, err)
		}
	}

	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("upgrade to 0008: %v", err)
	}

	var holdCols, logCols int
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM information_schema.columns WHERE table_name='wallet_holds' AND column_name IN ('pinned_pricing','intended_charge_nano_usd','undercollected_nano_usd')`).Scan(&holdCols)
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM information_schema.columns WHERE table_name='request_logs' AND column_name = 'undercollected_nano_usd'`).Scan(&logCols)
	if holdCols != 3 || logCols != 1 {
		t.Fatalf("unexpected 0008 columns: holdCols=%d logCols=%d", holdCols, logCols)
	}
}

func TestPinnedPricingAndExplicitUndercollection(t *testing.T) {
	pool, wsID, appID, userID := setupTestDB(t)
	ctx := context.Background()
	ledger := billing.NewLedger(pool)

	wallet, err := ledger.Credit(ctx, billing.CreditInput{
		WorkspaceID: wsID, AppID: appID, UserID: userID,
		AmountNanoUSD: 2_000_000, IdempotencyKey: "undercoll-seed",
	})
	if err != nil {
		t.Fatal(err)
	}

	snap := billing.PricingSnapshot{
		Kind:                   "model",
		PricingUnit:            "token",
		InputPriceNanoUSD:      1_000_000_000,
		OutputPriceNanoUSD:     2_000_000_000,
		CacheReadPriceNanoUSD:  100_000_000,
		CacheWritePriceNanoUSD: 1_250_000_000,
	}
	hold, err := ledger.Reserve(ctx, billing.ReserveInput{
		WorkspaceID: wsID, AppID: appID, UserID: userID,
		HoldType: billing.HoldRequest, AmountNanoUSD: 1_000_000,
		IdempotencyKey: "pin-hold-1", PinnedPricing: &snap,
	})
	if err != nil {
		t.Fatal(err)
	}
	if hold.PinnedPricing == nil || hold.PinnedPricing.InputPriceNanoUSD != 1_000_000_000 {
		t.Fatalf("expected pinned pricing on reserve, got %+v", hold.PinnedPricing)
	}
	// Duplicate Reserve returns original pinned pricing
	dupHold, err := ledger.Reserve(ctx, billing.ReserveInput{
		WorkspaceID: wsID, AppID: appID, UserID: userID,
		HoldType: billing.HoldRequest, AmountNanoUSD: 1_000_000,
		IdempotencyKey: "pin-hold-1",
	})
	if err != nil || dupHold.PinnedPricing == nil || dupHold.PinnedPricing.OutputPriceNanoUSD != 2_000_000_000 {
		t.Fatalf("expected pinned pricing preserved on duplicate reserve, got %+v err=%v", dupHold.PinnedPricing, err)
	}

	// Settle $0.005 against $0.002 wallet -> $0.002 actual, $0.003 undercollected
	settled, err := ledger.SettleHold(ctx, hold.ID, 5_000_000, "settle-undercoll-1")
	if err != nil {
		t.Fatal(err)
	}
	if settled.IntendedChargeNanoUSD != 5_000_000 || settled.ActualNanoUSD != 2_000_000 || settled.UndercollectedNanoUSD != 3_000_000 {
		t.Fatalf("unexpected undercollection settlement: %+v", settled)
	}

	got, err := ledger.GetWallet(ctx, wsID, appID, userID)
	if err != nil || got.BalanceNanoUSD != 0 || got.ReservedNanoUSD != 0 {
		t.Fatalf("expected 0 balance/reserved, got %+v err=%v", got, err)
	}
	if err := ledger.ReconcileWallet(ctx, wallet.ID); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	var metaRaw []byte
	if err := pool.QueryRow(ctx, `SELECT metadata FROM ledger_entries WHERE idempotency_key = 'settle-undercoll-1'`).Scan(&metaRaw); err != nil {
		t.Fatalf("query ledger metadata: %v", err)
	}
	var meta map[string]int64
	_ = json.Unmarshal(metaRaw, &meta)
	if meta["intended_charge_nano_usd"] != 5_000_000 || meta["undercollected_nano_usd"] != 3_000_000 {
		t.Fatalf("unexpected undercollection ledger metadata: %v", meta)
	}
}

func TestTaskHoldDuplicateCompleteAndRestartRecovery(t *testing.T) {
	pool, wsID, appID, userID := setupTestDB(t)
	ctx := context.Background()
	ledger := billing.NewLedger(pool)

	wallet, err := ledger.Credit(ctx, billing.CreditInput{
		WorkspaceID: wsID, AppID: appID, UserID: userID,
		AmountNanoUSD: 5_000_000, IdempotencyKey: "dup-task-seed",
	})
	if err != nil {
		t.Fatal(err)
	}

	taskHold, err := ledger.Reserve(ctx, billing.ReserveInput{
		WorkspaceID: wsID, AppID: appID, UserID: userID,
		HoldType: billing.HoldTask, AmountNanoUSD: 2_000_000,
		IdempotencyKey: "task-dup-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.ConsumeTaskHold(ctx, billing.ConsumeTaskHoldInput{
		HoldID: taskHold.ID, CapabilityKind: "tool", CapabilitySlug: "search",
		RequestID: "sub-1", ChargeNanoUSD: 300_000, CostNanoUSD: 100_000,
	}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := ledger.SettleHold(ctx, taskHold.ID, -1, "settle-task:"+taskHold.ID.String())
			if err != nil || s.ActualNanoUSD != 300_000 {
				t.Errorf("concurrent task settle failed: %+v err=%v", s, err)
			}
		}()
	}
	wg.Wait()

	// Create two expired holds simulating mid-flight worker crash:
	// 1) settling with pending_charge_nano_usd=250_000, 2) active with no charge
	crashSettling, err := ledger.Reserve(ctx, billing.ReserveInput{
		WorkspaceID: wsID, AppID: appID, UserID: userID,
		HoldType: billing.HoldRequest, AmountNanoUSD: 500_000,
		IdempotencyKey: "crash-settling",
	})
	if err != nil {
		t.Fatal(err)
	}
	crashActive, err := ledger.Reserve(ctx, billing.ReserveInput{
		WorkspaceID: wsID, AppID: appID, UserID: userID,
		HoldType: billing.HoldRequest, AmountNanoUSD: 400_000,
		IdempotencyKey: "crash-active",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE wallet_holds SET status='settling', pending_charge_nano_usd=250000, expires_at=NOW()-INTERVAL '1 minute' WHERE id=$1`, crashSettling.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE wallet_holds SET expires_at=NOW()-INTERVAL '1 minute' WHERE id=$1`, crashActive.ID); err != nil {
		t.Fatal(err)
	}

	// Simulate fresh worker process running RecoverStaleHolds
	freshLedger := billing.NewLedger(pool)
	recovered, err := freshLedger.RecoverStaleHolds(ctx)
	if err != nil || recovered != 2 {
		t.Fatalf("expected 2 recovered holds, got %d err=%v", recovered, err)
	}

	got, err := ledger.GetWallet(ctx, wsID, appID, userID)
	// 5_000_000 - 300_000 (task) - 250_000 (crashSettling) = 4_450_000, reserved = 0
	if err != nil || got.BalanceNanoUSD != 4_450_000 || got.ReservedNanoUSD != 0 {
		t.Fatalf("expected balance=4450000 reserved=0, got %+v err=%v", got, err)
	}
	if err := ledger.ReconcileWallet(ctx, wallet.ID); err != nil {
		t.Fatalf("reconcile after restart recovery: %v", err)
	}
}
