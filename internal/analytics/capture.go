package analytics

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/httpx"
)

const (
	defaultCaptureRetentionHours = 24
	maxCaptureRetentionHours     = 168
	maxCapturedBodyBytes         = 32 * 1024
)

var (
	reBearerSecret = regexp.MustCompile(`(?i)\b(Bearer\s+)([A-Za-z0-9._~+/=-]{6,})`)
	reTokenPrefix  = regexp.MustCompile(`\b(sk-[A-Za-z0-9_-]{6,}|rt-solo-[A-Za-z0-9_-]{6,}|wsinv_[A-Za-z0-9_-]{6,}|rk_[A-Za-z0-9_-]{6,})\b`)
	reJSONSecret   = regexp.MustCompile(`(?i)("?(?:api_key|apikey|secret|password|token|authorization|access_token|refresh_token)"?\s*:\s*")([^"]+)(")`)
)

// SessionCapture stores an opt-in, redacted request/response exchange with expiry.
type SessionCapture struct {
	ID              uuid.UUID         `json:"id"`
	RequestID       string            `json:"request_id"`
	WorkspaceID     uuid.UUID         `json:"workspace_id"`
	AppID           uuid.UUID         `json:"app_id"`
	UserID          *uuid.UUID        `json:"user_id,omitempty"`
	Protocol        string            `json:"protocol"`
	RequestHeaders  map[string]string `json:"request_headers"`
	RequestBody     string            `json:"request_body"`
	ResponseHeaders map[string]string `json:"response_headers"`
	ResponseBody    string            `json:"response_body"`
	ExpiresAt       time.Time         `json:"expires_at"`
	CreatedAt       time.Time         `json:"created_at"`
}

func isSensitiveHeader(k string) bool {
	lk := strings.ToLower(strings.TrimSpace(k))
	return lk == "authorization" || lk == "x-api-key" || lk == "api-key" ||
		lk == "cookie" || lk == "set-cookie" || lk == "x-soloapi-runtime-token" ||
		strings.Contains(lk, "secret") || strings.Contains(lk, "token")
}

func redactHeaderMap(src map[string]string) map[string]string {
	out := make(map[string]string, len(src))
	for k, v := range src {
		if isSensitiveHeader(k) {
			out[k] = "[REDACTED]"
		} else {
			out[k] = RedactText(v)
		}
	}
	return out
}

// RedactHeaders copies headers and replaces secret/credential header values with [REDACTED].
func RedactHeaders(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for k, vals := range h {
		if isSensitiveHeader(k) {
			out[k] = "[REDACTED]"
			continue
		}
		out[k] = RedactText(strings.Join(vals, ", "))
	}
	return out
}

// RedactText masks Bearer tokens, API keys, runtime tokens, and secret JSON fields,
// and caps body capture length at 32KB.
func RedactText(raw string) string {
	if raw == "" {
		return ""
	}
	if len(raw) > maxCapturedBodyBytes {
		raw = raw[:maxCapturedBodyBytes] + "\n...[TRUNCATED]"
	}
	raw = reBearerSecret.ReplaceAllString(raw, `${1}[REDACTED]`)
	raw = reTokenPrefix.ReplaceAllString(raw, `[REDACTED]`)
	raw = reJSONSecret.ReplaceAllString(raw, `${1}[REDACTED]${3}`)
	return raw
}

// WorkspaceCapturePolicy reads whether opt-in session capture is enabled for a workspace.
// Disabled by default when absent.
func (w *Writer) WorkspaceCapturePolicy(ctx context.Context, workspaceID uuid.UUID) (bool, time.Duration, error) {
	var rawCfg []byte
	err := w.pool.QueryRow(ctx, `SELECT solomux_config FROM workspaces WHERE id = $1`, workspaceID).Scan(&rawCfg)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, 0, nil
		}
		return false, 0, err
	}
	var cfg struct {
		SessionCaptureEnabled        bool `json:"session_capture_enabled"`
		SessionCaptureRetentionHours int  `json:"session_capture_retention_hours"`
	}
	if len(rawCfg) > 0 {
		_ = json.Unmarshal(rawCfg, &cfg)
	}
	if !cfg.SessionCaptureEnabled {
		return false, 0, nil
	}
	hours := cfg.SessionCaptureRetentionHours
	if hours <= 0 {
		hours = defaultCaptureRetentionHours
	}
	if hours > maxCaptureRetentionHours {
		hours = maxCaptureRetentionHours
	}
	return true, time.Duration(hours) * time.Hour, nil
}

