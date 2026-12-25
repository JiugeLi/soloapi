package payment_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/billing"
)

func TestManualMarkPaidGuardsAndCancelledOrder(t *testing.T) {
	env := setupPaymentEnv(t)

	orderRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/orders", env.buyerTok, map[string]any{
		"package_id": env.pkgID.String(),
		"provider":   "manual",
	})
	if orderRec.Code != http.StatusCreated {
		t.Fatalf("create manual order: %d %s", orderRec.Code, orderRec.Body.String())
	}
	var order struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(orderRec.Body.Bytes(), &order)

	cancelRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/orders/"+order.ID+"/cancel", env.buyerTok, nil)
	if cancelRec.Code != http.StatusOK {
		t.Fatalf("cancel order: %d %s", cancelRec.Code, cancelRec.Body.String())
	}
	markCancelled := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/orders/"+order.ID+"/mark-paid", env.ownerTok, map[string]any{})
	if markCancelled.Code == http.StatusOK {
		t.Fatalf("cancelled order must not be manually marked paid: %s", markCancelled.Body.String())
	}
	walletRec := callJSON(t, env.router, http.MethodGet, "/api/v1/billing/wallet", env.buyerTok, nil)
	var wallet struct {
		BalanceNanoUSD int64 `json:"balance_nano_usd"`
	}
	_ = json.Unmarshal(walletRec.Body.Bytes(), &wallet)
	if wallet.BalanceNanoUSD != 0 {
		t.Fatalf("cancelled order mark-paid must not credit wallet, got %d", wallet.BalanceNanoUSD)
	}

	// Non-manual (stripe) orders must not be manually marked paid via the manual endpoint.
	orderRec2 := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/orders", env.buyerTok, map[string]any{
		"package_id": env.pkgID.String(),
		"provider":   "manual",
	})
	if orderRec2.Code != http.StatusCreated {
		t.Fatalf("create second order: %d %s", orderRec2.Code, orderRec2.Body.String())
	}
	var order2 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(orderRec2.Body.Bytes(), &order2)
	if _, err := env.pool.Exec(context.Background(), `UPDATE recharge_orders SET provider = 'stripe', merchant_id = 'acct_test' WHERE id = $1`, order2.ID); err != nil {
		t.Fatalf("set order provider stripe: %v", err)
	}
	markStripe := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/orders/"+order2.ID+"/mark-paid", env.ownerTok, map[string]any{})
	if markStripe.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 marking non-manual order paid, got %d %s", markStripe.Code, markStripe.Body.String())
	}
}

func TestRepeatRefundRejectedAfterFullRefund(t *testing.T) {
	env := setupPaymentEnv(t)

	orderRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/orders", env.buyerTok, map[string]any{
		"package_id": env.pkgID.String(),
		"provider":   "manual",
	})
	var order struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(orderRec.Body.Bytes(), &order)
	if paid := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/orders/"+order.ID+"/mark-paid", env.ownerTok, map[string]any{}); paid.Code != http.StatusOK {
		t.Fatalf("mark paid: %d %s", paid.Code, paid.Body.String())
	}
	first := callJSONWithHeaders(t, env.router, http.MethodPost, "/api/v1/payment/orders/"+order.ID+"/refund", env.ownerTok, map[string]string{"Idempotency-Key": "reg-refund-1"}, map[string]any{})
	if first.Code != http.StatusOK {
		t.Fatalf("first refund: %d %s", first.Code, first.Body.String())
	}
	second := callJSONWithHeaders(t, env.router, http.MethodPost, "/api/v1/payment/orders/"+order.ID+"/refund", env.ownerTok, map[string]string{"Idempotency-Key": "reg-refund-2"}, map[string]any{})
	if second.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on refunding already fully refunded order, got %d %s", second.Code, second.Body.String())
	}
}

