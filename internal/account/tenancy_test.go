package account_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JiugeLi/soloapi/internal/account"
	"github.com/JiugeLi/soloapi/internal/analytics"
	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/capability"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/internal/deploy"
	"github.com/JiugeLi/soloapi/internal/gateway"
	"github.com/JiugeLi/soloapi/internal/payment"
	"github.com/JiugeLi/soloapi/migrations"
)

func setupFullTenantRouter(t *testing.T) (http.Handler, *pgxpool.Pool) {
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

	key := []byte("0123456789abcdef0123456789abcdef")

	authSvc := auth.NewService(pool)
	ledger := billing.NewLedger(pool)
	acc := account.NewHandler(pool)
	capStore := capability.NewStore(pool, key)
	analyticsWriter := analytics.NewWriter(pool)
	t.Cleanup(func() {
		analyticsWriter.Close(context.Background())
	})
	paySvc := payment.NewService(pool, ledger, key)
	cfMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"success":true,"result":{"id":"ver_1"}}`))
	}))
	t.Cleanup(cfMock.Close)
	deploySvc := deploy.NewService(pool, key, "http://soloapi.test", deploy.NewHTTPCloudflareClient(cfMock.URL))
	gwHandler := gateway.NewHandler(pool, capStore, ledger, analyticsWriter, key)

	r := chi.NewRouter()
	r.Use(authSvc.WorkspaceMiddleware)
	authSvc.RegisterRoutes(r)
	ledger.RegisterRoutes(r, authSvc)
	acc.RegisterRoutes(r, authSvc)
	capStore.RegisterRoutes(r, authSvc)
	analyticsWriter.RegisterRoutes(r, authSvc)
	paySvc.RegisterRoutes(r, authSvc)
	deploySvc.RegisterRoutes(r, authSvc)
	gwHandler.RegisterRoutes(r, authSvc)
	return r, pool
}

func doJSONWithHeaders(t *testing.T, h http.Handler, method, path, host, token string, extraHeaders map[string]string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf strings.Builder
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, strings.NewReader(buf.String()))
	req.Header.Set("Content-Type", "application/json")
	if host != "" {
		req.Host = host
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestMigration0006UpgradeFrom0005(t *testing.T) {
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

	// Drop and replay 0001..0005 to simulate upgrading an existing installation to 0006+.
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
	var preMigrations []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") && e.Name() < "0006" {
			preMigrations = append(preMigrations, e.Name())
		}
	}
	sort.Strings(preMigrations)
	for _, fname := range preMigrations {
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

	wsID := uuid.New()
	appID := uuid.New()
	userID := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO workspaces (id, slug, name, is_default) VALUES ($1,'upws','Upgrade WS',true)`, wsID); err != nil {
		t.Fatalf("seed ws: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO apps (id, workspace_id, slug, name, kind, is_default) VALUES ($1,$2,'solomux','SoloMux','solomux',true)`, appID, wsID); err != nil {
		t.Fatalf("seed app: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, workspace_id, app_id, email, password_hash, system_role) VALUES ($1,$2,$3,'owner@upgrade.test','hash','owner')`, userID, wsID, appID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role, permissions) VALUES ($1,$2,'owner','{"workspaces:manage"}')`, wsID, userID); err != nil {
		t.Fatalf("seed member: %v", err)
	}

	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("upgrade migrate: %v", err)
	}

	var hasInvTable, hasMemberUpdated bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('workspace_invitations') IS NOT NULL`).Scan(&hasInvTable); err != nil || !hasInvTable {
		t.Fatalf("expected workspace_invitations table after upgrade: ok=%v err=%v", hasInvTable, err)
	}
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_name='workspace_members' AND column_name='updated_at')`).Scan(&hasMemberUpdated); err != nil || !hasMemberUpdated {
		t.Fatalf("expected workspace_members.updated_at column after upgrade: ok=%v err=%v", hasMemberUpdated, err)
	}
}

