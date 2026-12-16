package analytics_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JiugeLi/soloapi/internal/account"
	"github.com/JiugeLi/soloapi/internal/analytics"
	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/migrations"
)

func setupAnalyticsDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	pool, err := db.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect test db: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE workspaces, request_log_outbox CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	return pool
}

func doAnalyticsJSON(t *testing.T, h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestDurableWriterZeroDropsUnderSaturationAndOutboxReplay(t *testing.T) {
	pool := setupAnalyticsDB(t)
	ctx := context.Background()

	wsID := uuid.New()
	appID := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO workspaces (id, slug, name, is_default) VALUES ($1, 'obs-ws', 'OBS WS', true)`, wsID); err != nil {
		t.Fatalf("insert ws: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO apps (id, workspace_id, slug, name, kind) VALUES ($1, $2, 'solomux', 'SoloMux', 'solomux')`, appID, wsID); err != nil {
		t.Fatalf("insert app: %v", err)
	}

	writer := analytics.NewWriterWithBuffer(pool, 2)
	defer writer.Close(ctx)

	const total = 60
	var wg sync.WaitGroup
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			writer.Enqueue(analytics.RequestLog{
				RequestID:      fmt.Sprintf("req-sat-%03d", idx),
				WorkspaceID:    wsID,
				AppID:          appID,
				CapabilityKind: "model",
				CapabilitySlug: "gpt-4o",
				ProviderSlug:   "openai",
				Protocol:       "openai",
				StatusCode:     200,
				LatencyMS:      25,
				TTFBMS:         10,
				InputTokens:    100,
				OutputTokens:   50,
				ChargeNanoUSD:  1_000_000,
				CostNanoUSD:    400_000,
			})
		}(i)
	}
	wg.Wait()

	if err := writer.Flush(ctx); err != nil {
		t.Fatalf("flush: %v", err)
	}

	stats := writer.Stats()
	if stats.OverflowWrites == 0 {
		t.Fatalf("expected overflow fallback writes under buffer=2 saturation, got %+v", stats)
	}

	var count int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM request_logs WHERE workspace_id = $1`, wsID).Scan(&count); err != nil {
		t.Fatalf("count request_logs: %v", err)
	}
	if count != total {
		t.Fatalf("expected %d persisted logs with 0 drops, got %d (stats=%+v)", total, count, stats)
	}

	// Simulate two rows stuck in request_log_outbox (one new, one duplicate request_id).
	dupEntry := analytics.RequestLog{
		ID:             uuid.New(),
		RequestID:      "req-sat-000",
		WorkspaceID:    wsID,
		AppID:          appID,
		CapabilityKind: "model",
		CapabilitySlug: "gpt-4o",
		StatusCode:     200,
		ChargeNanoUSD:  1_000_000,
		CostNanoUSD:    400_000,
		CreatedAt:      time.Now().UTC(),
	}
	newEntry := analytics.RequestLog{
		ID:             uuid.New(),
		RequestID:      "req-outbox-replay-1",
		WorkspaceID:    wsID,
		AppID:          appID,
		CapabilityKind: "tool",
		CapabilitySlug: "web-search",
		StatusCode:     200,
		ChargeNanoUSD:  2_500_000,
		CostNanoUSD:    500_000,
		CreatedAt:      time.Now().UTC(),
	}
	for _, entry := range []analytics.RequestLog{dupEntry, newEntry} {
		raw, _ := json.Marshal(entry)
		if _, err := pool.Exec(ctx, `
			INSERT INTO request_log_outbox (id, request_id, payload, next_retry_at)
			VALUES ($1, $2, $3, NOW() - INTERVAL '1 second')
		`, uuid.New(), entry.RequestID, raw); err != nil {
			t.Fatalf("insert outbox: %v", err)
		}
	}

	replayed, err := writer.DrainOutbox(ctx)
	if err != nil {
		t.Fatalf("drain outbox: %v", err)
	}
	if replayed != 2 {
		t.Fatalf("expected 2 outbox entries drained (1 new + 1 idempotent dup), got %d", replayed)
	}

	var outboxRem int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM request_log_outbox`).Scan(&outboxRem); err != nil {
		t.Fatalf("count outbox: %v", err)
	}
	if outboxRem != 0 {
		t.Fatalf("expected empty outbox after drain, got %d", outboxRem)
	}
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM request_logs WHERE workspace_id = $1`, wsID).Scan(&count); err != nil {
		t.Fatalf("recount request_logs: %v", err)
	}
	if count != total+1 {
		t.Fatalf("expected %d rows after outbox replay without duplicate, got %d", total+1, count)
	}
}

func TestHourlyRollupsIdempotentRebuildAndMultiCurrencyOverview(t *testing.T) {
	pool := setupAnalyticsDB(t)
	ctx := context.Background()

	authSvc := auth.NewService(pool)
	ledger := billing.NewLedger(pool)
	acctHandler := account.NewHandler(pool)
	writer := analytics.NewWriter(pool)
	defer writer.Close(ctx)

	r := chi.NewRouter()
	r.Use(authSvc.WorkspaceMiddleware)
	authSvc.RegisterRoutes(r)
	acctHandler.RegisterRoutes(r, authSvc)
	writer.RegisterRoutes(r, authSvc)

	initRec := doAnalyticsJSON(t, r, http.MethodPost, "/api/v1/setup/init", "", map[string]any{
		"email":          "owner-obs@soloapi.test",
		"password":       "OwnerPass123!",
		"display_name":   "Owner OBS",
		"workspace_slug": "obs-main",
		"workspace_name": "OBS Main",
	})
	if initRec.Code != http.StatusCreated {
		t.Fatalf("system init: %d %s", initRec.Code, initRec.Body.String())
	}
	var initRes auth.SetupInitResult
	if err := json.Unmarshal(initRec.Body.Bytes(), &initRes); err != nil {
		t.Fatalf("decode init res: %v", err)
	}

	wsID := initRes.WorkspaceID
	appID := initRes.AppID
	userID := initRes.UserID

	// Fund wallet and settle two exact charges so ledger_entries(entry_type='settle') reconciles with request_logs.
	if _, err := ledger.Credit(ctx, billing.CreditInput{
		WorkspaceID:    wsID,
		AppID:          appID,
		UserID:         userID,
		AmountNanoUSD:  100_000_000,
		EntryType:      "admin_credit",
		IdempotencyKey: "seed-fund",
		ReferenceType:  "seed",
		ReferenceID:    "seed",
	}); err != nil {
		t.Fatalf("seed fund: %v", err)
	}
	hold1, err := ledger.Reserve(ctx, billing.ReserveInput{
		WorkspaceID:    wsID,
		AppID:          appID,
		UserID:         userID,
		HoldType:       billing.HoldRequest,
		AmountNanoUSD:  10_000_000,
		IdempotencyKey: "obs-op-1",
	})
	if err != nil {
		t.Fatalf("reserve 1: %v", err)
	}
	if _, err := ledger.SettleHold(ctx, hold1.ID, 6_000_000, "obs-settle-1"); err != nil {
		t.Fatalf("settle 1: %v", err)
	}
	hold2, err := ledger.Reserve(ctx, billing.ReserveInput{
		WorkspaceID:    wsID,
		AppID:          appID,
		UserID:         userID,
		HoldType:       billing.HoldRequest,
		AmountNanoUSD:  4_000_000,
		IdempotencyKey: "obs-op-2",
	})
	if err != nil {
		t.Fatalf("reserve 2: %v", err)
	}
	if _, err := ledger.SettleHold(ctx, hold2.ID, 4_000_000, "obs-settle-2"); err != nil {
		t.Fatalf("settle 2: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Minute)
	writer.Enqueue(analytics.RequestLog{
		RequestID:      "req-rollup-1",
		WorkspaceID:    wsID,
		AppID:          appID,
		UserID:         &userID,
		CapabilityKind: "model",
		CapabilitySlug: "gpt-4o",
		ProviderSlug:   "openai",
		StatusCode:     200,
		InputTokens:    200,
		OutputTokens:   100,
		ChargeNanoUSD:  6_000_000,
		CostNanoUSD:    2_000_000,
		CostKnown:      true,
		CreatedAt:      now,
	})
	if err := writer.Flush(ctx); err != nil {
		t.Fatalf("flush 1: %v", err)
	}

	// Late record for earlier time arrives before rebuild.
	writer.Enqueue(analytics.RequestLog{
		RequestID:             "req-rollup-late-2",
		WorkspaceID:           wsID,
		AppID:                 appID,
		UserID:                &userID,
		CapabilityKind:        "model",
		CapabilitySlug:        "gpt-4o",
		ProviderSlug:          "openai",
		StatusCode:            200,
		InputTokens:           150,
		OutputTokens:          80,
		ChargeNanoUSD:         4_000_000,
		UndercollectedNanoUSD: 500_000,
		CostNanoUSD:           1_500_000,
		CostKnown:             true,
		CreatedAt:             now.Add(-2 * time.Minute),
	})
	if err := writer.Flush(ctx); err != nil {
		t.Fatalf("flush 2: %v", err)
	}

	// Trigger rebuild twice via HTTP to verify idempotency and reconciliation against ledger_entries.
	var firstRebuild, secondRebuild analytics.RollupRebuildResult
	for i := 0; i < 2; i++ {
		rbRec := doAnalyticsJSON(t, r, http.MethodPost, "/api/v1/analytics/rollups/rebuild", initRes.Token, map[string]any{
			"workspace_id": wsID.String(),
		})
		if rbRec.Code != http.StatusOK {
			t.Fatalf("rebuild %d: %d %s", i, rbRec.Code, rbRec.Body.String())
		}
		if i == 0 {
			_ = json.Unmarshal(rbRec.Body.Bytes(), &firstRebuild)
		} else {
			_ = json.Unmarshal(rbRec.Body.Bytes(), &secondRebuild)
		}
	}
	if firstRebuild != secondRebuild {
		t.Fatalf("expected idempotent rebuild, first=%+v second=%+v", firstRebuild, secondRebuild)
	}
	if firstRebuild.TotalRequests != 2 || firstRebuild.TotalChargeNanoUSD != 10_000_000 ||
		firstRebuild.TotalUndercollectedNano != 500_000 || firstRebuild.TotalCostNanoUSD != 3_500_000 ||
		firstRebuild.TotalProfitNanoUSD != 6_500_000 || firstRebuild.LedgerSettledNanoUSD != 10_000_000 ||
		firstRebuild.ReconciledDiffNanoUSD != 0 {
		t.Fatalf("unexpected rebuild reconciliation result: %+v", firstRebuild)
	}

	// Seed multi-currency paid orders (USD + CNY) and confirmed partial/full refunds.
	usdOrder := uuid.New()
	cnyPaid := uuid.New()
	cnyRefunded := uuid.New()
	pendingIgnored := uuid.New()
	if _, err := pool.Exec(ctx, `
		INSERT INTO recharge_orders (
			id, order_no, workspace_id, app_id, user_id, provider,
			credit_nano_usd, price_minor, currency, status, refunded_minor, refund_status, paid_at
		) VALUES
			($1, 'ORD-USD-1', $5, $6, $7, 'stripe', 20000000000, 2000, 'USD', 'paid', 500, 'partial', NOW()),
			($2, 'ORD-CNY-1', $5, $6, $7, 'wechat_pay', 10000000000, 5000, 'CNY', 'paid', 0, 'none', NOW()),
			($3, 'ORD-CNY-2', $5, $6, $7, 'wechat_pay', 2000000000, 1000, 'cny', 'refunded', 1000, 'confirmed', NOW()),
			($4, 'ORD-PENDING', $5, $6, $7, 'stripe', 5000000000, 500, 'USD', 'pending', 0, 'none', NULL)
	`, usdOrder, cnyPaid, cnyRefunded, pendingIgnored, wsID, appID, userID); err != nil {
		t.Fatalf("insert orders: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO payment_refunds (
			id, order_id, workspace_id, app_id, provider, operation_key, amount_minor, currency, status, confirmed_at
		) VALUES
			($1, $2, $5, $6, 'stripe', 'ref-usd-1', 500, 'USD', 'confirmed', NOW()),
			($3, $4, $5, $6, 'wechat_pay', 'ref-cny-1', 1000, 'CNY', 'confirmed', NOW())
	`, uuid.New(), usdOrder, uuid.New(), cnyRefunded, wsID, appID); err != nil {
		t.Fatalf("insert refunds: %v", err)
	}

	ovRec := doAnalyticsJSON(t, r, http.MethodGet, "/api/v1/analytics/overview?workspace_id="+wsID.String(), initRes.Token, nil)
	if ovRec.Code != http.StatusOK {
		t.Fatalf("overview: %d %s", ovRec.Code, ovRec.Body.String())
	}
	var ov struct {
		PaidOrders              int64             `json:"paid_orders"`
		RevenueMinor            int64             `json:"revenue_minor"`
		TotalRequests           int64             `json:"total_requests"`
		TotalChargeNanoUSD      int64             `json:"total_charge_nano_usd"`
		TotalUndercollectedNano int64             `json:"total_undercollected_nano_usd"`
		TotalCostNanoUSD        int64             `json:"total_cost_nano_usd"`
		TotalProfitNanoUSD      int64             `json:"total_profit_nano_usd"`
		LedgerSettledNanoUSD    int64             `json:"ledger_settled_nano_usd"`
		UnknownCostRequests     int64             `json:"unknown_cost_requests"`
		CostComplete            bool              `json:"cost_complete"`
		Formulas                map[string]string `json:"formulas"`
		CurrencyRevenues        []struct {
			Currency          string `json:"currency"`
			PaidOrders        int64  `json:"paid_orders"`
			RefundCount       int64  `json:"refund_count"`
			GrossPaymentMinor int64  `json:"gross_payment_minor"`
			RefundedMinor     int64  `json:"refunded_minor"`
			NetRevenueMinor   int64  `json:"net_revenue_minor"`
		} `json:"currency_revenues"`
	}
	if err := json.Unmarshal(ovRec.Body.Bytes(), &ov); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	if ov.PaidOrders != 3 || ov.RevenueMinor != 0 {
		t.Fatalf("expected 3 non-pending paid/refunded orders and 0 mixed-currency revenue_minor, got paid=%d rev=%d", ov.PaidOrders, ov.RevenueMinor)
	}
	if len(ov.CurrencyRevenues) != 2 {
		t.Fatalf("expected 2 currency breakdown entries (CNY, USD), got %+v", ov.CurrencyRevenues)
	}
	cny := ov.CurrencyRevenues[0]
	usd := ov.CurrencyRevenues[1]
	if cny.Currency != "CNY" || cny.PaidOrders != 2 || cny.RefundCount != 1 || cny.GrossPaymentMinor != 6000 || cny.RefundedMinor != 1000 || cny.NetRevenueMinor != 5000 {
		t.Fatalf("unexpected CNY revenue row: %+v", cny)
	}
	if usd.Currency != "USD" || usd.PaidOrders != 1 || usd.RefundCount != 1 || usd.GrossPaymentMinor != 2000 || usd.RefundedMinor != 500 || usd.NetRevenueMinor != 1500 {
		t.Fatalf("unexpected USD revenue row: %+v", usd)
	}
	if ov.TotalRequests != 2 || ov.TotalChargeNanoUSD != 10_000_000 || ov.TotalUndercollectedNano != 500_000 ||
		ov.TotalCostNanoUSD != 3_500_000 || ov.TotalProfitNanoUSD != 6_500_000 || ov.LedgerSettledNanoUSD != 10_000_000 ||
		ov.UnknownCostRequests != 0 || !ov.CostComplete {
		t.Fatalf("unexpected usage totals: %+v", ov)
	}
	if len(ov.Formulas) < 3 {
		t.Fatalf("expected documented formulas, got %+v", ov.Formulas)
	}
}

