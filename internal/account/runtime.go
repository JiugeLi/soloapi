package account

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/crypto"
	"github.com/JiugeLi/soloapi/internal/httpx"
)

type runtimeCtxKey string

const ctxAppRuntimeKey runtimeCtxKey = "soloapi_app_runtime"

type appRuntimeContext struct {
	AppID         uuid.UUID
	AppSlug       string
	AppName       string
	WorkspaceID   uuid.UUID
	WorkspaceSlug string
	WorkspaceName string
}

// RuntimeHandler exposes /api/v1/app-runtime/* for deployed Apps (e.g. on Cloudflare Workers).
type RuntimeHandler struct {
	pool    *pgxpool.Pool
	authSvc *auth.Service
	ledger  *billing.Ledger
}

// NewRuntimeHandler creates a RuntimeHandler.
func NewRuntimeHandler(pool *pgxpool.Pool, authSvc *auth.Service, ledger *billing.Ledger) *RuntimeHandler {
	return &RuntimeHandler{
		pool:    pool,
		authSvc: authSvc,
		ledger:  ledger,
	}
}

// RegisterRoutes mounts runtime endpoints authenticated by SOLOAPI_RUNTIME_TOKEN + X-SoloAPI-App-Id.
func (h *RuntimeHandler) RegisterRoutes(r chi.Router) {
	r.Group(func(rr chi.Router) {
		rr.Use(h.requireRuntimeToken)

		rr.Get("/api/v1/app-runtime/config", h.handleConfig)
		rr.Post("/api/v1/app-runtime/auth/register", h.handleAuthRegister)
		rr.Post("/api/v1/app-runtime/auth/login", h.handleAuthLogin)
		rr.Post("/api/v1/app-runtime/credits/reserve", h.handleCreditReserve)
		rr.Post("/api/v1/app-runtime/credits/settle", h.handleCreditSettle)
		rr.Post("/api/v1/app-runtime/credits/release", h.handleCreditRelease)
	})
}

func (h *RuntimeHandler) requireRuntimeToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		appIDStr := strings.TrimSpace(r.Header.Get("X-SoloAPI-App-Id"))
		appID, err := uuid.Parse(appIDStr)
		if err != nil {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid X-SoloAPI-App-Id")
			return
		}
		authHdr := strings.TrimSpace(r.Header.Get("Authorization"))
		if len(authHdr) <= 7 || !strings.EqualFold(authHdr[:7], "Bearer ") {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "missing runtime bearer token")
			return
		}
		rawToken := strings.TrimSpace(authHdr[7:])

		var (
			rc     appRuntimeContext
			hash   *string
			status string
		)
		err = h.pool.QueryRow(r.Context(), `
			SELECT a.id, a.slug, a.name, a.runtime_token_hash, a.status,
				w.id, w.slug, w.name
			FROM apps a
			JOIN workspaces w ON w.id = a.workspace_id
			WHERE a.id = $1
		`, appID).Scan(&rc.AppID, &rc.AppSlug, &rc.AppName, &hash, &status, &rc.WorkspaceID, &rc.WorkspaceSlug, &rc.WorkspaceName)
		if err != nil || status != "active" || hash == nil {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "app runtime unauthorized")
			return
		}
		incomingHash := crypto.HashToken(rawToken)
		if subtle.ConstantTimeCompare([]byte(incomingHash), []byte(*hash)) != 1 {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "invalid runtime token")
			return
		}

		r = r.WithContext(context.WithValue(r.Context(), ctxAppRuntimeKey, rc))
		next.ServeHTTP(w, r)
	})
}

func (h *RuntimeHandler) handleConfig(w http.ResponseWriter, r *http.Request) {
	rc := r.Context().Value(ctxAppRuntimeKey).(appRuntimeContext)

	// Return enabled capability slugs and active credit packages for this App.
	capRows, err := h.pool.Query(r.Context(), `
		SELECT c.kind, c.slug, c.name
		FROM capabilities c
		LEFT JOIN app_capability_bindings b ON b.capability_id = c.id AND b.app_id = $2
		WHERE c.workspace_id = $1 AND c.is_enabled = true AND COALESCE(b.is_allowed, true) = true
		ORDER BY c.kind, c.slug
	`, rc.WorkspaceID, rc.AppID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	defer capRows.Close()

	type capSummary struct {
		Kind string `json:"kind"`
		Slug string `json:"slug"`
		Name string `json:"name"`
	}
	caps := []capSummary{}
	for capRows.Next() {
		var c capSummary
		if err := capRows.Scan(&c.Kind, &c.Slug, &c.Name); err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		caps = append(caps, c)
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"app": map[string]any{
			"id":   rc.AppID,
			"slug": rc.AppSlug,
			"name": rc.AppName,
		},
		"workspace": map[string]any{
			"id":   rc.WorkspaceID,
			"slug": rc.WorkspaceSlug,
			"name": rc.WorkspaceName,
		},
		"capabilities": caps,
	})
}

