package payment_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/payment"
)

// TestBuyerCannotListAnotherAppsCatalogViaAppIDQuery covers the second App
// isolation row: a buyer registered in App 1 must not read App 2's credit
// packages or membership plans by passing App 2's ID in the app_id query.
func TestBuyerCannotListAnotherAppsCatalogViaAppIDQuery(t *testing.T) {
	env := setupPaymentEnv(t)
	ctx := context.Background()

	// Second App in the same Workspace, created through the public contract.
	app2Rec := callJSON(t, env.router, http.MethodPost, "/api/v1/workspaces/"+env.wsID.String()+"/apps", env.ownerTok, map[string]any{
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
	if app2.ID == uuid.Nil || app2.ID == env.appID {
		t.Fatalf("unexpected app2 id %s (app1 %s)", app2.ID, env.appID)
	}

	// App 2 owns its own catalog.
	app2PkgRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/packages", env.ownerTok, map[string]any{
		"app_id":          app2.ID.String(),
		"name":            "App 2 Secret Pack",
		"credit_nano_usd": 20_000_000_000,
		"price_minor":     2000,
		"currency":        "USD",
	})
	if app2PkgRec.Code != http.StatusCreated {
		t.Fatalf("create app2 package: %d %s", app2PkgRec.Code, app2PkgRec.Body.String())
	}
	var app2Pkg payment.CreditPackage
	_ = json.Unmarshal(app2PkgRec.Body.Bytes(), &app2Pkg)

	app2PlanRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/plans", env.ownerTok, map[string]any{
		"app_id":      app2.ID.String(),
		"slug":        "app2-plan",
		"name":        "App 2 Secret Plan",
		"price_minor": 500,
		"currency":    "USD",
	})
	if app2PlanRec.Code != http.StatusCreated {
		t.Fatalf("create app2 plan: %d %s", app2PlanRec.Code, app2PlanRec.Body.String())
	}
	var app2Plan payment.MembershipPlan
	_ = json.Unmarshal(app2PlanRec.Body.Bytes(), &app2Plan)

	// Buyer of App 1 (no billing:manage) asks for App 2's catalog.
	pkgLeak := callJSON(t, env.router, http.MethodGet, "/api/v1/payment/packages?app_id="+app2.ID.String(), env.buyerTok, nil)
	if pkgLeak.Code != http.StatusForbidden {
		t.Fatalf("App 1 buyer listing App 2 packages: got %d %s, want 403", pkgLeak.Code, pkgLeak.Body.String())
	}
	planLeak := callJSON(t, env.router, http.MethodGet, "/api/v1/payment/plans?app_id="+app2.ID.String(), env.buyerTok, nil)
	if planLeak.Code != http.StatusForbidden {
		t.Fatalf("App 1 buyer listing App 2 plans: got %d %s, want 403", planLeak.Code, planLeak.Body.String())
	}

	// The buyer still reads the own App catalog, with or without an explicit own app_id.
	for _, path := range []string{
		"/api/v1/payment/packages",
		"/api/v1/payment/packages?app_id=" + env.appID.String(),
	} {
		rec := callJSON(t, env.router, http.MethodGet, path, env.buyerTok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("buyer own packages %s: got %d %s", path, rec.Code, rec.Body.String())
		}
		var out struct {
			Packages []payment.CreditPackage `json:"packages"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		for _, item := range out.Packages {
			if item.AppID != env.appID {
				t.Fatalf("buyer own packages %s leaked package of app %s", path, item.AppID)
			}
		}
	}
	ownPlans := callJSON(t, env.router, http.MethodGet, "/api/v1/payment/plans?app_id="+env.appID.String(), env.buyerTok, nil)
	if ownPlans.Code != http.StatusOK {
		t.Fatalf("buyer own plans: got %d %s", ownPlans.Code, ownPlans.Body.String())
	}

	// App 2's own buyer sees App 2's catalog by default and cannot ask for App 1's.
	_, app2BuyerTok, err := env.authSvc.Register(ctx, env.wsID, app2.ID, "buyer2@example.com", "Buyer2Pass123!", "Buyer Two")
	if err != nil {
		t.Fatalf("register app2 buyer: %v", err)
	}
	app2OwnPkgs := callJSON(t, env.router, http.MethodGet, "/api/v1/payment/packages", app2BuyerTok, nil)
	if app2OwnPkgs.Code != http.StatusOK {
		t.Fatalf("app2 buyer own packages: %d %s", app2OwnPkgs.Code, app2OwnPkgs.Body.String())
	}
	var app2OwnOut struct {
		Packages []payment.CreditPackage `json:"packages"`
	}
	_ = json.Unmarshal(app2OwnPkgs.Body.Bytes(), &app2OwnOut)
	if len(app2OwnOut.Packages) != 1 || app2OwnOut.Packages[0].ID != app2Pkg.ID {
		t.Fatalf("app2 buyer should see only app2 package, got %s", app2OwnPkgs.Body.String())
	}
	app2Cross := callJSON(t, env.router, http.MethodGet, "/api/v1/payment/packages?app_id="+env.appID.String(), app2BuyerTok, nil)
	if app2Cross.Code != http.StatusForbidden {
		t.Fatalf("App 2 buyer listing App 1 packages: got %d %s, want 403", app2Cross.Code, app2Cross.Body.String())
	}

	// Billing operators keep the documented cross-App catalog filter.
	ownerPkgs := callJSON(t, env.router, http.MethodGet, "/api/v1/payment/packages?app_id="+app2.ID.String(), env.ownerTok, nil)
	if ownerPkgs.Code != http.StatusOK {
		t.Fatalf("owner app2 packages: %d %s", ownerPkgs.Code, ownerPkgs.Body.String())
	}
	var ownerOut struct {
		Packages []payment.CreditPackage `json:"packages"`
	}
	_ = json.Unmarshal(ownerPkgs.Body.Bytes(), &ownerOut)
	if len(ownerOut.Packages) != 1 || ownerOut.Packages[0].ID != app2Pkg.ID {
		t.Fatalf("owner should see app2 package, got %s", ownerPkgs.Body.String())
	}
	ownerPlans := callJSON(t, env.router, http.MethodGet, "/api/v1/payment/plans?app_id="+app2.ID.String(), env.ownerTok, nil)
	if ownerPlans.Code != http.StatusOK {
		t.Fatalf("owner app2 plans: %d %s", ownerPlans.Code, ownerPlans.Body.String())
	}
	var ownerPlanOut struct {
		Plans []payment.MembershipPlan `json:"plans"`
	}
	_ = json.Unmarshal(ownerPlans.Body.Bytes(), &ownerPlanOut)
	if len(ownerPlanOut.Plans) != 1 || ownerPlanOut.Plans[0].ID != app2Plan.ID {
		t.Fatalf("owner should see app2 plan, got %s", ownerPlans.Body.String())
	}

	// An explicit app_id that belongs to another Workspace is rejected for everyone.
	foreignWS := uuid.New()
	if _, err := env.pool.Exec(ctx, `INSERT INTO workspaces (id, slug, name, is_default, solomux_config) VALUES ($1,$2,$3,false,'{}'::jsonb)`,
		foreignWS, "foreign-"+uuid.NewString()[:8], "Foreign WS"); err != nil {
		t.Fatalf("insert foreign workspace: %v", err)
	}
	foreignApp := uuid.New()
	if _, err := env.pool.Exec(ctx, `INSERT INTO apps (id, workspace_id, slug, name, kind, is_default, status) VALUES ($1,$2,'solomux','Foreign SoloMux','solomux',true,'active')`,
		foreignApp, foreignWS); err != nil {
		t.Fatalf("insert foreign app: %v", err)
	}
	foreignPkg := callJSON(t, env.router, http.MethodGet, "/api/v1/payment/packages?app_id="+foreignApp.String(), env.ownerTok, nil)
	if foreignPkg.Code != http.StatusForbidden {
		t.Fatalf("owner listing foreign workspace app packages: got %d %s, want 403", foreignPkg.Code, foreignPkg.Body.String())
	}
	foreignPlan := callJSON(t, env.router, http.MethodGet, "/api/v1/payment/plans?app_id="+foreignApp.String(), env.ownerTok, nil)
	if foreignPlan.Code != http.StatusForbidden {
		t.Fatalf("owner listing foreign workspace app plans: got %d %s, want 403", foreignPlan.Code, foreignPlan.Body.String())
	}
}
