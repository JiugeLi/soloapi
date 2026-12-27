package auth

import (
	"net/http"
	"strings"
	"time"
)

const (
	// SessionCookieName carries the portal session for browser clients. The value
	// is the same opaque token that login/register/setup return in JSON, but the
	// cookie is HttpOnly so page scripts cannot read it.
	SessionCookieName = "soloapi_session"
	// CSRFHeader must be sent with the literal value CSRFHeaderValue on
	// cookie-authenticated state-changing requests. Cross-site forms and simple
	// requests cannot set custom headers, so this blocks cookie-forced writes.
	CSRFHeader      = "X-SoloAPI-CSRF"
	CSRFHeaderValue = "1"
)

// setSessionCookie issues the HttpOnly session cookie for the given token.
func setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   requestIsHTTPS(r),
		SameSite: http.SameSiteLaxMode,
		Expires:  time.Now().UTC().Add(sessionTTL),
		MaxAge:   int(sessionTTL.Seconds()),
	})
}

// clearSessionCookie expires the session cookie on logout.
func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   requestIsHTTPS(r),
		SameSite: http.SameSiteLaxMode,
		Expires:  time.Unix(0, 0).UTC(),
		MaxAge:   -1,
	})
}

// requestIsHTTPS reports whether the client reached Core over TLS, directly or
// through a TLS-terminating proxy. Plain-HTTP local installs must not receive a
// Secure cookie, otherwise the console could never store it.
func requestIsHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

// sessionTokenFromRequest returns the session token and whether it came from the
// cookie (true) or an Authorization bearer header (false). A bearer header always
// wins so API clients are never treated as cookie-authenticated requests.
func sessionTokenFromRequest(r *http.Request) (string, bool) {
	if token := bearerToken(r); token != "" {
		return token, false
	}
	if c, err := r.Cookie(SessionCookieName); err == nil {
		if token := strings.TrimSpace(c.Value); token != "" {
			return token, true
		}
	}
	return "", false
}

func isSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	}
	return false
}

// hasCSRFHeader reports whether the request carries the custom CSRF header that
// browser clients send on every state-changing call.
func hasCSRFHeader(r *http.Request) bool {
	return strings.TrimSpace(r.Header.Get(CSRFHeader)) == CSRFHeaderValue
}