func TestPackageAndPlanListsRespectWorkspaceHeader(t *testing.T) {
	env := setupPaymentEnv(t)

	ctx := context.Background()
	wsID := uuid.New()
	appID := uuid.New()
	slug := "ws-scope-" + uuid.NewString()[:8]
	if _, err := env.pool.Exec(ctx, `INSERT INTO workspaces (id, slug, name, is_default, solomux_config) VALUES ($1,$2,$3,false,'{}'::jsonb)`, wsID, slug, "Scoped WS"); err != nil {
		t.Fatalf("insert workspace: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `INSERT INTO apps (id, workspace_id, slug, name, kind, is_default, status) VALUES ($1,$2,'solomux','Scoped SoloMux','solomux',true,'active')`, appID, wsID); err != nil {
		t.Fatalf("insert app: %v", err)
	}
	hdr := map[string]string{"X-SoloAPI-Workspace-Slug": slug}
	methods := "/api/v1/payment/methods"
	if got := callJSON(t, env.router, http.MethodGet, methods, env.buyerTok, nil); got.Code != http.StatusOK {
		t.Fatalf("home workspace methods: got %d", got.Code)
	}
	if got := callJSON(t, env.router, http.MethodGet, methods+"?workspace_id="+wsID.String(), env.buyerTok, nil); got.Code != http.StatusForbidden {
		t.Fatalf("foreign workspace methods by ID: got %d, want 403", got.Code)
	}
	if got := callJSONWithHeaders(t, env.router, http.MethodGet, methods, env.buyerTok, hdr, nil); got.Code != http.StatusForbidden {
		t.Fatalf("foreign workspace methods by slug: got %d, want 403", got.Code)
	}
	if got := callJSONWithHeaders(t, env.router, http.MethodGet, methods, env.ownerTok, hdr, nil); got.Code != http.StatusOK {
		t.Fatalf("owner workspace methods: got %d", got.Code)
	}

	// Default workspace package must not leak into another workspace's admin listing.
	otherPkgs := callJSONWithHeaders(t, env.router, http.MethodGet, "/api/v1/payment/packages?include_archived=true", env.ownerTok, hdr, nil)
	var otherOut struct {
		Packages []struct {
			ID          string `json:"id"`
			WorkspaceID string `json:"workspace_id"`
		} `json:"packages"`
	}
	_ = json.Unmarshal(otherPkgs.Body.Bytes(), &otherOut)
	if otherPkgs.Code != http.StatusOK || len(otherOut.Packages) != 0 {
		t.Fatalf("expected empty package list for new workspace, got %d %s", otherPkgs.Code, otherPkgs.Body.String())
	}

	// Create a package in the new workspace via header, then confirm the scoped list returns it.
	createPkg := callJSONWithHeaders(t, env.router, http.MethodPost, "/api/v1/payment/packages", env.ownerTok, hdr, map[string]any{
		"name":            "Scoped Pack",
		"credit_nano_usd": 1_000_000_000,
		"price_minor":     100,
		"currency":        "USD",
	})
	if createPkg.Code != http.StatusCreated {
		t.Fatalf("create scoped package: %d %s", createPkg.Code, createPkg.Body.String())
	}
	scopedList := callJSONWithHeaders(t, env.router, http.MethodGet, "/api/v1/payment/packages", env.ownerTok, hdr, nil)
	var scopedOut struct {
		Packages []struct {
			Name        string `json:"name"`
			WorkspaceID string `json:"workspace_id"`
		} `json:"packages"`
	}
	_ = json.Unmarshal(scopedList.Body.Bytes(), &scopedOut)
	if len(scopedOut.Packages) != 1 || scopedOut.Packages[0].Name != "Scoped Pack" {
		t.Fatalf("expected scoped package from workspace header, got %s", scopedList.Body.String())
	}

	createPlan := callJSONWithHeaders(t, env.router, http.MethodPost, "/api/v1/payment/plans", env.ownerTok, hdr, map[string]any{
		"slug":        "scoped-plan",
		"name":        "Scoped Plan",
		"price_minor": 500,
		"currency":    "USD",
	})
	if createPlan.Code != http.StatusCreated {
		t.Fatalf("create scoped plan: %d %s", createPlan.Code, createPlan.Body.String())
	}
	scopedPlans := callJSONWithHeaders(t, env.router, http.MethodGet, "/api/v1/payment/plans", env.ownerTok, hdr, nil)
	var planOut struct {
		Plans []struct {
			Slug string `json:"slug"`
		} `json:"plans"`
	}
	_ = json.Unmarshal(scopedPlans.Body.Bytes(), &planOut)
	if len(planOut.Plans) != 1 || planOut.Plans[0].Slug != "scoped-plan" {
		t.Fatalf("expected scoped plan from workspace header, got %s", scopedPlans.Body.String())
	}
}

func TestPackageAndPlanRejectUnsupportedCurrency(t *testing.T) {
	env := setupPaymentEnv(t)

	badPkg := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/packages", env.ownerTok, map[string]any{
		"name":            "Euro Pack",
		"credit_nano_usd": 1_000_000_000,
		"price_minor":     100,
		"currency":        "EUR",
	})
	if badPkg.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsupported package currency, got %d %s", badPkg.Code, badPkg.Body.String())
	}

	okPkg := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/packages", env.ownerTok, map[string]any{
		"name":            "CNY Pack",
		"credit_nano_usd": 1_000_000_000,
		"price_minor":     100,
		"currency":        "cny",
	})
	if okPkg.Code != http.StatusCreated {
		t.Fatalf("expected 201 for CNY package, got %d %s", okPkg.Code, okPkg.Body.String())
	}
	var created struct {
		ID       string `json:"id"`
		Currency string `json:"currency"`
	}
	_ = json.Unmarshal(okPkg.Body.Bytes(), &created)
	if created.Currency != "CNY" {
		t.Fatalf("expected normalized CNY currency, got %q", created.Currency)
	}
	patchBad := callJSON(t, env.router, http.MethodPatch, "/api/v1/payment/packages/"+created.ID, env.ownerTok, map[string]any{
		"currency": "GBP",
	})
	if patchBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsupported package currency update, got %d %s", patchBad.Code, patchBad.Body.String())
	}

	badPlan := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/plans", env.ownerTok, map[string]any{
		"slug":        "euro-plan",
		"name":        "Euro Plan",
		"price_minor": 100,
		"currency":    "EUR",
	})
	if badPlan.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsupported plan currency, got %d %s", badPlan.Code, badPlan.Body.String())
	}
}