// SaveSessionCapture redacts and persists an opt-in session capture with explicit expiration.
func (w *Writer) SaveSessionCapture(ctx context.Context, cap SessionCapture) error {
	if cap.ID == uuid.Nil {
		cap.ID = uuid.New()
	}
	if cap.CreatedAt.IsZero() {
		cap.CreatedAt = time.Now().UTC()
	}
	if cap.ExpiresAt.IsZero() {
		cap.ExpiresAt = cap.CreatedAt.Add(defaultCaptureRetentionHours * time.Hour)
	}
	if cap.RequestHeaders == nil {
		cap.RequestHeaders = map[string]string{}
	}
	if cap.ResponseHeaders == nil {
		cap.ResponseHeaders = map[string]string{}
	}
	reqHeaders := redactHeaderMap(cap.RequestHeaders)
	respHeaders := redactHeaderMap(cap.ResponseHeaders)
	reqHBytes, _ := json.Marshal(reqHeaders)
	respHBytes, _ := json.Marshal(respHeaders)

	_, err := w.pool.Exec(ctx, `
		INSERT INTO request_session_captures (
			id, request_id, workspace_id, app_id, user_id, protocol,
			request_headers, request_body, response_headers, response_body,
			expires_at, created_at
		) VALUES (
			$1, $2, $3, $4, $5, $6,
			$7, $8, $9, $10,
			$11, $12
		)
		ON CONFLICT (request_id) DO NOTHING
	`,
		cap.ID, cap.RequestID, cap.WorkspaceID, cap.AppID, cap.UserID, cap.Protocol,
		reqHBytes, RedactText(cap.RequestBody), respHBytes, RedactText(cap.ResponseBody),
		cap.ExpiresAt, cap.CreatedAt,
	)
	return err
}

// PurgeExpiredSessionCaptures deletes captures past their expires_at retention timestamp.
func (w *Writer) PurgeExpiredSessionCaptures(ctx context.Context) (int64, error) {
	tag, err := w.pool.Exec(ctx, `DELETE FROM request_session_captures WHERE expires_at <= NOW()`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (w *Writer) handleGetSessionCapture(authSvc *auth.Service) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		reqID := strings.TrimSpace(chi.URLParam(r, "id"))
		if reqID == "" {
			httpx.WriteError(rw, http.StatusBadRequest, "bad_request", "missing request id")
			return
		}

		var (
			c          SessionCapture
			reqHBytes  []byte
			respHBytes []byte
		)
		err := w.pool.QueryRow(r.Context(), `
			SELECT id, request_id, workspace_id, app_id, user_id, protocol,
				request_headers, request_body, response_headers, response_body,
				expires_at, created_at
			FROM request_session_captures
			WHERE (request_id = $1 OR id::text = $1)
			  AND expires_at > NOW()
			LIMIT 1
		`, reqID).Scan(
			&c.ID, &c.RequestID, &c.WorkspaceID, &c.AppID, &c.UserID, &c.Protocol,
			&reqHBytes, &c.RequestBody, &respHBytes, &c.ResponseBody,
			&c.ExpiresAt, &c.CreatedAt,
		)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				httpx.WriteError(rw, http.StatusNotFound, "not_found", "session capture not found or expired")
				return
			}
			httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}

		ok, err := authSvc.CanAccessWorkspace(r.Context(), p, c.WorkspaceID, "analytics:read")
		if err != nil {
			httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if !ok {
			httpx.WriteError(rw, http.StatusForbidden, "forbidden", "missing required workspace permission: analytics:read")
			return
		}

		_ = json.Unmarshal(reqHBytes, &c.RequestHeaders)
		_ = json.Unmarshal(respHBytes, &c.ResponseHeaders)
		httpx.WriteJSON(rw, http.StatusOK, map[string]any{"capture": c})
	}
}