func TestWorkspaceMembersInvitationsOwnershipAndTenantIsolation(t *testing.T) {
	h, pool := setupFullTenantRouter(t)

	// 1. Setup system owner + WS1 (main) + SoloMux app
	rec := doJSON(t, h, http.MethodPost, "/api/v1/setup/init", "main.soloapi.test", "", map[string]any{
		"workspace_name": "Main Workspace",
		"workspace_slug": "main",
		"email":          "sysowner@soloapi.test",
		"password":       "StrongPass123!",
		"display_name":   "System Owner",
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

	// 2. Create WS2 (acme) with its own custom domain & create custom app in WS1 & WS2
	rec = doJSON(t, h, http.MethodPost, "/api/v1/workspaces", "main.soloapi.test", initRes.Token, map[string]any{
		"slug":          "acme",
		"name":          "Acme Workspace",
		"custom_domain": "acme.soloapi.test",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create ws2: %d %s", rec.Code, rec.Body.String())
	}
	var ws2 struct {
		ID           string `json:"id"`
		SoloMuxAppID string `json:"solomux_app_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &ws2)

	prodAuth := auth.NewService(pool)
	prodAuth.SetDevWorkspaceHeaderEnabled(false)
	prod := chi.NewRouter()
	prod.Use(prodAuth.WorkspaceMiddleware)
	prodAuth.RegisterRoutes(prod)
	active := map[string]string{"X-SoloAPI-Admin-Workspace": "acme"}
	selected := doJSONWithHeaders(t, prod, http.MethodGet, "/api/v1/auth/me", "main.soloapi.test", initRes.Token, active, nil)
	var selection struct {
		Workspace auth.WorkspaceContext
	}
	if selected.Code != http.StatusOK || json.Unmarshal(selected.Body.Bytes(), &selection) != nil || selection.Workspace.WorkspaceID.String() != ws2.ID {
		t.Fatal("owner could not select acme in production mode")
	}
	active["X-SoloAPI-Admin-Workspace"] = "missing"
	if got := doJSONWithHeaders(t, prod, http.MethodGet, "/api/v1/auth/me", "main.soloapi.test", initRes.Token, active, nil); got.Code != http.StatusForbidden {
		t.Fatal("unknown selection must not fall back to main")
	}

	rec = doJSON(t, h, http.MethodPost, "/api/v1/workspaces/"+initRes.WorkspaceID+"/apps", "main.soloapi.test", initRes.Token, map[string]any{
		"slug": "app1",
		"name": "WS1 App",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create app1: %d %s", rec.Code, rec.Body.String())
	}
	var app1 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &app1)

	rec = doJSON(t, h, http.MethodPost, "/api/v1/workspaces/"+ws2.ID+"/apps", "main.soloapi.test", initRes.Token, map[string]any{
		"slug": "app2",
		"name": "WS2 App",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create app2: %d %s", rec.Code, rec.Body.String())
	}
	var app2 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &app2)

	// 3. Register four standard users (system_role='user', zero system_permissions):
	//    ws1owner, ws1admin, ws1member in WS1; ws2admin in WS2
	registerUser := func(host, email string) (string, string) {
		r := doJSON(t, h, http.MethodPost, "/api/v1/auth/register", host, "", map[string]any{
			"email":    email,
			"password": "UserPass123!",
		})
		if r.Code != http.StatusCreated {
			t.Fatalf("register %s: %d %s", email, r.Code, r.Body.String())
		}
		var out struct {
			User struct {
				UserID string `json:"user_id"`
			} `json:"user"`
			Token string `json:"token"`
		}
		_ = json.Unmarshal(r.Body.Bytes(), &out)
		return out.User.UserID, out.Token
	}
	ws1OwnerID, ws1OwnerTok := registerUser("main.soloapi.test", "ws1owner@test.dev")
	ws1AdminID, ws1AdminTok := registerUser("main.soloapi.test", "ws1admin@test.dev")
	ws1MemberID, ws1MemberTok := registerUser("main.soloapi.test", "ws1member@test.dev")
	ws2AdminID, ws2AdminTok := registerUser("acme.soloapi.test", "ws2admin@test.dev")
	sysAdminWS1ID, sysAdminWS1Tok := registerUser("main.soloapi.test", "sysadminws1@test.dev")

	// Grant sysadminws1 system_role='admin' with providers:manage in WS1 (not owner, not in WS2)
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/users/"+sysAdminWS1ID+"/permissions", "main.soloapi.test", initRes.Token, map[string]any{
		"system_role":        "admin",
		"system_permissions": []string{"providers:manage", "billing:manage"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("grant sysAdminWS1: %d %s", rec.Code, rec.Body.String())
	}

	// 4. Invitation lifecycle: create, wrong-email reject, valid accept, revoke, expired
	rec = doJSON(t, h, http.MethodPost, "/api/v1/workspaces/"+initRes.WorkspaceID+"/invitations", "main.soloapi.test", initRes.Token, map[string]any{
		"email": "ws1admin@test.dev",
		"role":  "admin",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("invite ws1admin: %d %s", rec.Code, rec.Body.String())
	}
	var invAdmin struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &invAdmin)

	// Wrong user trying to accept -> 403 email_mismatch
	rec = doJSON(t, h, http.MethodPost, "/api/v1/workspace-invitations/accept", "main.soloapi.test", ws1MemberTok, map[string]any{
		"token": invAdmin.Token,
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 email_mismatch, got %d %s", rec.Code, rec.Body.String())
	}

	// Right user accepts -> 200 and appears in /auth/me memberships
	rec = doJSON(t, h, http.MethodPost, "/api/v1/workspace-invitations/accept", "main.soloapi.test", ws1AdminTok, map[string]any{
		"token": invAdmin.Token,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("accept ws1admin invite: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSONWithHeaders(t, h, http.MethodGet, "/api/v1/auth/me", "main.soloapi.test", ws1AdminTok, map[string]string{"X-SoloAPI-Workspace-Slug": "main"}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("auth/me: %d %s", rec.Code, rec.Body.String())
	}
	var meRes struct {
		ActiveWorkspaceRole string `json:"active_workspace_role"`
		Memberships         []any  `json:"memberships"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &meRes)
	if meRes.ActiveWorkspaceRole != "admin" || len(meRes.Memberships) != 1 {
		t.Fatalf("expected ws1admin active_workspace_role=admin and 1 membership, got %+v", meRes)
	}

	// Revoke invitation flow -> cannot accept revoked invite (409)
	rec = doJSON(t, h, http.MethodPost, "/api/v1/workspaces/"+initRes.WorkspaceID+"/invitations", "main.soloapi.test", initRes.Token, map[string]any{
		"email": "revoked@test.dev",
		"role":  "member",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create revocable invite: %d", rec.Code)
	}
	var revInv struct {
		Invitation struct {
			ID string `json:"id"`
		} `json:"invitation"`
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &revInv)
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/workspaces/"+initRes.WorkspaceID+"/invitations/"+revInv.Invitation.ID, "main.soloapi.test", ws1AdminTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke invite: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/workspace-invitations/accept", "main.soloapi.test", ws1MemberTok, map[string]any{"token": revInv.Token})
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for revoked invite, got %d %s", rec.Code, rec.Body.String())
	}

	// Expired invitation flow -> 410 Gone
	rec = doJSON(t, h, http.MethodPost, "/api/v1/workspaces/"+initRes.WorkspaceID+"/invitations", "main.soloapi.test", initRes.Token, map[string]any{
		"email":            "ws1member@test.dev",
		"role":             "member",
		"expires_in_hours": 1,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create expirable invite: %d", rec.Code)
	}
	var expInv struct {
		Invitation struct {
			ID string `json:"id"`
		} `json:"invitation"`
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &expInv)
	if _, err := pool.Exec(context.Background(), `UPDATE workspace_invitations SET expires_at = NOW() - INTERVAL '1 minute' WHERE id = $1`, expInv.Invitation.ID); err != nil {
		t.Fatalf("expire invite in db: %v", err)
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/workspace-invitations/accept", "main.soloapi.test", ws1MemberTok, map[string]any{"token": expInv.Token})
	if rec.Code != http.StatusGone {
		t.Fatalf("expected 410 for expired invite, got %d %s", rec.Code, rec.Body.String())
	}

	// ws1admin CANNOT invite someone with role='owner' -> 403
	rec = doJSON(t, h, http.MethodPost, "/api/v1/workspaces/"+initRes.WorkspaceID+"/invitations", "main.soloapi.test", ws1AdminTok, map[string]any{
		"email": "ws1owner@test.dev",
		"role":  "owner",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when admin invites owner, got %d %s", rec.Code, rec.Body.String())
	}

	// Invite and accept ws1owner (owner in WS1), ws1member (member in WS1), and ws2admin (admin in WS2)
	acceptInvite := func(wsID, email, role, userTok string) {
		r := doJSON(t, h, http.MethodPost, "/api/v1/workspaces/"+wsID+"/invitations", "main.soloapi.test", initRes.Token, map[string]any{
			"email": email,
			"role":  role,
		})
		if r.Code != http.StatusCreated {
			t.Fatalf("invite %s: %d %s", email, r.Code, r.Body.String())
		}
		var out struct {
			Token string `json:"token"`
		}
		_ = json.Unmarshal(r.Body.Bytes(), &out)
		accRec := doJSON(t, h, http.MethodPost, "/api/v1/workspace-invitations/accept", "main.soloapi.test", userTok, map[string]any{"token": out.Token})
		if accRec.Code != http.StatusOK {
			t.Fatalf("accept %s: %d %s", email, accRec.Code, accRec.Body.String())
		}
	}
	acceptInvite(initRes.WorkspaceID, "ws1owner@test.dev", "owner", ws1OwnerTok)
	acceptInvite(initRes.WorkspaceID, "ws1member@test.dev", "member", ws1MemberTok)
	acceptInvite(ws2.ID, "ws2admin@test.dev", "admin", ws2AdminTok)

	// 5. Last-owner protection & ownership transfer preserving users.system_role
	// ws1admin CANNOT change ws1owner's role or remove ws1owner -> 403
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/workspaces/"+initRes.WorkspaceID+"/members/"+ws1OwnerID, "main.soloapi.test", ws1AdminTok, map[string]any{"role": "member"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when admin modifies owner, got %d %s", rec.Code, rec.Body.String())
	}

	// System owner removes self from WS1 members so ws1owner is the sole owner of WS1
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/workspaces/"+initRes.WorkspaceID+"/members/"+initRes.UserID, "main.soloapi.test", initRes.Token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("remove second owner: %d %s", rec.Code, rec.Body.String())
	}
	// Now demoting or removing the last owner ws1owner MUST return 409 last_owner_protected
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/workspaces/"+initRes.WorkspaceID+"/members/"+ws1OwnerID, "main.soloapi.test", ws1OwnerTok, map[string]any{"role": "admin"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 demoting last owner, got %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/workspaces/"+initRes.WorkspaceID+"/members/"+ws1OwnerID, "main.soloapi.test", ws1OwnerTok, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 removing last owner, got %d %s", rec.Code, rec.Body.String())
	}

	// Transfer WS2 ownership from system owner to ws2admin (keep system_role intact)
	rec = doJSON(t, h, http.MethodPost, "/api/v1/workspaces/"+ws2.ID+"/transfer-owner", "main.soloapi.test", initRes.Token, map[string]any{
		"target_user_id": ws2AdminID,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("transfer WS2 owner: %d %s", rec.Code, rec.Body.String())
	}
	var sysRoleAfterTransfer, ws2OwnerRole, prevOwnerRole string
	_ = pool.QueryRow(context.Background(), `SELECT system_role FROM users WHERE id = $1`, ws2AdminID).Scan(&sysRoleAfterTransfer)
	_ = pool.QueryRow(context.Background(), `SELECT role FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, ws2.ID, ws2AdminID).Scan(&ws2OwnerRole)
	_ = pool.QueryRow(context.Background(), `SELECT role FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, ws2.ID, initRes.UserID).Scan(&prevOwnerRole)
	if sysRoleAfterTransfer != "user" || ws2OwnerRole != "owner" || prevOwnerRole != "admin" {
		t.Fatalf("ownership transfer invariant failed: sysRole=%s newWsRole=%s prevWsRole=%s", sysRoleAfterTransfer, ws2OwnerRole, prevOwnerRole)
	}

	// 6. Full role/action matrix across ALL resource families + strict cross-workspace isolation
	// Create WS1 resources as ws1admin (system_role='user'!)
	rec = doJSON(t, h, http.MethodPost, "/api/v1/providers", "main.soloapi.test", ws1AdminTok, map[string]any{
		"slug":     "prov-ws1",
		"name":     "WS1 Provider",
		"protocol": "openai",
		"base_url": "https://ws1.example.test",
		"api_key":  "sk-ws1",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("ws1admin create provider: %d %s", rec.Code, rec.Body.String())
	}
	var provWS1 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &provWS1)

	rec = doJSON(t, h, http.MethodPost, "/api/v1/capabilities", "main.soloapi.test", ws1AdminTok, map[string]any{
		"kind": "model",
		"slug": "ws1-model",
		"name": "WS1 Model",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("ws1admin create cap: %d %s", rec.Code, rec.Body.String())
	}
	var capWS1 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &capWS1)

	rec = doJSON(t, h, http.MethodPost, "/api/v1/capabilities/"+capWS1.ID+"/routes", "main.soloapi.test", ws1AdminTok, map[string]any{
		"provider_id":    provWS1.ID,
		"upstream_model": "gpt-ws1",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("ws1admin create route: %d %s", rec.Code, rec.Body.String())
	}
	var routeWS1 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &routeWS1)

	// Set app binding on app1 (WS1) succeeds for ws1admin
	rec = doJSON(t, h, http.MethodPut, "/api/v1/apps/"+app1.ID+"/capabilities/"+capWS1.ID, "main.soloapi.test", ws1AdminTok, map[string]any{
		"is_allowed": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("ws1admin set app binding: %d %s", rec.Code, rec.Body.String())
	}

	// Billing, payment, deploy, users, analytics overview, logs all work for ws1admin in WS1
	rec = doJSON(t, h, http.MethodPost, "/api/v1/billing/credit", "main.soloapi.test", ws1AdminTok, map[string]any{
		"user_id":         ws1MemberID,
		"amount_nano_usd": 1000000000,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("ws1admin credit: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/payment/accounts", "main.soloapi.test", ws1AdminTok, map[string]any{
		"provider": "manual",
		"name":     "WS1 Manual",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("ws1admin create payment acct: %d %s", rec.Code, rec.Body.String())
	}
	var acctWS1 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &acctWS1)

	rec = doJSON(t, h, http.MethodPost, "/api/v1/deploy/integrations", "main.soloapi.test", ws1AdminTok, map[string]any{
		"account_id": "cf_ws1",
		"api_token":  "cf_tok_ws1",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("ws1admin create deploy integration: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/users?workspace_id="+initRes.WorkspaceID, "main.soloapi.test", ws1AdminTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("ws1admin list users: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/request-logs?workspace_id="+initRes.WorkspaceID, "main.soloapi.test", ws1AdminTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("ws1admin list logs: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/analytics/overview?workspace_id="+initRes.WorkspaceID, "main.soloapi.test", ws1AdminTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("ws1admin overview: %d %s", rec.Code, rec.Body.String())
	}

	// Create WS2 provider & capability as ws2admin (now WS2 owner) using custom domain & workspace header
	rec = doJSON(t, h, http.MethodPost, "/api/v1/providers", "acme.soloapi.test", ws2AdminTok, map[string]any{
		"workspace_id": ws2.ID,
		"slug":         "prov-ws2",
		"name":         "WS2 Provider",
		"protocol":     "openai",
		"base_url":     "https://ws2.example.test",
		"api_key":      "sk-ws2",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("ws2admin create provider: %d %s", rec.Code, rec.Body.String())
	}
	var provWS2 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &provWS2)

	// Cross-workspace denials: ws2admin targeting WS1 resources MUST return 403;
	// ws1admin & sysAdminWS1 targeting WS2 resources MUST return 403!
	assertDenied := func(label string, r *httptest.ResponseRecorder) {
		t.Helper()
		if r.Code != http.StatusForbidden && r.Code != http.StatusNotFound {
			t.Fatalf("%s: expected 403/404, got %d %s", label, r.Code, r.Body.String())
		}
	}

	assertDenied("ws2admin read ws1 members", doJSON(t, h, http.MethodGet, "/api/v1/workspaces/"+initRes.WorkspaceID+"/members", "main.soloapi.test", ws2AdminTok, nil))
	assertDenied("ws2admin patch ws1 provider", doJSON(t, h, http.MethodPatch, "/api/v1/providers/"+provWS1.ID, "main.soloapi.test", ws2AdminTok, map[string]any{"name": "hijack"}))
	assertDenied("ws2admin update ws1 route", doJSON(t, h, http.MethodPatch, "/api/v1/routes/"+routeWS1.ID, "main.soloapi.test", ws2AdminTok, map[string]any{"priority": 1}))
	assertDenied("ws2admin create cross-ws route", doJSON(t, h, http.MethodPost, "/api/v1/capabilities/"+capWS1.ID+"/routes", "main.soloapi.test", ws2AdminTok, map[string]any{"provider_id": provWS2.ID, "upstream_model": "x"}))
	assertDenied("ws1admin list ws2 providers via slug header", doJSONWithHeaders(t, h, http.MethodGet, "/api/v1/providers", "main.soloapi.test", ws1AdminTok, map[string]string{"X-SoloAPI-Workspace-Slug": "acme"}, nil))
	assertDenied("production selector rejects nonmembers", doJSONWithHeaders(t, prod, http.MethodGet, "/api/v1/auth/me", "main.soloapi.test", ws1AdminTok, map[string]string{"X-SoloAPI-Admin-Workspace": "acme"}, nil))
	assertDenied("ws1admin list ws2 providers via admin selector", doJSONWithHeaders(t, h, http.MethodGet, "/api/v1/providers", "main.soloapi.test", ws1AdminTok, map[string]string{"X-SoloAPI-Admin-Workspace": "acme"}, nil))
	assertDenied("ws1admin list ws2 users", doJSON(t, h, http.MethodGet, "/api/v1/users?workspace_id="+ws2.ID, "main.soloapi.test", ws1AdminTok, nil))
	assertDenied("ws1admin credit ws2 user", doJSON(t, h, http.MethodPost, "/api/v1/billing/credit", "main.soloapi.test", ws1AdminTok, map[string]any{"workspace_id": ws2.ID, "user_id": ws2AdminID, "amount_nano_usd": 1000}))
	assertDenied("ws1admin update ws1 payment account ok; ws2admin denied", doJSON(t, h, http.MethodPatch, "/api/v1/payment/accounts/"+acctWS1.ID, "main.soloapi.test", ws2AdminTok, map[string]any{"is_active": false}))
	assertDenied("ws1admin list app2 deployments", doJSON(t, h, http.MethodGet, "/api/v1/apps/"+app2.ID+"/deployments", "main.soloapi.test", ws1AdminTok, nil))
	assertDenied("ws1admin list ws2 logs", doJSON(t, h, http.MethodGet, "/api/v1/request-logs?workspace_id="+ws2.ID, "main.soloapi.test", ws1AdminTok, nil))
	assertDenied("ws1admin overview ws2", doJSON(t, h, http.MethodGet, "/api/v1/analytics/overview?workspace_id="+ws2.ID, "main.soloapi.test", ws1AdminTok, nil))
	assertDenied("sysAdminWS1 list ws2 providers", doJSON(t, h, http.MethodGet, "/api/v1/providers?workspace_id="+ws2.ID, "main.soloapi.test", sysAdminWS1Tok, nil))

	// Same-workspace plain member can read members (workspace:read) but is denied all admin write/read ops (403)
	rec = doJSON(t, h, http.MethodGet, "/api/v1/workspaces/"+initRes.WorkspaceID+"/members", "main.soloapi.test", ws1MemberTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("ws1member read members: %d %s", rec.Code, rec.Body.String())
	}
	assertDenied("ws1member list providers", doJSON(t, h, http.MethodGet, "/api/v1/providers", "main.soloapi.test", ws1MemberTok, nil))
	assertDenied("ws1member invite member", doJSON(t, h, http.MethodPost, "/api/v1/workspaces/"+initRes.WorkspaceID+"/invitations", "main.soloapi.test", ws1MemberTok, map[string]any{"email": "x@y.com", "role": "member"}))
	assertDenied("ws1member list workspaces", doJSON(t, h, http.MethodGet, "/api/v1/workspaces", "main.soloapi.test", ws1MemberTok, nil))
	assertDenied("ws1member list workspace logs", doJSON(t, h, http.MethodGet, "/api/v1/request-logs?workspace_id="+initRes.WorkspaceID, "main.soloapi.test", ws1MemberTok, nil))

	// Workspace list returns only WS1 for ws1admin, and only WS2 for ws2admin
	rec = doJSON(t, h, http.MethodGet, "/api/v1/workspaces", "main.soloapi.test", ws1AdminTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("ws1admin list workspaces: %d %s", rec.Code, rec.Body.String())
	}
	var wsList struct {
		Workspaces []struct {
			ID string `json:"id"`
		} `json:"workspaces"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &wsList)
	if len(wsList.Workspaces) != 1 || wsList.Workspaces[0].ID != initRes.WorkspaceID {
		t.Fatalf("expected only WS1 for ws1admin, got %+v", wsList.Workspaces)
	}

	// Verify role update of ws1AdminID to member and back to admin by ws1Owner
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/workspaces/"+initRes.WorkspaceID+"/members/"+ws1AdminID, "main.soloapi.test", ws1OwnerTok, map[string]any{"role": "member"})
	if rec.Code != http.StatusOK {
		t.Fatalf("demote ws1admin: %d %s", rec.Code, rec.Body.String())
	}
	assertDenied("demoted ws1admin cannot list providers", doJSON(t, h, http.MethodGet, "/api/v1/providers", "main.soloapi.test", ws1AdminTok, nil))
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/workspaces/"+initRes.WorkspaceID+"/members/"+ws1AdminID, "main.soloapi.test", ws1OwnerTok, map[string]any{"role": "admin"})
	if rec.Code != http.StatusOK {
		t.Fatalf("re-promote ws1admin: %d %s", rec.Code, rec.Body.String())
	}
}