func TestManualRefundAmount(t *testing.T) {
	env := setupPaymentEnv(t)
	ctx := context.Background()
	created := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/orders", env.buyerTok, map[string]any{
		"package_id": env.pkgID.String(), "provider": "manual",
	})
	var order struct {
		ID string `json:"id"`
	}
	if created.Code != http.StatusCreated || json.Unmarshal(created.Body.Bytes(), &order) != nil || order.ID == "" {
		t.Fatalf("create manual order: %d %s", created.Code, created.Body.String())
	}
	path := "/api/v1/payment/orders/" + order.ID
	if paid := callJSON(t, env.router, http.MethodPost, path+"/mark-paid", env.ownerTok, map[string]any{}); paid.Code != http.StatusOK {
		t.Fatalf("mark paid: %d %s", paid.Code, paid.Body.String())
	}

	refund := func(key string, amount, want int) {
		t.Helper()
		rec := callJSONWithHeaders(t, env.router, http.MethodPost, path+"/refund", env.ownerTok, map[string]string{"Idempotency-Key": key}, map[string]any{"amount_minor": amount})
		if rec.Code != want {
			t.Errorf("refund %s amount %d: got HTTP %d, want %d", key, amount, rec.Code, want)
		}
	}
	check := func(rows, refunded int, balance int64) {
		t.Helper()
		var count, minor int
		if err := env.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM payment_refunds WHERE order_id = o.id), o.refunded_minor FROM recharge_orders o WHERE o.id = $1`, order.ID).Scan(&count, &minor); err != nil {
			t.Fatal(err)
		}
		wallet, err := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
		if err != nil {
			t.Fatal(err)
		}
		if count != rows || minor != refunded || wallet.BalanceNanoUSD != balance {
			t.Fatalf("refund rows / refunded minor / wallet nano USD = %d / %d / %d, want %d / %d / %d", count, minor, wallet.BalanceNanoUSD, rows, refunded, balance)
		}
	}
	refund("partial", 200, http.StatusOK)
	refund("partial", 200, http.StatusOK)
	refund("partial", 300, http.StatusConflict)
	refund("partial", -1, http.StatusBadRequest)
	refund("remainder", -1, http.StatusBadRequest)
	check(1, 200, 8*billing.NanoUSDPerUSD)
	// A rejected request must leave its key available for the corrected request.
	refund("remainder", 0, http.StatusOK)
	refund("remainder", 0, http.StatusOK)
	check(2, 1000, 0)
}
