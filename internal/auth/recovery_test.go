package auth_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/migrations"
)

func authTestDSN() string {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable"
	}
	return dsn
}

func doAuthJSON(t *testing.T, h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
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

func TestMigration0011UpgradeFrom0010(t *testing.T) {
	ctx := context.Background()
	pool, err := db.Connect(ctx, authTestDSN())
	if err != nil {
		t.Fatalf("connect test db: %v", err)
	}
	t.Cleanup(pool.Close)

	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`); err != nil {
		t.Fatalf("reset schema: %v", err)
	}

	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatalf("readdir migrations: %v", err)
	}
	var pre []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") && e.Name() < "0011" {
			pre = append(pre, e.Name())
		}
	}
	sort.Strings(pre)
	if len(pre) == 0 {
		t.Fatalf("expected pre-0011 migrations")
	}

	if _, err := pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW())`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	for _, fname := range pre {
		sqlBytes, err := fs.ReadFile(migrations.FS, fname)
		if err != nil {
			t.Fatalf("read %s: %v", fname, err)
		}
		if _, err := pool.Exec(ctx, string(sqlBytes)); err != nil {
			t.Fatalf("exec %s: %v", fname, err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1) ON CONFLICT DO NOTHING`, fname); err != nil {
			t.Fatalf("record %s: %v", fname, err)
		}
	}

	wsID := uuid.New()
	appID := uuid.New()
	userID := uuid.New()
	pkgID := uuid.New()
	codeID := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO workspaces (id, slug, name, is_default) VALUES ($1, 'pre11', 'Pre 0011', true)`, wsID); err != nil {
		t.Fatalf("insert ws: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO apps (id, workspace_id, slug, name, kind, is_default) VALUES ($1, $2, 'solomux', 'SoloMux', 'solomux', true)`, appID, wsID); err != nil {
		t.Fatalf("insert app: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, workspace_id, app_id, email, password_hash, display_name) VALUES ($1, $2, $3, 'u@pre11.test', 'hash', 'U')`, userID, wsID, appID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO credit_packages (id, workspace_id, app_id, name, credit_nano_usd, price_minor, currency) VALUES ($1, $2, $3, 'Pack', 1000000000, 100, 'USD')`, pkgID, wsID, appID); err != nil {
		t.Fatalf("insert pkg: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO redemption_codes (id, workspace_id, app_id, code_hash, code_hint, credit_nano_usd) VALUES ($1, $2, $3, 'hash11', 'SOLO-11', 1000000000)`, codeID, wsID, appID); err != nil {
		t.Fatalf("insert code: %v", err)
	}

	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("apply 0011+: %v", err)
	}

	var emailVerifiedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT email_verified_at FROM users WHERE id = $1`, userID).Scan(&emailVerifiedAt); err != nil || emailVerifiedAt != nil {
		t.Fatalf("expected nil email_verified_at, err=%v got=%v", err, emailVerifiedAt)
	}
	var archivedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT archived_at FROM credit_packages WHERE id = $1`, pkgID).Scan(&archivedAt); err != nil || archivedAt != nil {
		t.Fatalf("expected nil archived_at, err=%v got=%v", err, archivedAt)
	}
	var batchLabel string
	var disabledAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT batch_label, disabled_at FROM redemption_codes WHERE id = $1`, codeID).Scan(&batchLabel, &disabledAt); err != nil || batchLabel != "" || disabledAt != nil {
		t.Fatalf("unexpected upgraded redemption_code: err=%v batch=%q disabled=%v", err, batchLabel, disabledAt)
	}
}

func TestEmailVerificationPasswordResetAndSessions(t *testing.T) {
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
		WorkspaceName: "Recovery Test",
		WorkspaceSlug: "recovery-test",
		Email:         "owner@recovery.test",
		Password:      "InitialPass123!",
	})
	if err != nil {
		t.Fatalf("setup init: %v", err)
	}

	// Register user and create a second login session
	regRec := doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/register", "", map[string]any{
		"email":        "user@recovery.test",
		"password":     "PassOne123!",
		"display_name": "Recovery User",
	})
	if regRec.Code != http.StatusCreated {
		t.Fatalf("register user: %d %s", regRec.Code, regRec.Body.String())
	}
	var regRes struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(regRec.Body.Bytes(), &regRes)

	loginRec := doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/login", "", map[string]any{
		"email":    "user@recovery.test",
		"password": "PassOne123!",
	})
	if loginRec.Code != http.StatusOK {
		t.Fatalf("second login: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var loginRes struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginRes)

	// 1. Session listing & individual session revocation
	sessRec := doAuthJSON(t, r, http.MethodGet, "/api/v1/auth/sessions", loginRes.Token, nil)
	if sessRec.Code != http.StatusOK {
		t.Fatalf("list sessions: %d %s", sessRec.Code, sessRec.Body.String())
	}
	var sessOut struct {
		Sessions []auth.SessionItem `json:"sessions"`
	}
	_ = json.Unmarshal(sessRec.Body.Bytes(), &sessOut)
	if len(sessOut.Sessions) != 2 {
		t.Fatalf("expected 2 sessions, got %+v", sessOut.Sessions)
	}
	var firstSessID uuid.UUID
	for _, s := range sessOut.Sessions {
		if !s.IsCurrent {
			firstSessID = s.ID
		}
	}
	if firstSessID == uuid.Nil {
		t.Fatalf("expected one non-current session id")
	}
	revRec := doAuthJSON(t, r, http.MethodDelete, "/api/v1/auth/sessions/"+firstSessID.String(), loginRes.Token, nil)
	if revRec.Code != http.StatusOK {
		t.Fatalf("revoke first session: %d %s", revRec.Code, revRec.Body.String())
	}
	if meOld := doAuthJSON(t, r, http.MethodGet, "/api/v1/auth/me", regRes.Token, nil); meOld.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for revoked session, got %d", meOld.Code)
	}

	// 2. Email verification: request, verify single-use, and rate limit (4th request -> 429)
	for i := 0; i < 3; i++ {
		reqCode := doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/request-email-verification", loginRes.Token, nil)
		if reqCode.Code != http.StatusOK {
			t.Fatalf("request verify %d: %d %s", i, reqCode.Code, reqCode.Body.String())
		}
	}
	rateLimited := doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/request-email-verification", loginRes.Token, nil)
	if rateLimited.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 4th verification request, got %d %s", rateLimited.Code, rateLimited.Body.String())
	}
	verifyMsg, ok := mailer.LastFor("user@recovery.test", "email_verify")
	if !ok || len(verifyMsg.Code) != 6 {
		t.Fatalf("expected captured 6-digit verification email, got ok=%v msg=%+v", ok, verifyMsg)
	}

	// Wrong code fails
	badVerify := doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/verify-email", loginRes.Token, map[string]any{"code": "000000"})
	if badVerify.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on wrong verification code, got %d", badVerify.Code)
	}

	// Correct code verifies and cannot be reused
	goodVerify := doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/verify-email", loginRes.Token, map[string]any{"code": verifyMsg.Code})
	if goodVerify.Code != http.StatusOK {
		t.Fatalf("verify email: %d %s", goodVerify.Code, goodVerify.Body.String())
	}
	reuseVerify := doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/verify-email", loginRes.Token, map[string]any{"code": verifyMsg.Code})
	if reuseVerify.Code != http.StatusBadRequest {
		t.Fatalf("expected single-use rejection on code reuse, got %d", reuseVerify.Code)
	}
	meAfterVerify := doAuthJSON(t, r, http.MethodGet, "/api/v1/auth/me", loginRes.Token, nil)
	var mePayload struct {
		User auth.Principal `json:"user"`
	}
	_ = json.Unmarshal(meAfterVerify.Body.Bytes(), &mePayload)
	if mePayload.User.EmailVerifiedAt == nil {
		t.Fatalf("expected email_verified_at populated in /auth/me")
	}

	// 3. Password reset: request reset -> reset revokes all active sessions -> single-use code -> new password logs in
	// Create another active session first
	loginRec2 := doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/login", "", map[string]any{
		"email":    "user@recovery.test",
		"password": "PassOne123!",
	})
	var loginRes2 struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(loginRec2.Body.Bytes(), &loginRes2)

	resetReq := doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/request-password-reset", "", map[string]any{
		"email": "user@recovery.test",
	})
	if resetReq.Code != http.StatusOK {
		t.Fatalf("request password reset: %d %s", resetReq.Code, resetReq.Body.String())
	}
	resetMsg, ok := mailer.LastFor("user@recovery.test", "password_reset")
	if !ok || len(resetMsg.Code) != 6 {
		t.Fatalf("expected captured password reset code, got ok=%v msg=%+v", ok, resetMsg)
	}

	resetApply := doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/reset-password", "", map[string]any{
		"email":        "user@recovery.test",
		"code":         resetMsg.Code,
		"new_password": "BrandNewPass456!",
	})
	if resetApply.Code != http.StatusOK {
		t.Fatalf("reset password: %d %s", resetApply.Code, resetApply.Body.String())
	}

	// Prior sessions must be revoked
	for idx, tok := range []string{loginRes.Token, loginRes2.Token} {
		check := doAuthJSON(t, r, http.MethodGet, "/api/v1/auth/me", tok, nil)
		if check.Code != http.StatusUnauthorized {
			t.Fatalf("expected prior session %d revoked after password reset, got %d", idx, check.Code)
		}
	}
	// Reset code cannot be reused
	reuseReset := doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/reset-password", "", map[string]any{
		"email":        "user@recovery.test",
		"code":         resetMsg.Code,
		"new_password": "AnotherPass789!",
	})
	if reuseReset.Code != http.StatusBadRequest {
		t.Fatalf("expected single-use reset code rejection, got %d", reuseReset.Code)
	}
	// Old password fails, new password succeeds (and owner untouched)
	oldLogin := doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/login", "", map[string]any{
		"email":    "user@recovery.test",
		"password": "PassOne123!",
	})
	if oldLogin.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for old password, got %d", oldLogin.Code)
	}
	newLogin := doAuthJSON(t, r, http.MethodPost, "/api/v1/auth/login", "", map[string]any{
		"email":    "user@recovery.test",
		"password": "BrandNewPass456!",
	})
	if newLogin.Code != http.StatusOK {
		t.Fatalf("expected 200 for new password, got %d %s", newLogin.Code, newLogin.Body.String())
	}
	_ = initRes
}
