package billing_test

import (
	"context"
	"errors"
	"fmt"
	"os"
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
