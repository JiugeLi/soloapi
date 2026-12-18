package auth_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/migrations"
)

func assertErrorCode(t *testing.T, rec *httptest.ResponseRecorder, status int, code, label string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("%s: expected %d, got %d %s", label, status, rec.Code, rec.Body.String())
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: decode error body: %v", label, err)
	}
	if body.Error.Code != code {
		t.Fatalf("%s: expected error code %q, got %q (%s)", label, code, body.Error.Code, rec.Body.String())
	}
}

// Disabling an App must stop portal sessions, logins, registration and password
// recovery for that App, while leaving the default App usable and keeping existing
// rows (users, wallets, sessions) intact so re-enabling restores access.
func TestDisabledAppBlocksPortalAccessAndPreservesHistory(t *testing.T) {
	ctx := context.Background()
	pool, err := db.Connect(ctx, authTestDSN())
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
	mailer := &auth.MemoryMailer{}
	authSvc.SetMailer(mailer)

	r := chi.NewRouter()
	r.Use(authSvc.WorkspaceMiddleware)
	authSvc.RegisterRoutes(r)

	initRes, err := authSvc.SetupInit(ctx, auth.SetupInitInput{
		WorkspaceName: "App Status Test",
		WorkspaceSlug: "app-status-test",
		Email:         "owner@app-status.test",
		Password:      "OwnerPass123!",
	})
	if err != nil {
		t.Fatalf("setup init: %v", err)
	}

	appID := uuid.New()
	if _, err := pool.Exec(ctx, `
		INSERT INTO apps (id, workspace_id, slug, name, kind, is_default, status)
		VALUES ($1, $2, 'shop', 'Shop', 'app', false, 'active')
	`, appID, initRes.WorkspaceID); err != nil {
		t.Fatalf("insert second app: %v", err)
	}

	// Baseline: an active App accepts registration, sessions, login and recovery.
	regRec := doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/register", "", map[string]any{
		"app_id":       appID.String(),
		"email":        "buyer@shop.test",
		"password":     "BuyerPass123!",
		"display_name": "Buyer",
	})
	if regRec.Code != http.StatusCreated {
		t.Fatalf("register app user: %d %s", regRec.Code, regRec.Body.String())
	}
	var regRes struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(regRec.Body.Bytes(), &regRes)
	buyerToken := regRes.Token
	if buyerToken == "" {
		t.Fatalf("expected registration token")
	}

	if me := doAuthJSON(t, r, http.MethodGet, "/api/v1/auth/me", buyerToken, nil); me.Code != http.StatusOK {
		t.Fatalf("active app session: %d %s", me.Code, me.Body.String())
	}
	if login := doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/login", "", map[string]any{
		"app_id":   appID.String(),
		"email":    "buyer@shop.test",
		"password": "BuyerPass123!",
	}); login.Code != http.StatusOK {
		t.Fatalf("active app login: %d %s", login.Code, login.Body.String())
	}
	if reqReset := doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/request-password-reset", "", map[string]any{
		"app_id": appID.String(),
		"email":  "buyer@shop.test",
	}); reqReset.Code != http.StatusOK {
		t.Fatalf("active app password reset request: %d %s", reqReset.Code, reqReset.Body.String())
	}
	mailCountBeforeDisable := len(mailer.Messages())

	// Disable the App.
	if _, err := pool.Exec(ctx, `UPDATE apps SET status = 'disabled' WHERE id = $1`, appID); err != nil {
		t.Fatalf("disable app: %v", err)
	}

	assertErrorCode(t,
		doAuthJSON(t, r, http.MethodGet, "/api/v1/auth/me", buyerToken, nil),
		http.StatusForbidden, "app_disabled", "disabled app existing session")
	assertErrorCode(t,
		doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/login", "", map[string]any{
			"app_id":   appID.String(),
			"email":    "buyer@shop.test",
			"password": "BuyerPass123!",
		}),
		http.StatusForbidden, "app_disabled", "disabled app login")
	assertErrorCode(t,
		doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/register", "", map[string]any{
			"app_id":       appID.String(),
			"email":        "second@shop.test",
			"password":     "SecondPass123!",
			"display_name": "Second",
		}),
		http.StatusForbidden, "app_disabled", "disabled app registration")
	assertErrorCode(t,
		doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/request-password-reset", "", map[string]any{
			"app_id": appID.String(),
			"email":  "buyer@shop.test",
		}),
		http.StatusForbidden, "app_disabled", "disabled app password reset request")
	if got := len(mailer.Messages()); got != mailCountBeforeDisable {
		t.Fatalf("disabled app queued a password reset email: mail count %d -> %d", mailCountBeforeDisable, got)
	}
	assertErrorCode(t,
		doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/reset-password", "", map[string]any{
			"app_id":       appID.String(),
			"email":        "buyer@shop.test",
			"code":         "000000",
			"new_password": "ChangedPass123!",
		}),
		http.StatusForbidden, "app_disabled", "disabled app password reset")
	// No session was created for the rejected login/registration attempts.
	var userCount, walletCount, sessionCount int
	if err := pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM users WHERE app_id = $1),
		       (SELECT count(*) FROM wallets WHERE app_id = $1),
		       (SELECT count(*) FROM auth_sessions WHERE app_id = $1)
	`, appID).Scan(&userCount, &walletCount, &sessionCount); err != nil {
		t.Fatalf("count app rows: %v", err)
	}
	if userCount != 1 || walletCount != 1 || sessionCount < 1 {
		t.Fatalf("disabling app must preserve existing rows: users=%d wallets=%d sessions=%d", userCount, walletCount, sessionCount)
	}

	// The default SoloMux App in the same Workspace keeps working.
	if me := doAuthJSON(t, r, http.MethodGet, "/api/v1/auth/me", initRes.Token, nil); me.Code != http.StatusOK {
		t.Fatalf("default app session affected by disabling another app: %d %s", me.Code, me.Body.String())
	}
	if login := doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/login", "", map[string]any{
		"email":    "owner@app-status.test",
		"password": "OwnerPass123!",
	}); login.Code != http.StatusOK {
		t.Fatalf("default app login affected by disabling another app: %d %s", login.Code, login.Body.String())
	}

	// Re-enabling restores access; the stored rows were never deleted.
	if _, err := pool.Exec(ctx, `UPDATE apps SET status = 'active' WHERE id = $1`, appID); err != nil {
		t.Fatalf("re-enable app: %v", err)
	}
	if me := doAuthJSON(t, r, http.MethodGet, "/api/v1/auth/me", buyerToken, nil); me.Code != http.StatusOK {
		t.Fatalf("re-enabled app session: %d %s", me.Code, me.Body.String())
	}
	if login := doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/login", "", map[string]any{
		"app_id":   appID.String(),
		"email":    "buyer@shop.test",
		"password": "BuyerPass123!",
	}); login.Code != http.StatusOK {
		t.Fatalf("re-enabled app login: %d %s", login.Code, login.Body.String())
	}
	if reg := doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/register", "", map[string]any{
		"app_id":       appID.String(),
		"email":        "second@shop.test",
		"password":     "SecondPass123!",
		"display_name": "Second",
	}); reg.Code != http.StatusCreated {
		t.Fatalf("re-enabled app registration: %d %s", reg.Code, reg.Body.String())
	}
}