func TestUnknownCostExposedInLogsRollupsAndOverview(t *testing.T) {
	pool := setupAnalyticsDB(t)
	ctx := context.Background()

	authSvc := auth.NewService(pool)
	acctHandler := account.NewHandler(pool)
	writer := analytics.NewWriter(pool)
	defer writer.Close(ctx)

	r := chi.NewRouter()
	r.Use(authSvc.WorkspaceMiddleware)
	authSvc.RegisterRoutes(r)
	acctHandler.RegisterRoutes(r, authSvc)
	writer.RegisterRoutes(r, authSvc)

	initRec := doAnalyticsJSON(t, r, http.MethodPost, "/api/v1/setup/init", "", map[string]any{
		"email":          "owner-ck@soloapi.test",
		"password":       "OwnerPass123!",
		"display_name":   "Owner CK",
		"workspace_slug": "ck-main",
		"workspace_name": "CK Main",
	})
	if initRec.Code != http.StatusCreated {
		t.Fatalf("system init: %d %s", initRec.Code, initRec.Body.String())
	}
	var initRes auth.SetupInitResult
	if err := json.Unmarshal(initRec.Body.Bytes(), &initRes); err != nil {
		t.Fatalf("decode init: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Minute)
	writer.Enqueue(analytics.RequestLog{
		RequestID:      "req-ck-known",
		WorkspaceID:    initRes.WorkspaceID,
		AppID:          initRes.AppID,
		UserID:         &initRes.UserID,
		CapabilityKind: "model",
		CapabilitySlug: "gpt-4o",
		ProviderSlug:   "openai",
		StatusCode:     200,
		ChargeNanoUSD:  3_000_000,
		CostNanoUSD:    1_000_000,
		CostKnown:      true,
		ProfitNanoUSD:  2_000_000,
		CreatedAt:      now,
	})
	writer.Enqueue(analytics.RequestLog{
		RequestID:      "req-ck-unknown",
		WorkspaceID:    initRes.WorkspaceID,
		AppID:          initRes.AppID,
		UserID:         &initRes.UserID,
		CapabilityKind: "model",
		CapabilitySlug: "gpt-4o",
		ProviderSlug:   "openai",
		StatusCode:     200,
		ChargeNanoUSD:  2_000_000,
		CostNanoUSD:    0,
		CostKnown:      false,
		ProfitNanoUSD:  2_000_000,
		CreatedAt:      now,
	})
	if err := writer.Flush(ctx); err != nil {
		t.Fatalf("flush: %v", err)
	}

	// 1. Log list summary and row flag.
	listRec := doAnalyticsJSON(t, r, http.MethodGet, "/api/v1/request-logs?workspace_id="+initRes.WorkspaceID.String(), initRes.Token, nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list logs: %d %s", listRec.Code, listRec.Body.String())
	}
	var listRes struct {
		Logs    []analytics.RequestLog `json:"logs"`
		Summary struct {
			Total               int64 `json:"total"`
			TotalCostNanoUSD    int64 `json:"total_cost_nano_usd"`
			UnknownCostRequests int64 `json:"unknown_cost_requests"`
			CostComplete        bool  `json:"cost_complete"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listRes); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if listRes.Summary.Total != 2 || listRes.Summary.UnknownCostRequests != 1 || listRes.Summary.CostComplete {
		t.Fatalf("expected 1 unknown-cost request and cost_complete=false, got %+v", listRes.Summary)
	}
	seenKnown := false
	for _, l := range listRes.Logs {
		if l.RequestID == "req-ck-known" && l.CostKnown {
			seenKnown = true
		}
		if l.RequestID == "req-ck-unknown" && l.CostKnown {
			t.Fatalf("expected req-ck-unknown to be reported with cost_known=false")
		}
	}
	if !seenKnown {
		t.Fatalf("expected req-ck-known to expose cost_known=true")
	}

	// 2. CSV export carries the flag.
	csvRec := doAnalyticsJSON(t, r, http.MethodGet, "/api/v1/request-logs/export?workspace_id="+initRes.WorkspaceID.String()+"&format=csv", initRes.Token, nil)
	if csvRec.Code != http.StatusOK {
		t.Fatalf("export csv: %d %s", csvRec.Code, csvRec.Body.String())
	}
	if !strings.Contains(csvRec.Body.String(), "cost_known") || !strings.Contains(csvRec.Body.String(), "false") {
		t.Fatalf("expected CSV export to include cost_known column, got %s", csvRec.Body.String())
	}

	// 3. Rollup rebuild counts unknown-cost requests per bucket.
	rbRec := doAnalyticsJSON(t, r, http.MethodPost, "/api/v1/analytics/rollups/rebuild", initRes.Token, map[string]any{
		"workspace_id": initRes.WorkspaceID.String(),
	})
	if rbRec.Code != http.StatusOK {
		t.Fatalf("rebuild: %d %s", rbRec.Code, rbRec.Body.String())
	}
	var rebuild analytics.RollupRebuildResult
	if err := json.Unmarshal(rbRec.Body.Bytes(), &rebuild); err != nil {
		t.Fatalf("decode rebuild: %v", err)
	}
	if rebuild.UnknownCostRequests != 1 || rebuild.TotalRequests != 2 {
		t.Fatalf("expected 1 unknown-cost request in rebuild, got %+v", rebuild)
	}
	rlRec := doAnalyticsJSON(t, r, http.MethodGet, "/api/v1/analytics/rollups?workspace_id="+initRes.WorkspaceID.String(), initRes.Token, nil)
	if rlRec.Code != http.StatusOK {
		t.Fatalf("rollups: %d %s", rlRec.Code, rlRec.Body.String())
	}
	var rlRes struct {
		Rollups []analytics.HourlyRollup `json:"rollups"`
	}
	if err := json.Unmarshal(rlRec.Body.Bytes(), &rlRes); err != nil {
		t.Fatalf("decode rollups: %v", err)
	}
	if len(rlRes.Rollups) != 1 || rlRes.Rollups[0].UnknownCostRequests != 1 {
		t.Fatalf("expected one bucket with 1 unknown-cost request, got %+v", rlRes.Rollups)
	}

	// 4. Overview flags the incomplete cost.
	ovRec := doAnalyticsJSON(t, r, http.MethodGet, "/api/v1/analytics/overview?workspace_id="+initRes.WorkspaceID.String(), initRes.Token, nil)
	if ovRec.Code != http.StatusOK {
		t.Fatalf("overview: %d %s", ovRec.Code, ovRec.Body.String())
	}
	var ov struct {
		TotalCostNanoUSD    int64 `json:"total_cost_nano_usd"`
		UnknownCostRequests int64 `json:"unknown_cost_requests"`
		CostComplete        bool  `json:"cost_complete"`
	}
	if err := json.Unmarshal(ovRec.Body.Bytes(), &ov); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	if ov.UnknownCostRequests != 1 || ov.CostComplete || ov.TotalCostNanoUSD != 1_000_000 {
		t.Fatalf("expected overview to report 1 unknown-cost request and cost_complete=false, got %+v", ov)
	}
}
