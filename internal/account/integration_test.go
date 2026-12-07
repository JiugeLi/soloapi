package account_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JiugeLi/soloapi/internal/account"
	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/migrations"
)

func setupRouter(t *testing.T) (http.Handler, *pgxpool.Pool) {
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
	if _, err := pool.Exec(ctx, `TRUNCATE workspaces CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	authSvc := auth.NewService(pool)
	ledger := billing.NewLedger(pool)
	acc := account.NewHandler(pool)

	r := chi.NewRouter()
	r.Use(authSvc.WorkspaceMiddleware)
	authSvc.RegisterRoutes(r)
	ledger.RegisterRoutes(r, authSvc)
	acc.RegisterRoutes(r, authSvc)
	return r, pool
}

func doJSON(t *testing.T, h http.Handler, method, path, host, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if host != "" {
		req.Host = host
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestBootstrapHostRoutingAndPartialAdminRBAC(t *testing.T) {
	h, _ := setupRouter(t)

	// 1. Setup status before init
	rec := doJSON(t, h, http.MethodGet, "/api/v1/setup/status", "main.soloapi.local", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup status: %d %s", rec.Code, rec.Body.String())
	}

	// 2. Bootstrap owner + default workspace + default SoloMux app
	rec = doJSON(t, h, http.MethodPost, "/api/v1/setup/init", "main.soloapi.local", "", map[string]any{
		"workspace_name": "Main Space",
		"workspace_slug": "main",
		"email":          "owner@soloapi.dev",
		"password":       "StrongPass123!",
		"display_name":   "Founder",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup init: %d %s", rec.Code, rec.Body.String())
	}
	var initRes struct {
		WorkspaceID string `json:"workspace_id"`
		AppID       string `json:"app_id"`
		UserID      string `json:"user_id"`
		Token       string `json:"token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &initRes)

	// 3. Duplicate setup init must return 409 Conflict
	rec = doJSON(t, h, http.MethodPost, "/api/v1/setup/init", "main.soloapi.local", "", map[string]any{
		"email":    "hacker@soloapi.dev",
		"password": "StrongPass123!",
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on duplicate init, got %d", rec.Code)
	}

	// 4. Owner creates a secondary workspace with its own custom domain & SoloMux portal
	rec = doJSON(t, h, http.MethodPost, "/api/v1/workspaces", "main.soloapi.local", initRes.Token, map[string]any{
		"slug":          "acme",
		"name":          "Acme AI",
		"custom_domain": "portal.acme.test",
		"solomux_config": map[string]any{
			"brand_name": "Acme SoloMux",
		},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create workspace: %d %s", rec.Code, rec.Body.String())
	}
	var ws2 struct {
		ID           string `json:"id"`
		SoloMuxAppID string `json:"solomux_app_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &ws2)

	// 5. Host routing: main domain resolves default workspace; portal.acme.test resolves Acme workspace
	recMain := doJSON(t, h, http.MethodGet, "/api/v1/portal/context", "main.soloapi.local", "", nil)
	var ctxMain auth.WorkspaceContext
	_ = json.Unmarshal(recMain.Body.Bytes(), &ctxMain)
	if !ctxMain.IsDefault || ctxMain.Slug != "main" {
		t.Fatalf("expected main default workspace, got %+v", ctxMain)
	}

	recAcme := doJSON(t, h, http.MethodGet, "/api/v1/portal/context", "portal.acme.test:8080", "", nil)
	var ctxAcme auth.WorkspaceContext
	_ = json.Unmarshal(recAcme.Body.Bytes(), &ctxAcme)
	if ctxAcme.IsDefault || ctxAcme.Slug != "acme" || ctxAcme.SoloMuxAppID.String() != ws2.SoloMuxAppID {
		t.Fatalf("expected acme workspace via custom domain, got %+v", ctxAcme)
	}

	// 6. Owner creates a custom App in the main workspace, and unified users register on both SoloMux and Custom App
	rec = doJSON(t, h, http.MethodPost, "/api/v1/workspaces/"+initRes.WorkspaceID+"/apps", "main.soloapi.local", initRes.Token, map[string]any{
		"slug": "docgen",
		"name": "DocGen App",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create custom app: %d %s", rec.Code, rec.Body.String())
	}
	var docgen struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &docgen)

	// Register unified user into default SoloMux app
	rec = doJSON(t, h, http.MethodPost, "/api/v1/auth/register", "main.soloapi.local", "", map[string]any{
		"email":    "alice@example.com",
		"password": "UserPass123!",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("register solomux user: %d %s", rec.Code, rec.Body.String())
	}
	var aliceReg struct {
		User struct {
			UserID string `json:"user_id"`
			AppID  string `json:"app_id"`
		} `json:"user"`
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &aliceReg)
	if aliceReg.User.AppID != initRes.AppID {
		t.Fatalf("expected user bound to default SoloMux app %s, got %s", initRes.AppID, aliceReg.User.AppID)
	}

	// Register same email into DocGen App (isolated by workspace_id + app_id)
	rec = doJSON(t, h, http.MethodPost, "/api/v1/auth/register", "main.soloapi.local", "", map[string]any{
		"app_id":   docgen.ID,
		"email":    "alice@example.com",
		"password": "UserPass123!",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("register docgen app user: %d %s", rec.Code, rec.Body.String())
	}

	// 7. Partial-permission Admin RBAC: owner grants alice ONLY billing:manage
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/users/"+aliceReg.User.UserID+"/permissions", "main.soloapi.local", initRes.Token, map[string]any{
		"system_role":        "admin",
		"system_permissions": []string{"billing:manage"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("grant permissions: %d %s", rec.Code, rec.Body.String())
	}

	// Alice CAN call billing:manage endpoint
	rec = doJSON(t, h, http.MethodPost, "/api/v1/billing/credit", "main.soloapi.local", aliceReg.Token, map[string]any{
		"user_id":         aliceReg.User.UserID,
		"amount_nano_usd": 5000000000,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for granted billing:manage, got %d %s", rec.Code, rec.Body.String())
	}

	// Alice CANNOT call workspaces:manage endpoint -> 403 Forbidden
	rec = doJSON(t, h, http.MethodGet, "/api/v1/workspaces", "main.soloapi.local", aliceReg.Token, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for ungranted workspaces:manage, got %d %s", rec.Code, rec.Body.String())
	}

	// 8. Owner can fetch operational analytics overview
	rec = doJSON(t, h, http.MethodGet, "/api/v1/analytics/overview", "main.soloapi.local", initRes.Token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("analytics overview: %d %s", rec.Code, rec.Body.String())
	}
	var overview struct {
		TotalUsers       int64 `json:"total_users"`
		TotalBalanceNano int64 `json:"total_balance_nano_usd"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &overview)
	if overview.TotalUsers != 3 || overview.TotalBalanceNano != 5_000_000_000 {
		t.Fatalf("unexpected analytics overview: %+v", overview)
	}
}
