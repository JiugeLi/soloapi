package auth_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/migrations"
)

const sessionCookieName = "soloapi_session"

func doAuthWithHeaders(t *testing.T, h http.Handler, method, path string, headers map[string]string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func findSessionCookie(t *testing.T, rec *httptest.ResponseRecorder, label string) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			return c
		}
	}
	t.Fatalf("%s: response did not set the %s cookie (Set-Cookie=%q)", label, sessionCookieName, rec.Header().Values("Set-Cookie"))
	return nil
}

// The browser console must be able to keep a session without a script-readable
// bearer token. Login, registration and setup issue an HttpOnly session cookie,
// that cookie alone authenticates reads, and cookie-authenticated writes must
// carry the CSRF header. Bearer clients keep working unchanged.
func TestSessionCookieIsHttpOnlyAndGuardsCookieWrites(t *testing.T) {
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
	authSvc.SetMailer(&auth.MemoryMailer{})
	r := chi.NewRouter()
	r.Use(authSvc.WorkspaceMiddleware)
	authSvc.RegisterRoutes(r)

	// 1. First-run setup issues the session cookie alongside the JSON token.
	setupRec := doAuthWithHeaders(t, r, http.MethodPost, "/api/v1/setup/init", nil, map[string]any{
		"workspace_name": "Cookie Session Test",
		"workspace_slug": "cookie-session-test",
		"email":          "owner@cookie-session.test",
		"password":       "OwnerPass123!",
	})
	if setupRec.Code != http.StatusCreated {
		t.Fatalf("setup init: %d %s", setupRec.Code, setupRec.Body.String())
	}
	var setupRes struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(setupRec.Body.Bytes(), &setupRes); err != nil || setupRes.Token == "" {
		t.Fatalf("setup init did not return a bearer token: %s", setupRec.Body.String())
	}
	setupCookie := findSessionCookie(t, setupRec, "setup init")
	if setupCookie.Value != setupRes.Token {
		t.Fatalf("setup cookie value does not match issued token")
	}
	if !setupCookie.HttpOnly {
		t.Fatalf("setup cookie must be HttpOnly so scripts cannot read the session token")
	}
	if setupCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("setup cookie SameSite = %v, want Lax", setupCookie.SameSite)
	}
	if setupCookie.Path != "/" {
		t.Fatalf("setup cookie Path = %q, want /", setupCookie.Path)
	}
	if setupCookie.MaxAge <= 0 && setupCookie.Expires.IsZero() {
		t.Fatalf("setup cookie must be persistent, not a browser-session cookie")
	}
	if setupCookie.Secure {
		t.Fatalf("plain HTTP setup must not force Secure, otherwise the local console cannot store the cookie")
	}

	// 2. Login and registration also set the cookie; HTTPS requests mark it Secure.
	loginRec := doAuthWithHeaders(t, r, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"X-Forwarded-Proto": "https",
	}, map[string]any{
		"email":    "owner@cookie-session.test",
		"password": "OwnerPass123!",
	})
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var loginRes struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(loginRec.Body.Bytes(), &loginRes); err != nil || loginRes.Token == "" {
		t.Fatalf("login did not return a bearer token: %s", loginRec.Body.String())
	}
	loginCookie := findSessionCookie(t, loginRec, "login")
	if !loginCookie.HttpOnly || loginCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("login cookie must be HttpOnly + SameSite=Lax, got %+v", loginCookie)
	}
	if !loginCookie.Secure {
		t.Fatalf("cookie served over HTTPS must carry the Secure attribute")
	}

	regRec := doAuthWithHeaders(t, r, http.MethodPost, "/api/v1/auth/register", nil, map[string]any{
		"email":        "buyer@cookie-session.test",
		"password":     "BuyerPass123!",
		"display_name": "Buyer",
	})
	if regRec.Code != http.StatusCreated {
		t.Fatalf("register: %d %s", regRec.Code, regRec.Body.String())
	}
	regCookie := findSessionCookie(t, regRec, "register")
	if !regCookie.HttpOnly || regCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("register cookie must be HttpOnly + SameSite=Lax, got %+v", regCookie)
	}

	// 3. The cookie alone authenticates reads.
	cookieHeader := map[string]string{"Cookie": sessionCookieName + "=" + loginCookie.Value}
	meRec := doAuthWithHeaders(t, r, http.MethodGet, "/api/v1/auth/me", cookieHeader, nil)
	if meRec.Code != http.StatusOK {
		t.Fatalf("cookie-only /auth/me: %d %s", meRec.Code, meRec.Body.String())
	}
	var meRes struct {
		User struct {
			Email string `json:"email"`
		} `json:"user"`
	}
	if err := json.Unmarshal(meRec.Body.Bytes(), &meRes); err != nil || meRes.User.Email != "owner@cookie-session.test" {
		t.Fatalf("cookie-only /auth/me returned %s", meRec.Body.String())
	}

	// 4. A cookie-authenticated write without the CSRF header is rejected and the
	//    session stays usable.
	noCSRF := doAuthWithHeaders(t, r, http.MethodPost, "/api/v1/auth/logout", cookieHeader, nil)
	assertErrorCode(t, noCSRF, http.StatusForbidden, "csrf_required", "cookie write without CSRF header")
	if meAgain := doAuthWithHeaders(t, r, http.MethodGet, "/api/v1/auth/me", cookieHeader, nil); meAgain.Code != http.StatusOK {
		t.Fatalf("rejected cookie write must not revoke the session: %d %s", meAgain.Code, meAgain.Body.String())
	}

	// 5. With the CSRF header the write succeeds and clears the cookie.
	withCSRF := map[string]string{
		"Cookie":         sessionCookieName + "=" + loginCookie.Value,
		"X-SoloAPI-CSRF": "1",
	}
	logoutRec := doAuthWithHeaders(t, r, http.MethodPost, "/api/v1/auth/logout", withCSRF, nil)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("cookie logout with CSRF header: %d %s", logoutRec.Code, logoutRec.Body.String())
	}
	cleared := findSessionCookie(t, logoutRec, "logout")
	if cleared.Value != "" || cleared.MaxAge >= 0 {
		t.Fatalf("logout must expire the session cookie, got value=%q maxAge=%d", cleared.Value, cleared.MaxAge)
	}
	if meAfter := doAuthWithHeaders(t, r, http.MethodGet, "/api/v1/auth/me", cookieHeader, nil); meAfter.Code != http.StatusUnauthorized {
		t.Fatalf("revoked cookie session must be rejected: %d %s", meAfter.Code, meAfter.Body.String())
	}

	// 6. Bearer clients keep working without the CSRF header.
	bearerLogout := doAuthWithHeaders(t, r, http.MethodPost, "/api/v1/auth/logout", map[string]string{
		"Authorization": "Bearer " + setupRes.Token,
	}, nil)
	if bearerLogout.Code != http.StatusOK {
		t.Fatalf("bearer logout without CSRF header: %d %s", bearerLogout.Code, bearerLogout.Body.String())
	}

	// 7. A Bearer header wins over a stale cookie: the request is not treated as cookie auth.
	staleCookie := map[string]string{
		"Cookie":        sessionCookieName + "=" + loginCookie.Value,
		"Authorization": "Bearer " + regCookie.Value,
	}
	apiKeyRec := doAuthWithHeaders(t, r, http.MethodPost, "/api/v1/api-keys", staleCookie, map[string]any{
		"name": "created-via-bearer",
	})
	if apiKeyRec.Code != http.StatusCreated {
		t.Fatalf("bearer-authenticated write with stale cookie must not require CSRF header: %d %s", apiKeyRec.Code, apiKeyRec.Body.String())
	}
}