func (h *RuntimeHandler) handleAuthRegister(w http.ResponseWriter, r *http.Request) {
	rc := r.Context().Value(ctxAppRuntimeKey).(appRuntimeContext)
	var body struct {
		Email       string `json:"email"`
		Password    string `json:"password"`
		DisplayName string `json:"display_name"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	p, token, err := h.authSvc.Register(r.Context(), rc.WorkspaceID, rc.AppID, body.Email, body.Password, body.DisplayName)
	if err != nil {
		if errors.Is(err, auth.ErrEmailExists) {
			httpx.WriteError(w, http.StatusConflict, "email_exists", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "register_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"user": p, "token": token})
}

func (h *RuntimeHandler) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	rc := r.Context().Value(ctxAppRuntimeKey).(appRuntimeContext)
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	p, token, err := h.authSvc.Login(r.Context(), rc.WorkspaceID, rc.AppID, body.Email, body.Password)
	if errors.Is(err, auth.ErrLoginLimited) {
		httpx.WriteError(w, http.StatusTooManyRequests, "login_limited", err.Error())
		return
	}
	if err != nil {
		httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"user": p, "token": token})
}

func (h *RuntimeHandler) handleCreditReserve(w http.ResponseWriter, r *http.Request) {
	rc := r.Context().Value(ctxAppRuntimeKey).(appRuntimeContext)
	var body struct {
		UserID         string `json:"user_id"`
		HoldType       string `json:"hold_type"`
		AmountNanoUSD  int64  `json:"amount_nano_usd"`
		IdempotencyKey string `json:"idempotency_key"`
		TTLSeconds     int    `json:"ttl_seconds"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	userID, err := uuid.Parse(body.UserID)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid user_id")
		return
	}
	holdType := billing.HoldType(body.HoldType)
	if holdType == "" {
		holdType = billing.HoldRequest
	}
	var ttl time.Duration
	if body.TTLSeconds > 0 {
		ttl = time.Duration(body.TTLSeconds) * time.Second
	}
	hold, err := h.ledger.Reserve(r.Context(), billing.ReserveInput{
		WorkspaceID:    rc.WorkspaceID,
		AppID:          rc.AppID,
		UserID:         userID,
		HoldType:       holdType,
		AmountNanoUSD:  body.AmountNanoUSD,
		IdempotencyKey: body.IdempotencyKey,
		TTL:            ttl,
	})
	if err != nil {
		if errors.Is(err, billing.ErrInsufficientBalance) {
			httpx.WriteError(w, http.StatusPaymentRequired, "insufficient_balance", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "reserve_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, hold)
}

func (h *RuntimeHandler) handleCreditSettle(w http.ResponseWriter, r *http.Request) {
	rc := r.Context().Value(ctxAppRuntimeKey).(appRuntimeContext)
	var body struct {
		HoldID         string `json:"hold_id"`
		ActualNanoUSD  int64  `json:"actual_nano_usd"`
		IdempotencyKey string `json:"idempotency_key"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	holdID, err := uuid.Parse(body.HoldID)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid hold_id")
		return
	}
	if !h.holdBelongsToApp(r.Context(), holdID, rc.WorkspaceID, rc.AppID) {
		httpx.WriteError(w, http.StatusNotFound, "not_found", "hold not found for app")
		return
	}
	hold, err := h.ledger.SettleHold(r.Context(), holdID, body.ActualNanoUSD, body.IdempotencyKey)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "settle_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, hold)
}

func (h *RuntimeHandler) handleCreditRelease(w http.ResponseWriter, r *http.Request) {
	rc := r.Context().Value(ctxAppRuntimeKey).(appRuntimeContext)
	var body struct {
		HoldID string `json:"hold_id"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	holdID, err := uuid.Parse(body.HoldID)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid hold_id")
		return
	}
	if !h.holdBelongsToApp(r.Context(), holdID, rc.WorkspaceID, rc.AppID) {
		httpx.WriteError(w, http.StatusNotFound, "not_found", "hold not found for app")
		return
	}
	hold, err := h.ledger.ReleaseHold(r.Context(), holdID)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "release_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, hold)
}

func (h *RuntimeHandler) holdBelongsToApp(ctx context.Context, holdID, wsID, appID uuid.UUID) bool {
	var ok bool
	_ = h.pool.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM wallet_holds WHERE id = $1 AND workspace_id = $2 AND app_id = $3)
	`, holdID, wsID, appID).Scan(&ok)
	return ok
}
