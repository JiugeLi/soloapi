package gateway

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JiugeLi/soloapi/internal/analytics"
	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/capability"
	"github.com/JiugeLi/soloapi/internal/gateway/protocol"
	"github.com/JiugeLi/soloapi/internal/httpx"
	"github.com/JiugeLi/soloapi/internal/redisx"
)

const (
	defaultModelReserveNanoUSD int64 = 1_000_000 // $0.001 initial pre-auth if unit_price_nano_usd is 0
	defaultCooldownDuration          = 30 * time.Second
	// taskActivityTTL is how far a sub-call pushes a task budget's expiry forward.
	// Task holds are reserved once for a whole multi-call run, so the budget must
	// follow observed activity instead of expiring while the run is still working.
	taskActivityTTL = 30 * time.Minute
)

var nonBillableMCPMethods = map[string]bool{
	"initialize":                true,
	"notifications/initialized": true,
	"ping":                      true,
	"tools/list":                true,
	"resources/list":            true,
	"prompts/list":              true,
}

// Handler serves the unified /v1/* AI capability gateway and task budget endpoints.
type Handler struct {
	pool                 *pgxpool.Pool
	store                *capability.Store
	ledger               *billing.Ledger
	logger               *analytics.Writer
	limiter              *RateLimiter
	metrics              *RouteMetricsTracker
	negCache             *ProtocolNegativeCache
	client               *http.Client
	signingSecret        []byte
	maxUploadBytes       int64
	modelRequestMaxBytes int64
}

// NewHandler constructs a Gateway Handler with pooled HTTP transport.
func NewHandler(pool *pgxpool.Pool, store *capability.Store, ledger *billing.Ledger, logger *analytics.Writer, signingSecret []byte) *Handler {
	transport := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:          512,
		MaxIdleConnsPerHost:   128,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
	}
	return &Handler{
		pool:                 pool,
		store:                store,
		ledger:               ledger,
		logger:               logger,
		limiter:              NewRateLimiter(),
		metrics:              NewRouteMetricsTracker(),
		negCache:             NewProtocolNegativeCache(),
		client:               &http.Client{Transport: transport},
		signingSecret:        signingSecret,
		modelRequestMaxBytes: 8 << 20,
	}
}

// SetModelRequestMaxBytes configures the JSON request limit before serving traffic.
func (h *Handler) SetModelRequestMaxBytes(limit int64) {
	if limit > 0 {
		h.modelRequestMaxBytes = limit
	}
}

// SetRedis enables shared atomic rate limiting using Redis with automatic local fallback.
func (h *Handler) SetRedis(rc *redisx.Client) {
	if h != nil && h.limiter != nil {
		h.limiter.SetRedis(rc)
	}
}

// RegisterRoutes mounts all /v1/* gateway endpoints and admin router simulator.
func (h *Handler) RegisterRoutes(r chi.Router, authSvc *auth.Service) {
	r.Group(func(ar chi.Router) {
		ar.Use(authSvc.RequireAuth)
		ar.Post("/api/v1/router/simulate", h.handleRouterSimulate(authSvc))
		ar.Get("/api/v1/router/metrics", h.handleRouterMetrics(authSvc))
	})

	r.Group(func(gr chi.Router) {
		gr.Use(authSvc.RequireAPIKey)

		gr.Get("/v1/models", h.handleListModels)
		gr.Post("/v1/chat/completions", h.handleChatCompletions)
		gr.Post("/v1/responses", h.handleOpenAIResponses)
		gr.Post("/v1/messages", h.handleAnthropicMessages)
		gr.Post("/v1/messages/count_tokens", h.handleCountTokens)

		gr.Post("/v1/images/generations", h.handleImageGenerations)
		gr.Post("/v1/images/edits", h.handleImageEdits)
		gr.Post("/v1/audio/speech", h.handleAudioSpeech)
		gr.Post("/v1/audio/transcriptions", h.handleAudioTranscriptions)

		gr.Post("/v1/videos", h.handleCreateVideo)
		gr.Get("/v1/videos", h.handleListVideos)
		gr.Get("/v1/videos/{videoId}", h.handleGetVideo)
		gr.Delete("/v1/videos/{videoId}", h.handleDeleteVideo)
		gr.Get("/v1/videos/{videoId}/content", h.handleGetVideoContent)

		gr.Post("/v1/tools/{slug}/invoke", h.handleInvokeKind("tool"))
		gr.Post("/v1/mcp/{slug}", h.handleInvokeKind("mcp"))
		gr.Post("/v1/agents/{slug}/invoke", h.handleInvokeKind("agent"))
		gr.Post("/v1/capabilities/{slug}/invoke", h.handleInvokeKind(""))

		gr.Post("/v1/tasks", h.handleCreateTask)
		gr.Post("/v1/tasks/{taskId}/complete", h.handleCompleteTask)
	})
}

func (h *Handler) handleRouterMetrics(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		wsID, err := auth.ResolveTargetWorkspace(r, p, r.URL.Query().Get("workspace_id"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		allowed, err := authSvc.CanAccessWorkspace(r.Context(), p, wsID, "providers:manage")
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if !allowed {
			httpx.WriteError(w, http.StatusForbidden, "forbidden", "missing required workspace permission: providers:manage")
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"metrics": h.metrics.Snapshot(),
		})
	}
}

func (h *Handler) handleRouterSimulate(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		var body struct {
			WorkspaceID string `json:"workspace_id"`
			AppID       string `json:"app_id"`
			Model       string `json:"model"`
			Messages    []any  `json:"messages"`
			HasTools    bool   `json:"has_tools"`
		}
		if err := httpx.DecodeJSON(w, r, &body); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		wsID, err := auth.ResolveTargetWorkspace(r, p, body.WorkspaceID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		allowed, err := authSvc.CanAccessWorkspace(r.Context(), p, wsID, "providers:manage")
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if !allowed {
			httpx.WriteError(w, http.StatusForbidden, "forbidden", "missing required workspace permission: providers:manage")
			return
		}
		appID := p.AppID
		if body.AppID != "" {
			parsed, err := uuid.Parse(body.AppID)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid app_id")
				return
			}
			appID = parsed
		} else if wsID != p.WorkspaceID {
			_ = h.pool.QueryRow(r.Context(), `SELECT id FROM apps WHERE workspace_id = $1 AND is_default = true`, wsID).Scan(&appID)
		}

		requested := strings.TrimSpace(body.Model)
		if requested == "" {
			requested = "solo-auto"
		}
		isAuto, profileSlug, valid := ParseSoloAutoModel(requested)
		if !isAuto || !valid {
			httpx.WriteError(w, http.StatusBadRequest, "invalid_routing_profile", "model must be solo-auto or solo-auto-<slug>")
			return
		}

		models, err := h.store.ListSoloAutoModels(r.Context(), wsID, appID)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		var profile *RoutingProfile
		if profileSlug != "" {
			wsSettings, _ := h.loadWorkspaceGatewaySettings(r.Context(), wsID)
			prof, ok := wsSettings.RoutingProfiles[profileSlug]
			if !ok {
				httpx.WriteError(w, http.StatusBadRequest, "invalid_routing_profile", "unknown routing profile: "+profileSlug)
				return
			}
			profile = &prof
		}

		decision, err := ResolveSoloAutoDecision(models, body.Messages, body.HasTools, profileSlug, profile)
		if err != nil {
			if errors.Is(err, ErrInvalidRoutingProfile) {
				httpx.WriteError(w, http.StatusBadRequest, "invalid_routing_profile", err.Error())
				return
			}
			httpx.WriteJSON(w, http.StatusOK, map[string]any{
				"tier":                    0,
				"reason":                  err.Error(),
				"selected_model":          nil,
				"available_tiered_models": models,
			})
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"base_tier":               decision.BaseTier,
			"tier":                    decision.Tier,
			"escalated":               decision.Escalated,
			"stuck_loop":              decision.StuckLoop,
			"profile":                 decision.Profile,
			"reason":                  decision.Reason,
			"selected_model":          decision.Model,
			"available_tiered_models": models,
		})
	}
}

func (h *Handler) handleListModels(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	models, err := h.store.ListSoloAutoModels(r.Context(), p.WorkspaceID, p.AppID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}

	type modelCard struct {
		ID            string `json:"id"`
		Object        string `json:"object"`
		OwnedBy       string `json:"owned_by"`
		Tier          *int   `json:"solo_auto_tier,omitempty"`
		SoloAutoTiers []int  `json:"solo_auto_tiers,omitempty"`
	}

	data := make([]modelCard, 0, len(models)+1)
	hasTiered := false
	for _, m := range models {
		if !p.AllowsModel(m.Slug) {
			continue
		}
		if len(m.SoloAutoTiers) > 0 || m.SoloAutoTier != nil {
			hasTiered = true
		}
		data = append(data, modelCard{
			ID:            m.Slug,
			Object:        "model",
			OwnedBy:       "soloapi",
			Tier:          m.SoloAutoTier,
			SoloAutoTiers: m.SoloAutoTiers,
		})
	}
	if hasTiered && (len(p.AllowedModels) == 0 || p.AllowsModel("solo-auto") || len(data) > 0) {
		data = append([]modelCard{{
			ID:      "solo-auto",
			Object:  "model",
			OwnedBy: "soloapi",
		}}, data...)
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   data,
	})
}

func checkAPIKeyModelScope(w http.ResponseWriter, p auth.Principal, slug string, isAnthropic bool) bool {
	if p.AllowsModel(slug) {
		return true
	}
	msg := fmt.Sprintf("api key is not permitted to access model %q", slug)
	if isAnthropic {
		writeAnthropicError(w, http.StatusForbidden, "permission_error", msg)
	} else {
		httpx.WriteError(w, http.StatusForbidden, "model_not_allowed", msg)
	}
	return false
}

func (h *Handler) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	payload, requestedModel, ok := h.readModelJSONPayload(w, r, p)
	if !ok {
		return
	}

	resolvedSlug := requestedModel
	var autoReason, strategyOverride string
	if isAuto, profileSlug, valid := ParseSoloAutoModel(requestedModel); isAuto {
		if !valid {
			httpx.WriteError(w, http.StatusBadRequest, "invalid_routing_profile", "invalid solo-auto routing profile")
			return
		}
		msgs, _ := payload["messages"].([]any)
		tools, _ := payload["tools"].([]any)
		var resolved bool
		resolvedSlug, autoReason, strategyOverride, resolved = h.resolveSoloAutoProfile(w, r.Context(), p, msgs, len(tools) > 0, profileSlug, false)
		if !resolved {
			return
		}
	} else if !checkAPIKeyModelScope(w, p, requestedModel, false) {
		return
	}

	isStream, _ := payload["stream"].(bool)
	h.dispatchModel(w, r, p, "model", resolvedSlug, payload, isStream, protocol.ProtocolOpenAIChat, autoReason, strategyOverride)
}

func (h *Handler) handleOpenAIResponses(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	payload, requestedModel, ok := h.readModelJSONPayload(w, r, p)
	if !ok {
		return
	}

	resolvedSlug := requestedModel
	var autoReason, strategyOverride string
	if isAuto, profileSlug, valid := ParseSoloAutoModel(requestedModel); isAuto {
		if !valid {
			httpx.WriteError(w, http.StatusBadRequest, "invalid_routing_profile", "invalid solo-auto routing profile")
			return
		}
		var msgs []any
		switch inp := payload["input"].(type) {
		case string:
			msgs = []any{map[string]any{"role": "user", "content": inp}}
		case []any:
			msgs = inp
		}
		tools, _ := payload["tools"].([]any)
		var resolved bool
		resolvedSlug, autoReason, strategyOverride, resolved = h.resolveSoloAutoProfile(w, r.Context(), p, msgs, len(tools) > 0, profileSlug, false)
		if !resolved {
			return
		}
	} else if !checkAPIKeyModelScope(w, p, requestedModel, false) {
		return
	}

	isStream, _ := payload["stream"].(bool)
	h.dispatchModel(w, r, p, "model", resolvedSlug, payload, isStream, protocol.ProtocolOpenAIResponses, autoReason, strategyOverride)
}

func (h *Handler) handleAnthropicMessages(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	payload, requestedModel, ok := h.readModelJSONPayload(w, r, p)
	if !ok {
		return
	}

	resolvedSlug := requestedModel
	var autoReason, strategyOverride string
	if isAuto, profileSlug, valid := ParseSoloAutoModel(requestedModel); isAuto {
		if !valid {
			writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "invalid solo-auto routing profile")
			return
		}
		msgs, _ := payload["messages"].([]any)
		tools, _ := payload["tools"].([]any)
		var resolved bool
		resolvedSlug, autoReason, strategyOverride, resolved = h.resolveSoloAutoProfile(w, r.Context(), p, msgs, len(tools) > 0, profileSlug, true)
		if !resolved {
			return
		}
	} else if !checkAPIKeyModelScope(w, p, requestedModel, true) {
		return
	}

	isStream, _ := payload["stream"].(bool)
	h.dispatchModel(w, r, p, "model", resolvedSlug, payload, isStream, protocol.ProtocolAnthropicMessages, autoReason, strategyOverride)
}

func (h *Handler) readModelJSONPayload(w http.ResponseWriter, r *http.Request, p auth.Principal) (map[string]any, string, bool) {
	reqID := requestIDFromRequest(r)
	w.Header().Set("X-Request-Id", reqID)
	rawBody, ok := h.readBoundedRequestBody(w, r, h.effectiveModelRequestMaxBytes())
	if !ok {
		return nil, "", false
	}
	var payload map[string]any
	if err := json.Unmarshal(rawBody, &payload); err != nil || payload == nil {
		slog.Warn("gateway invalid JSON body",
			"request_id", reqID,
			"path", r.URL.Path,
			"content_encoding", r.Header.Get("Content-Encoding"),
			"content_type", r.Header.Get("Content-Type"),
			"content_length", r.ContentLength,
			"body_bytes", len(rawBody),
			"error", err,
		)
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return nil, "", false
	}
	requestedModel, _ := payload["model"].(string)
	trimmed := strings.TrimSpace(requestedModel)
	if trimmed == "" || strings.EqualFold(trimmed, "default") {
		if wsSettings, err := h.loadWorkspaceGatewaySettings(r.Context(), p.WorkspaceID); err == nil {
			if dm := strings.TrimSpace(wsSettings.DefaultModel); dm != "" {
				trimmed = dm
				payload["model"] = dm
			}
		}
	}
	if trimmed == "" || strings.EqualFold(trimmed, "default") {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "model is required")
		return nil, "", false
	}
	return payload, trimmed, true
}

func (h *Handler) resolveSoloAutoProfile(w http.ResponseWriter, ctx context.Context, p auth.Principal, msgs []any, hasTools bool, profileSlug string, anthropicErr bool) (slug, reason, strategyOverride string, ok bool) {
	models, err := h.store.ListSoloAutoModels(ctx, p.WorkspaceID, p.AppID)
	if err != nil {
		if anthropicErr {
			writeAnthropicError(w, http.StatusInternalServerError, "api_error", err.Error())
		} else {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		}
		return "", "", "", false
	}
	autoName := "solo-auto"
	if profileSlug != "" {
		autoName = "solo-auto-" + profileSlug
	}
	if len(p.AllowedModels) > 0 && !p.AllowsModel(autoName) && !p.AllowsModel("solo-auto") {
		filtered := make([]capability.Capability, 0, len(models))
		for _, m := range models {
			if p.AllowsModel(m.Slug) {
				filtered = append(filtered, m)
			}
		}
		if len(models) > 0 && len(filtered) == 0 {
			checkAPIKeyModelScope(w, p, autoName, anthropicErr)
			return "", "", "", false
		}
		models = filtered
	}
	var profile *RoutingProfile
	if profileSlug != "" {
		wsSettings, _ := h.loadWorkspaceGatewaySettings(ctx, p.WorkspaceID)
		prof, exists := wsSettings.RoutingProfiles[profileSlug]
		if !exists {
			if anthropicErr {
				writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "unknown solo-auto routing profile: "+profileSlug)
			} else {
				httpx.WriteError(w, http.StatusBadRequest, "invalid_routing_profile", "unknown solo-auto routing profile: "+profileSlug)
			}
			return "", "", "", false
		}
		profile = &prof
		strategyOverride = prof.StrategyOverride
	}
	decision, err := ResolveSoloAutoDecision(models, msgs, hasTools, profileSlug, profile)
	if err != nil {
		if errors.Is(err, ErrInvalidRoutingProfile) {
			if anthropicErr {
				writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
			} else {
				httpx.WriteError(w, http.StatusBadRequest, "invalid_routing_profile", err.Error())
			}
		} else {
			if anthropicErr {
				writeAnthropicError(w, http.StatusServiceUnavailable, "overloaded_error", err.Error())
			} else {
				httpx.WriteError(w, http.StatusServiceUnavailable, "no_models", err.Error())
			}
		}
		return "", "", "", false
	}
	return decision.Model.Slug, decision.Reason, strategyOverride, true
}

func (h *Handler) handleInvokeKind(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		reqID := requestIDFromRequest(r)
		w.Header().Set("X-Request-Id", reqID)
		slug := chi.URLParam(r, "slug")
		if !checkAPIKeyModelScope(w, p, slug, false) {
			return
		}
		rawBody, ok := h.readBoundedRequestBody(w, r, h.effectiveModelRequestMaxBytes())
		if !ok {
			return
		}

		// If unified /v1/capabilities/{slug}/invoke receives a model request, route via model dispatcher when JSON has messages.
		target, err := h.store.ResolveRoutes(r.Context(), p.WorkspaceID, p.AppID, kind, slug)
		if err != nil {
			h.writeCapabilityError(w, err)
			return
		}

		if target.Capability.Kind == "model" {
			var payload map[string]any
			if err := json.Unmarshal(rawBody, &payload); err != nil || payload == nil {
				slog.Warn("gateway invalid JSON body",
					"request_id", reqID,
					"path", r.URL.Path,
					"content_encoding", r.Header.Get("Content-Encoding"),
					"content_type", r.Header.Get("Content-Type"),
					"content_length", r.ContentLength,
					"body_bytes", len(rawBody),
					"error", err,
				)
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
				return
			}
			isStream, _ := payload["stream"].(bool)
			h.dispatchModel(w, r, p, "model", slug, payload, isStream, protocol.ProtocolOpenAIChat, "", "")
			return
		}

		h.dispatchNonModel(w, r, p, target, rawBody)
	}
}

func (h *Handler) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var body struct {
		BudgetNanoUSD  int64  `json:"budget_nano_usd"`
		IdempotencyKey string `json:"idempotency_key"`
		TTLSeconds     int    `json:"ttl_seconds"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	rawKey := strings.TrimSpace(body.IdempotencyKey)
	taskKey := "task:" + uuid.NewString()
	if rawKey != "" {
		// Task keys are scoped to the calling Workspace, App and user so another
		// caller reusing the same key gets its own task. Rows created before this
		// scoping stored the raw key; honour one only for the same caller.
		legacy, err := h.findLegacyTaskHold(r.Context(), p, rawKey)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "task_reserve_failed", err.Error())
			return
		}
		if legacy != nil {
			if legacy.ReservedNanoUSD != body.BudgetNanoUSD {
				httpx.WriteError(w, http.StatusConflict, "idempotency_key_conflict", billing.ErrHoldKeyConflict.Error())
				return
			}
			writeCreatedTask(w, *legacy)
			return
		}
		taskKey = fmt.Sprintf("task:%s:%s:%s:%s", p.WorkspaceID, p.AppID, p.UserID, rawKey)
	}
	ttl := 30 * time.Minute
	if body.TTLSeconds > 0 {
		ttl = time.Duration(body.TTLSeconds) * time.Second
	}

	hold, err := h.ledger.Reserve(r.Context(), billing.ReserveInput{
		APIKeyID:       p.APIKeyID,
		WorkspaceID:    p.WorkspaceID,
		AppID:          p.AppID,
		UserID:         p.UserID,
		HoldType:       billing.HoldTask,
		AmountNanoUSD:  body.BudgetNanoUSD,
		IdempotencyKey: taskKey,
		TTL:            ttl,
	})
	if err != nil {
		if !writeReserveBudgetError(w, err) {
			httpx.WriteError(w, http.StatusBadRequest, "task_reserve_failed", err.Error())
		}
		return
	}
	writeCreatedTask(w, hold)
}

func writeCreatedTask(w http.ResponseWriter, hold billing.WalletHold) {
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"task_id":           hold.ID,
		"budget_nano_usd":   hold.ReservedNanoUSD,
		"consumed_nano_usd": hold.ConsumedNanoUSD,
		"expires_at":        hold.ExpiresAt,
	})
}

// findLegacyTaskHold returns a task hold stored under the raw caller key before
// task idempotency keys were scoped to the calling Workspace, App and user.
func (h *Handler) findLegacyTaskHold(ctx context.Context, p auth.Principal, rawKey string) (*billing.WalletHold, error) {
	var hold billing.WalletHold
	err := h.pool.QueryRow(ctx, `
		SELECT id, reserved_nano_usd, consumed_nano_usd, expires_at
		FROM wallet_holds
		WHERE idempotency_key = $1 AND workspace_id = $2 AND app_id = $3 AND user_id = $4
		  AND hold_type = 'task'
	`, rawKey, p.WorkspaceID, p.AppID, p.UserID).Scan(
		&hold.ID, &hold.ReservedNanoUSD, &hold.ConsumedNanoUSD, &hold.ExpiresAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &hold, nil
}

func (h *Handler) handleCompleteTask(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	taskID, err := uuid.Parse(chi.URLParam(r, "taskId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid taskId")
		return
	}
	var owned bool
	if err := h.pool.QueryRow(r.Context(), `
		SELECT EXISTS(SELECT 1 FROM wallet_holds WHERE id = $1 AND workspace_id = $2 AND app_id = $3 AND user_id = $4 AND hold_type = 'task')
	`, taskID, p.WorkspaceID, p.AppID, p.UserID).Scan(&owned); err != nil || !owned {
		httpx.WriteError(w, http.StatusNotFound, "not_found", "task not found")
		return
	}

	hold, err := h.ledger.SettleHold(r.Context(), taskID, -1, "settle-task:"+taskID.String())
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "settle_task_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, hold)
}

func compactionShapeForProtocol(proto protocol.Protocol) CompactionShape {
	switch proto {
	case protocol.ProtocolAnthropicMessages:
		return ShapeAnthropic
	case protocol.ProtocolOpenAIResponses:
		return ShapeResponses
	default:
		return ShapeChat
	}
}

func (h *Handler) dispatchModel(
	w http.ResponseWriter,
	r *http.Request,
	p auth.Principal,
	kind, slug string,
	payload map[string]any,
	isStream bool,
	clientProto protocol.Protocol,
	autoReason string,
	strategyOverride string,
) {
	start := time.Now()
	reqID := requestIDFromRequest(r)

	wsSettings, _ := h.loadWorkspaceGatewaySettings(r.Context(), p.WorkspaceID)
	tokenLimit := EffectiveInputTokenLimit(wsSettings.MaxInputTokens)
	estTokens, usageBound := EstimateInputTokens(payload, tokenLimit)
	if wsSettings.ContextCompaction.Enabled {
		shape := compactionShapeForProtocol(clientProto)
		compacted, changed := h.maybeCompactPayload(r.Context(), p, payload, shape, wsSettings.ContextCompaction, estTokens)
		if changed {
			payload = compacted
			estTokens, usageBound = EstimateInputTokens(payload, tokenLimit)
		}
	}
	if estTokens > tokenLimit {
		msg := fmt.Sprintf("estimated input tokens (%d) exceed configured limit (%d)", estTokens, tokenLimit)
		if clientProto == protocol.ProtocolAnthropicMessages {
			writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", msg)
		} else {
			httpx.WriteError(w, http.StatusBadRequest, "input_token_limit_exceeded", msg)
		}
		return
	}
	coversInput := BodyCoversInput(payload)
	principalID := p.UserID.String()
	if p.APIKeyID != uuid.Nil {
		principalID = p.APIKeyID.String()
	}
	affinityID := SessionAffinityID(p.WorkspaceID, p.AppID, principalID, r.Header, payload)

	target, err := h.store.ResolveRoutes(r.Context(), p.WorkspaceID, p.AppID, kind, slug)
	if err != nil {
		h.writeCapabilityError(w, err)
		return
	}
	if strategyOverride != "" {
		target.Capability.RoutingStrategy = strategyOverride
	}

	if !h.checkRateLimits(w, p, target) {
		return
	}

	ordered := OrderCandidatesWithAffinity(target.Candidates, target.Capability.RoutingStrategy, clientProto, h.metrics, h.negCache, affinityID)
	compatible := ordered[:0]
	checks := make(map[protocol.Protocol]error)
	var incompatible error
	for _, candidate := range ordered {
		proto := candidate.EffectiveProtocol
		err, checked := checks[proto]
		if !checked {
			err = protocol.ValidateRequestTranslation(clientProto, proto, payload)
			checks[proto] = err
		}
		if err != nil {
			if proto == protocol.ProtocolOpenAIResponses && clientProto == protocol.ProtocolOpenAIChat && (candidate.UpstreamProtocol == "" || candidate.UpstreamProtocol == "auto") {
				candidate.EffectiveProtocol = clientProto
			} else {
				incompatible = err
				continue
			}
		}
		compatible = append(compatible, candidate)
	}
	if len(compatible) == 0 && incompatible != nil {
		h.enqueueLog(p, reqID, uuid.Nil, target.Capability, "", http.StatusUnprocessableEntity, start, 0, 0, 0, 0, 0, 0, true, incompatible.Error())
		httpx.WriteError(w, http.StatusUnprocessableEntity, "unsupported_input", incompatible.Error())
		return
	}

	minimumCharge := target.Capability.UnitPriceNanoUSD
	if hasTokenPricing(target.Capability) {
		minimumCharge = 1
	}
	taskID, err := h.validateTaskHeader(r.Context(), p, r.Header.Get("X-SoloAPI-Task-Id"), minimumCharge)
	if err != nil {
		writeTaskError(w, err)
		return
	}
	hasTask := taskID != uuid.Nil

	var hold billing.WalletHold
	var quotaHold *billing.QuotaHold
	effCap := target.Capability
	if !hasTask {
		qHold, qErr := h.ledger.ReserveQuota(r.Context(), p.WorkspaceID, p.AppID, p.UserID, slug, "quota:"+requestReserveIdempotencyKey(r, p))
		if qErr != nil {
			if !writeReserveBudgetError(w, qErr) {
				httpx.WriteError(w, http.StatusInternalServerError, "reserve_failed", qErr.Error())
			}
			return
		}
		if qHold != nil {
			quotaHold = qHold
		} else {
			reserveAmt := target.Capability.UnitPriceNanoUSD
			if reserveAmt <= 0 {
				reserveAmt = defaultModelReserveNanoUSD
			}
			pinned := snapshotForCapability(target.Capability)
			hold, err = h.ledger.Reserve(r.Context(), billing.ReserveInput{
				APIKeyID:       p.APIKeyID,
				WorkspaceID:    p.WorkspaceID,
				AppID:          p.AppID,
				UserID:         p.UserID,
				HoldType:       billing.HoldRequest,
				AmountNanoUSD:  reserveAmt,
				IdempotencyKey: requestReserveIdempotencyKey(r, p),
				PinnedPricing:  &pinned,
				RejectExisting: true,
			})
			if err != nil {
				if !writeReserveBudgetError(w, err) {
					httpx.WriteError(w, http.StatusInternalServerError, "reserve_failed", err.Error())
				}
				return
			}
			effCap = applyPinnedPricing(effCap, hold.PinnedPricing)
			stopLease := h.ledger.KeepRequestHoldAlive(r.Context(), hold.ID)
			defer stopLease()
		}
	}

	var (
		resp         *http.Response
		usedCand     capability.RouteCandidate
		usedProto    protocol.Protocol
		attemptStart time.Time
		lastErr      error
	)

	doAttempt := func(cand capability.RouteCandidate, upProto protocol.Protocol, upModel string) (*http.Response, error) {
		bodyBytes, err := protocol.TranslateRequest(clientProto, upProto, payload, upModel)
		if err != nil {
			return nil, err
		}
		targetURL := protocol.ResolveEndpointURL(cand.BaseURL, cand.UpstreamPath, upProto)
		return h.store.WithModelCredentials(r.Context(), cand, func(apiKey string) (*http.Response, error) {
			req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, targetURL, bytes.NewReader(bodyBytes))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Request-Id", reqID)
			ApplySessionAffinityHeaders(req.Header, affinityID)
			if upProto == protocol.ProtocolAnthropicMessages {
				req.Header.Set("anthropic-version", "2023-06-01")
				if clientProto == upProto {
					for _, value := range r.Header.Values("Anthropic-Beta") {
						req.Header.Add("Anthropic-Beta", value)
					}
				}
				if apiKey != "" {
					req.Header.Set("x-api-key", apiKey)
				}
			} else if apiKey != "" {
				req.Header.Set("Authorization", "Bearer "+apiKey)
			}
			resp, err := h.client.Do(req)
			if err == nil && isUnavailableUpstreamModel(resp) {
				_ = resp.Body.Close()
				return nil, capability.ErrUpstreamModelUnavailable
			}
			return resp, err
		})
	}

	for _, cand := range compatible {
		upModel := cand.UpstreamModel
		if upModel == "" {
			upModel = slug
		}
		upProto := cand.EffectiveProtocol
		attemptStart = time.Now()
		upResp, doErr := doAttempt(cand.RouteCandidate, upProto, upModel)

		// Runtime adaptive protocol fallback: if auto-selected /v1/responses returns 404/405/501
		// (or an unsupported-endpoint 400), cache negative entry and retry this candidate via /v1/chat/completions.
		if doErr == nil && upProto == protocol.ProtocolOpenAIResponses && (cand.UpstreamProtocol == "" || cand.UpstreamProtocol == "auto") && isUnsupportedResponsesEndpoint(upResp) {
			_ = upResp.Body.Close()
			h.negCache.MarkUnsupported(cand.ProviderID, cand.UpstreamModel, protocol.ProtocolOpenAIResponses)
			upProto = protocol.ProtocolOpenAIChat
			attemptStart = time.Now()
			upResp, doErr = doAttempt(cand.RouteCandidate, upProto, upModel)
		}
		if errors.Is(doErr, protocol.ErrUnsupportedInput) {
			incompatible = doErr
			continue
		}
		if doErr != nil {
			lastErr = doErr
			h.metrics.Record(cand.RouteID, int(time.Since(attemptStart).Milliseconds()), true)
			if !errors.Is(doErr, capability.ErrProviderCredentialsUnavailable) && r.Context().Err() == nil {
				h.store.MarkProviderCooldown(context.Background(), cand.ProviderID, defaultCooldownDuration)
			}
			continue
		}

		if upResp.StatusCode >= 500 || upResp.StatusCode == http.StatusTooManyRequests {
			_, _ = io.Copy(io.Discard, io.LimitReader(upResp.Body, 4096))
			_ = upResp.Body.Close()
			lastErr = fmt.Errorf("upstream %s returned HTTP %d", cand.ProviderSlug, upResp.StatusCode)
			h.metrics.Record(cand.RouteID, int(time.Since(attemptStart).Milliseconds()), true)
			h.store.MarkProviderCooldown(context.Background(), cand.ProviderID, defaultCooldownDuration)
			continue
		}
		resp = upResp
		usedCand = cand.RouteCandidate
		usedProto = upProto
		break
	}

	if resp == nil {
		if quotaHold != nil {
			_ = h.ledger.ReleaseQuota(context.Background(), quotaHold.ID)
		} else if !hasTask {
			h.releaseRequestHold(reqID, hold.ID)
		}
		if lastErr == nil && incompatible != nil {
			h.enqueueLog(p, reqID, taskID, effCap, "", http.StatusUnprocessableEntity, start, 0, 0, 0, 0, 0, 0, true, incompatible.Error())
			httpx.WriteError(w, http.StatusUnprocessableEntity, "unsupported_input", incompatible.Error())
			return
		}
		msg := "all upstream providers failed"
		if lastErr != nil {
			msg = lastErr.Error()
		}
		h.enqueueLog(p, reqID, taskID, effCap, usedCand.ProviderSlug, http.StatusBadGateway, start, 0, 0, 0, 0, 0, 0, true, msg)
		httpx.WriteError(w, http.StatusBadGateway, "upstream_error", msg)
		return
	}
	defer resp.Body.Close()

	ttfbMS := int(time.Since(attemptStart).Milliseconds())
	h.metrics.Record(usedCand.RouteID, ttfbMS, resp.StatusCode >= 400)

	w.Header().Set("X-Request-Id", reqID)
	w.Header().Set("X-SoloAPI-Provider", usedCand.ProviderSlug)
	w.Header().Set("X-SoloAPI-Resolved-Model", slug)
	w.Header().Set("X-SoloAPI-Upstream-Protocol", string(usedProto))
	w.Header().Set("X-SoloAPI-Routing-Strategy", target.Capability.RoutingStrategy)
	if quotaHold != nil {
		w.Header().Set("X-SoloAPI-Billing-Source", "quota")
	}
	if autoReason != "" {
		w.Header().Set("X-SoloAPI-Route-Model", slug)
		w.Header().Set("X-SoloAPI-Auto-Reason", autoReason)
	}

	if isStream && resp.StatusCode < 400 && strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		w.Header().Add("Trailer", "X-SoloAPI-Stream-Error")
		usage, streamErr := protocol.BridgeSSE(w, resp.StatusCode, resp.Body, usedProto, clientProto, slug)
		var anomalyRaw []byte
		if coversInput && usage.Reported && usageBound > 0 {
			capped, anomaly := CapAnomalousUsage(usage, usageBound)
			if anomaly != nil {
				usage = capped
				anomalyRaw, _ = json.Marshal(anomaly)
			}
		}
		var billingErr error
		if quotaHold != nil {
			billingErr = h.finalizeQuotaBillingAndLog(p, reqID, taskID, quotaHold.ID, effCap, usedCand, clientProto, resp.StatusCode, start, ttfbMS, usage, streamErr, anomalyRaw)
		} else {
			_, _, billingErr = h.finalizeBillingAndLog(p, reqID, taskID, hold.ID, effCap, usedCand, clientProto, resp.StatusCode, start, ttfbMS, usage, true, streamErr, anomalyRaw)
		}
		h.maybeCaptureSession(wsSettings, r, p, reqID, clientProto, payload, resp.Header, []byte("[SSE stream]"))
		switch {
		case billingErr != nil:
			_, code := gatewayResultError(billingErr)
			w.Header().Set("X-SoloAPI-Stream-Error", code)
		case streamErr != nil:
			w.Header().Set("X-SoloAPI-Stream-Error", "upstream_stream_incomplete")
		}
		return
	}

	respBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if readErr != nil {
		if quotaHold != nil {
			_ = h.ledger.ReleaseQuota(context.Background(), quotaHold.ID)
		} else if !hasTask {
			h.releaseRequestHold(reqID, hold.ID)
		}
		h.enqueueLog(p, reqID, taskID, effCap, usedCand.ProviderSlug, http.StatusBadGateway, start, ttfbMS, 0, 0, 0, 0, 0, true, readErr.Error())
		httpx.WriteError(w, http.StatusBadGateway, "upstream_read_error", readErr.Error())
		return
	}

	var usage protocol.Usage
	outBytes := respBytes
	if resp.StatusCode < 400 {
		translated, u, err := protocol.TranslateResponse(usedProto, clientProto, respBytes, slug)
		if err == nil {
			outBytes = translated
			usage = u
		} else {
			usage = protocol.ExtractUsageOnly(respBytes, usedProto)
		}
	}

	var anomalyRaw []byte
	if coversInput && usage.Reported && usageBound > 0 && resp.StatusCode < 400 {
		capped, anomaly := CapAnomalousUsage(usage, usageBound)
		if anomaly != nil {
			usage = capped
			anomalyRaw, _ = json.Marshal(anomaly)
		}
	}
	if quotaHold != nil {
		if err := h.finalizeQuotaBillingAndLog(p, reqID, taskID, quotaHold.ID, effCap, usedCand, clientProto, resp.StatusCode, start, ttfbMS, usage, nil, anomalyRaw); err != nil {
			writeGatewayResultError(w, err)
			return
		}
	} else {
		charge, undercollected, err := h.finalizeBillingAndLog(p, reqID, taskID, hold.ID, effCap, usedCand, clientProto, resp.StatusCode, start, ttfbMS, usage, true, nil, anomalyRaw)
		if err != nil {
			writeGatewayResultError(w, err)
			return
		}
		setChargeHeaders(w, charge, undercollected)
	}
	h.maybeCaptureSession(wsSettings, r, p, reqID, clientProto, payload, resp.Header, outBytes)

	if usedProto != clientProto && resp.StatusCode < 400 {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	} else if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	} else {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(outBytes)

}

func peekUpstreamError(resp *http.Response) []byte {
	prefix, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(prefix), resp.Body), resp.Body}
	return prefix
}

func isUnavailableUpstreamModel(resp *http.Response) bool {
	switch resp.StatusCode {
	case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusUnprocessableEntity:
	default:
		return false
	}

	var body struct {
		Error struct {
			Code    string `json:"code"`
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(peekUpstreamError(resp), &body); err != nil {
		return false
	}
	for _, reason := range []string{body.Error.Code, body.Error.Type} {
		switch strings.ToLower(reason) {
		case "model_not_found", "model_not_available", "model_not_supported", "unsupported_model", "model_access_denied":
			return true
		case "not_found_error":
			return strings.HasPrefix(strings.ToLower(strings.TrimSpace(body.Error.Message)), "model:")
		}
	}
	return false
}

func isUnsupportedResponsesEndpoint(resp *http.Response) bool {
	switch resp.StatusCode {
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return true
	case http.StatusBadRequest:
		message := strings.ToLower(string(peekUpstreamError(resp)))
		return strings.Contains(message, "unknown path") ||
			strings.Contains(message, "unrecognized request url") ||
			strings.Contains(message, "unsupported endpoint")
	default:
		return false
	}
}

func (h *Handler) dispatchNonModel(w http.ResponseWriter, r *http.Request, p auth.Principal, target capability.ResolvedTarget, rawBody []byte) {
	start := time.Now()
	reqID := requestIDFromRequest(r)

	if !h.checkRateLimits(w, p, target) {
		return
	}

	isBillable := true
	if target.Capability.Kind == "mcp" {
		var rpc struct {
			Method string `json:"method"`
		}
		if json.Unmarshal(rawBody, &rpc) == nil && nonBillableMCPMethods[rpc.Method] {
			isBillable = false
		}
	}

	var minimumCharge int64
	if isBillable {
		minimumCharge = target.Capability.UnitPriceNanoUSD
	}
	taskID, err := h.validateTaskHeader(r.Context(), p, r.Header.Get("X-SoloAPI-Task-Id"), minimumCharge)
	if err != nil {
		writeTaskError(w, err)
		return
	}
	hasTask := taskID != uuid.Nil

	var hold billing.WalletHold
	effCap := target.Capability
	if isBillable && !hasTask && target.Capability.UnitPriceNanoUSD > 0 {
		pinned := snapshotForCapability(target.Capability)
		hold, err = h.ledger.Reserve(r.Context(), billing.ReserveInput{
			APIKeyID:       p.APIKeyID,
			WorkspaceID:    p.WorkspaceID,
			AppID:          p.AppID,
			UserID:         p.UserID,
			HoldType:       billing.HoldRequest,
			AmountNanoUSD:  target.Capability.UnitPriceNanoUSD,
			IdempotencyKey: requestReserveIdempotencyKey(r, p),
			PinnedPricing:  &pinned,
			RejectExisting: true,
		})
		if err != nil {
			if !writeReserveBudgetError(w, err) {
				httpx.WriteError(w, http.StatusInternalServerError, "reserve_failed", err.Error())
			}
			return
		}
		effCap = applyPinnedPricing(effCap, hold.PinnedPricing)
		stopLease := h.ledger.KeepRequestHoldAlive(r.Context(), hold.ID)
		defer stopLease()
	}

	var (
		resp     *http.Response
		usedCand capability.RouteCandidate
		lastErr  error
	)
	for _, cand := range target.Candidates {
		targetURL := cand.BaseURL + ensureLeadingSlash(cand.UpstreamPath)
		req, reqErr := http.NewRequestWithContext(r.Context(), http.MethodPost, targetURL, bytes.NewReader(rawBody))
		if reqErr != nil {
			lastErr = reqErr
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-SoloAPI-Request-Id", reqID)
		if key := cand.PrimaryAPIKey(); key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		if target.Capability.Kind == "tool" || target.Capability.Kind == "agent" {
			ts := strconv.FormatInt(time.Now().Unix(), 10)
			req.Header.Set("X-SoloAPI-Timestamp", ts)
			req.Header.Set("X-SoloAPI-Signature", signPayload(h.signingSecret, ts, rawBody))
		}
		if sid := r.Header.Get("Mcp-Session-Id"); sid != "" {
			req.Header.Set("Mcp-Session-Id", sid)
		}

		upResp, doErr := h.client.Do(req)
		if doErr != nil {
			lastErr = doErr
			h.store.MarkProviderCooldown(context.Background(), cand.ProviderID, defaultCooldownDuration)
			continue
		}
		if upResp.StatusCode >= 500 {
			_, _ = io.Copy(io.Discard, io.LimitReader(upResp.Body, 4096))
			_ = upResp.Body.Close()
			lastErr = fmt.Errorf("upstream %s returned HTTP %d", cand.ProviderSlug, upResp.StatusCode)
			h.store.MarkProviderCooldown(context.Background(), cand.ProviderID, defaultCooldownDuration)
			continue
		}
		resp = upResp
		usedCand = cand
		break
	}

	if resp == nil {
		if hold.ID != uuid.Nil {
			h.releaseRequestHold(reqID, hold.ID)
		}
		msg := "all upstream providers failed"
		if lastErr != nil {
			msg = lastErr.Error()
		}
		h.enqueueLog(p, reqID, taskID, effCap, usedCand.ProviderSlug, http.StatusBadGateway, start, 0, 0, 0, 0, 0, 0, true, msg)
		httpx.WriteError(w, http.StatusBadGateway, "upstream_error", msg)
		return
	}
	defer resp.Body.Close()

	ttfbMS := int(time.Since(start).Milliseconds())
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		if hold.ID != uuid.Nil {
			h.releaseRequestHold(reqID, hold.ID)
		}
		httpx.WriteError(w, http.StatusBadGateway, "upstream_read_error", err.Error())
		return
	}

	w.Header().Set("X-Request-Id", reqID)
	charge, undercollected, err := h.finalizeBillingAndLog(p, reqID, taskID, hold.ID, effCap, usedCand, protocol.Protocol(effCap.Kind), resp.StatusCode, start, ttfbMS, protocol.Usage{}, isBillable, nil, nil)
	if err != nil {
		writeGatewayResultError(w, err)
		return
	}
	setChargeHeaders(w, charge, undercollected)

	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		w.Header().Set("Mcp-Session-Id", sid)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBytes)

}

// CalcTokenAmountNanoUSD computes total token charge/cost using cache-read/cache-write
// subset subtraction and truncating integer nano-USD arithmetic (per 1M tokens).
func CalcTokenAmountNanoUSD(u protocol.Usage, inPrice, outPrice, cacheReadPrice, cacheWritePrice int64) int64 {
	var cacheReadTok, cacheWriteTok int
	if cacheReadPrice > 0 {
		cacheReadTok = min(u.CacheReadTokens, u.InputTokens)
	}
	remainingIn := max(0, u.InputTokens-cacheReadTok)
	if cacheWritePrice > 0 {
		cacheWriteTok = min(u.CacheCreationTokens, remainingIn)
	}
	nonCachedIn := max(0, remainingIn-cacheWriteTok)
	return (int64(nonCachedIn)*inPrice +
		int64(cacheReadTok)*cacheReadPrice +
		int64(cacheWriteTok)*cacheWritePrice +
		int64(u.OutputTokens)*outPrice) / 1_000_000
}

func snapshotForCapability(c capability.Capability) billing.PricingSnapshot {
	return billing.PricingSnapshot{
		Kind:                   c.Kind,
		PricingUnit:            c.PricingUnit,
		InputPriceNanoUSD:      c.InputPriceNanoUSD,
		OutputPriceNanoUSD:     c.OutputPriceNanoUSD,
		CacheReadPriceNanoUSD:  c.CacheReadPriceNanoUSD,
		CacheWritePriceNanoUSD: c.CacheWritePriceNanoUSD,
		UnitPriceNanoUSD:       c.UnitPriceNanoUSD,
		ProcurementNanoUSD:     c.ProcurementNanoUSD,
	}
}

func applyPinnedPricing(c capability.Capability, snap *billing.PricingSnapshot) capability.Capability {
	if snap == nil {
		return c
	}
	c.InputPriceNanoUSD = snap.InputPriceNanoUSD
	c.OutputPriceNanoUSD = snap.OutputPriceNanoUSD
	c.CacheReadPriceNanoUSD = snap.CacheReadPriceNanoUSD
	c.CacheWritePriceNanoUSD = snap.CacheWritePriceNanoUSD
	c.UnitPriceNanoUSD = snap.UnitPriceNanoUSD
	c.ProcurementNanoUSD = snap.ProcurementNanoUSD
	return c
}

func requestReserveIdempotencyKey(r *http.Request, p auth.Principal) string {
	if raw := strings.TrimSpace(r.Header.Get("Idempotency-Key")); raw != "" {
		return fmt.Sprintf("reserve:%s:%s:%s:%s", p.WorkspaceID, p.AppID, p.UserID, raw)
	}
	return "reserve:" + uuid.NewString()
}

var errMissingUsage = errors.New("upstream did not report token usage")

func hasTokenPricing(capItem capability.Capability) bool {
	return capItem.InputPriceNanoUSD > 0 || capItem.OutputPriceNanoUSD > 0 ||
		capItem.CacheReadPriceNanoUSD > 0 || capItem.CacheWritePriceNanoUSD > 0
}

// hasProcurementPricing reports whether the upstream cost of a request can be
// priced from configured procurement pricing. When it is false the recorded
// cost of zero means "unknown", not that the upstream call was free.
func hasProcurementPricing(capItem capability.Capability, usedCand capability.RouteCandidate) bool {
	if capItem.Kind == "model" {
		if usedCand.ProcurementInputNanoUSD > 0 || usedCand.ProcurementOutputNanoUSD > 0 ||
			usedCand.ProcurementCacheReadNanoUSD > 0 || usedCand.ProcurementCacheWriteNanoUSD > 0 {
			return true
		}
	}
	return capItem.ProcurementNanoUSD > 0
}

func calcProcurementCost(capItem capability.Capability, usedCand capability.RouteCandidate, usage protocol.Usage) int64 {
	if !hasProcurementPricing(capItem, usedCand) {
		return 0
	}
	if capItem.Kind != "model" {
		return capItem.ProcurementNanoUSD
	}
	if usedCand.ProcurementInputNanoUSD > 0 || usedCand.ProcurementOutputNanoUSD > 0 || usedCand.ProcurementCacheReadNanoUSD > 0 || usedCand.ProcurementCacheWriteNanoUSD > 0 {
		return CalcTokenAmountNanoUSD(usage, usedCand.ProcurementInputNanoUSD, usedCand.ProcurementOutputNanoUSD, usedCand.ProcurementCacheReadNanoUSD, usedCand.ProcurementCacheWriteNanoUSD)
	}
	return (int64(usage.InputTokens+usage.OutputTokens) * capItem.ProcurementNanoUSD) / 1_000_000
}

func (h *Handler) finalizeQuotaBillingAndLog(
	p auth.Principal,
	reqID string,
	taskID, quotaHoldID uuid.UUID,
	capItem capability.Capability,
	usedCand capability.RouteCandidate,
	proto protocol.Protocol,
	statusCode int,
	start time.Time,
	ttfbMS int,
	usage protocol.Usage,
	streamErr error,
	anomalyRaw []byte,
) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var (
		cost      int64
		costKnown = true
		logErr    error
		quotaErr  error
	)
	if statusCode < 400 && streamErr == nil {
		cost = calcProcurementCost(capItem, usedCand, usage)
		costKnown = hasProcurementPricing(capItem, usedCand)
		quotaErr = h.ledger.SettleQuota(ctx, quotaHoldID)
	} else {
		quotaErr = h.ledger.ReleaseQuota(ctx, quotaHoldID)
	}
	if streamErr != nil {
		logErr = fmt.Errorf("upstream stream incomplete: %w", streamErr)
	}
	if quotaErr != nil {
		slog.Error("gateway quota settlement failed", "request_id", reqID, "quota_hold_id", quotaHoldID, "error", quotaErr)
		logErr = errors.Join(logErr, fmt.Errorf("quota settlement: %w", quotaErr))
	}
	var msg string
	if logErr != nil {
		msg = logErr.Error()
	}
	h.enqueueLogFull(p, reqID, taskID, capItem, usedCand.ProviderSlug, string(proto), statusCode, start, ttfbMS, usage.InputTokens, usage.OutputTokens, usage.CacheReadTokens, usage.CacheCreationTokens, 0, 0, cost, costKnown, anomalyRaw, msg)
	return quotaErr
}

func (h *Handler) finalizeBillingAndLog(
	p auth.Principal,
	reqID string,
	taskID, holdID uuid.UUID,
	capItem capability.Capability,
	usedCand capability.RouteCandidate,
	proto protocol.Protocol,
	statusCode int,
	start time.Time,
	ttfbMS int,
	usage protocol.Usage,
	billable bool,
	streamErr error,
	anomalyRaw []byte,
) (int64, int64, error) {
	inTok, outTok := usage.InputTokens, usage.OutputTokens
	var charge, cost int64
	costKnown := true
	var usageErr error
	if billable && statusCode < 400 {
		costKnown = hasProcurementPricing(capItem, usedCand)
		if capItem.Kind != "model" {
			charge = capItem.UnitPriceNanoUSD
			cost = capItem.ProcurementNanoUSD
		} else {
			if hasTokenPricing(capItem) {
				if !usage.Reported {
					usageErr = errMissingUsage
				}
				charge = CalcTokenAmountNanoUSD(usage, capItem.InputPriceNanoUSD, capItem.OutputPriceNanoUSD, capItem.CacheReadPriceNanoUSD, capItem.CacheWritePriceNanoUSD)
			} else if streamErr == nil {
				charge = capItem.UnitPriceNanoUSD
			}
			if usedCand.ProcurementInputNanoUSD > 0 || usedCand.ProcurementOutputNanoUSD > 0 || usedCand.ProcurementCacheReadNanoUSD > 0 || usedCand.ProcurementCacheWriteNanoUSD > 0 {
				cost = CalcTokenAmountNanoUSD(usage, usedCand.ProcurementInputNanoUSD, usedCand.ProcurementOutputNanoUSD, usedCand.ProcurementCacheReadNanoUSD, usedCand.ProcurementCacheWriteNanoUSD)
			} else if capItem.ProcurementNanoUSD > 0 {
				cost = (int64(inTok+outTok) * capItem.ProcurementNanoUSD) / 1_000_000
			}
		}
	}

	actual, undercollected, err := h.settleCharge(reqID, taskID, holdID, capItem, usage, charge, cost)
	var logErrors []error
	if streamErr != nil {
		logErrors = append(logErrors, fmt.Errorf("upstream stream incomplete: %w", streamErr))
	}
	if usageErr != nil {
		logErrors = append(logErrors, usageErr)
	}
	if err != nil {
		logErrors = append(logErrors, fmt.Errorf("billing settlement: %w", err))
		slog.Error("gateway billing settlement failed", "request_id", reqID, "task_id", taskID, "hold_id", holdID, "error", err)
	} else if undercollected > 0 {
		logErrors = append(logErrors, fmt.Errorf("charge capped at %d of %d nano-USD (undercollected %d)", actual, charge, undercollected))
	}
	resultErr := errors.Join(err, usageErr)
	if resultErr != nil && streamErr == nil {
		statusCode, _ = gatewayResultError(resultErr)
	}
	var message string
	if logErr := errors.Join(logErrors...); logErr != nil {
		message = logErr.Error()
	}
	h.enqueueLogFull(p, reqID, taskID, capItem, usedCand.ProviderSlug, string(proto), statusCode, start, ttfbMS, inTok, outTok, usage.CacheReadTokens, usage.CacheCreationTokens, actual, undercollected, cost, costKnown, anomalyRaw, message)
	return actual, undercollected, resultErr
}

// setChargeHeaders publishes the settled debit and any amount the wallet did not
// cover, so a client can see what a request cost without querying the request log.
// Streaming responses finish after headers are sent, so this applies to buffered
// responses only. Media and audio endpoints call it after their own settlement.
func setChargeHeaders(w http.ResponseWriter, settledNanoUSD, undercollectedNanoUSD int64) {
	if settledNanoUSD > 0 {
		w.Header().Set("X-SoloAPI-Charge-Nano-USD", strconv.FormatInt(settledNanoUSD, 10))
	}
	if undercollectedNanoUSD > 0 {
		w.Header().Set("X-SoloAPI-Undercollected-Nano-USD", strconv.FormatInt(undercollectedNanoUSD, 10))
	}
}

func (h *Handler) settleCharge(reqID string, taskID, holdID uuid.UUID, capItem capability.Capability, usage protocol.Usage, charge, cost int64) (int64, int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if taskID != uuid.Nil && charge > 0 {
		var units map[string]any
		if capItem.Kind == "model" {
			units = map[string]any{
				"input_tokens":          usage.InputTokens,
				"output_tokens":         usage.OutputTokens,
				"cache_read_tokens":     usage.CacheReadTokens,
				"cache_creation_tokens": usage.CacheCreationTokens,
			}
		}
		_, err := h.ledger.ConsumeTaskHold(ctx, billing.ConsumeTaskHoldInput{
			HoldID:         taskID,
			CapabilityKind: capItem.Kind,
			CapabilitySlug: capItem.Slug,
			RequestID:      reqID,
			ChargeNanoUSD:  charge,
			CostNanoUSD:    cost,
			Units:          units,
		})
		if err != nil {
			return 0, 0, err
		}
		return charge, 0, nil
	}
	if holdID == uuid.Nil {
		return 0, 0, nil
	}

	settled, err := h.ledger.SettleRequestHold(ctx, holdID, charge)
	if err != nil && !errors.Is(err, billing.ErrHoldNotActive) && !errors.Is(err, billing.ErrHoldNotFound) && ctx.Err() == nil {
		// Retrying a request settlement is safe even if the first commit succeeded.
		settled, err = h.ledger.SettleRequestHold(ctx, holdID, charge)
	}
	if err != nil {
		return 0, 0, err
	}
	return settled.ActualNanoUSD, settled.UndercollectedNanoUSD, nil
}

func (h *Handler) releaseRequestHold(reqID string, holdID uuid.UUID) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := h.ledger.ReleaseHold(ctx, holdID); err != nil {
		slog.Error("gateway hold release failed", "request_id", reqID, "hold_id", holdID, "error", err)
	}
}

func writeReserveBudgetError(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, billing.ErrDailyLimitExceeded):
		httpx.WriteError(w, http.StatusPaymentRequired, "daily_limit_exceeded", err.Error())
	case errors.Is(err, billing.ErrInsufficientBalance):
		httpx.WriteError(w, http.StatusPaymentRequired, "insufficient_balance", err.Error())
	case errors.Is(err, billing.ErrHoldKeyReused), errors.Is(err, billing.ErrQuotaKeyReused):
		httpx.WriteError(w, http.StatusConflict, "idempotency_key_reused", err.Error())
	case errors.Is(err, billing.ErrHoldKeyConflict):
		httpx.WriteError(w, http.StatusConflict, "idempotency_key_conflict", err.Error())
	default:
		return false
	}
	return true
}

func gatewayResultError(err error) (int, string) {
	switch {
	case errors.Is(err, billing.ErrBudgetExceeded), errors.Is(err, billing.ErrHoldNotActive):
		return http.StatusPaymentRequired, "task_budget_unavailable"
	case errors.Is(err, errMissingUsage):
		return http.StatusBadGateway, "upstream_usage_missing"
	default:
		return http.StatusInternalServerError, "settlement_failed"
	}
}

func writeGatewayResultError(w http.ResponseWriter, err error) {
	status, code := gatewayResultError(err)
	httpx.WriteError(w, status, code, http.StatusText(status))
}

func writeTaskError(w http.ResponseWriter, err error) {
	if errors.Is(err, billing.ErrBudgetExceeded) {
		writeGatewayResultError(w, err)
		return
	}
	httpx.WriteError(w, http.StatusBadRequest, "invalid_task", err.Error())
}

func (h *Handler) checkRateLimits(w http.ResponseWriter, p auth.Principal, target capability.ResolvedTarget) bool {
	if p.RPMLimit != nil && !h.limiter.Allow("key:"+p.APIKeyID.String(), *p.RPMLimit) {
		httpx.WriteError(w, http.StatusTooManyRequests, "rate_limited", "api key rpm limit exceeded")
		return false
	}
	if target.RPMLimit != nil && !h.limiter.Allow("appcap:"+p.AppID.String()+":"+target.Capability.ID.String(), *target.RPMLimit) {
		httpx.WriteError(w, http.StatusTooManyRequests, "rate_limited", "capability rpm limit exceeded")
		return false
	}
	return true
}

func (h *Handler) validateTaskHeader(ctx context.Context, p auth.Principal, raw string, minimumCharge int64) (uuid.UUID, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return uuid.Nil, nil
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, errors.New("invalid X-SoloAPI-Task-Id")
	}
	var remaining int64
	err = h.pool.QueryRow(ctx, `
		SELECT reserved_nano_usd - consumed_nano_usd FROM wallet_holds
		WHERE id = $1 AND workspace_id = $2 AND app_id = $3 AND user_id = $4
		  AND hold_type = 'task' AND status = 'active' AND expires_at > clock_timestamp()
		  AND (NOT $5::boolean OR api_key_id = $6)
	`, id, p.WorkspaceID, p.AppID, p.UserID, p.DailyLimitNanoUSD != nil, p.APIKeyID).Scan(&remaining)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, errors.New("active task hold not found")
	}
	if err != nil {
		return uuid.Nil, err
	}
	if remaining < minimumCharge {
		return uuid.Nil, billing.ErrBudgetExceeded
	}
	// A sub-call proves the task is still alive, so slide the expiry forward without
	// changing the reserved amount or the consumed total.
	if _, renewErr := h.pool.Exec(ctx, `
		UPDATE wallet_holds
		SET expires_at = GREATEST(expires_at, clock_timestamp() + $2 * interval '1 second'),
			updated_at = clock_timestamp()
		WHERE id = $1 AND status = 'active'
	`, id, int(taskActivityTTL.Seconds())); renewErr != nil {
		slog.Warn("task hold renewal failed", "hold_id", id, "error", renewErr)
	}
	return id, nil
}

func (h *Handler) enqueueLog(
	p auth.Principal,
	reqID string,
	taskID uuid.UUID,
	capItem capability.Capability,
	providerSlug string,
	statusCode int,
	start time.Time,
	ttfbMS, inTok, outTok int,
	chargeNano, undercollectedNano, costNano int64,
	costKnown bool,
	errMsg string,
) {
	h.enqueueLogFull(p, reqID, taskID, capItem, providerSlug, "", statusCode, start, ttfbMS, inTok, outTok, 0, 0, chargeNano, undercollectedNano, costNano, costKnown, nil, errMsg)
}

func (h *Handler) enqueueLogFull(
	p auth.Principal,
	reqID string,
	taskID uuid.UUID,
	capItem capability.Capability,
	providerSlug, proto string,
	statusCode int,
	start time.Time,
	ttfbMS, inTok, outTok, cacheReadTok, cacheWriteTok int,
	chargeNano, undercollectedNano, costNano int64,
	costKnown bool,
	anomalyRaw []byte,
	errMsg string,
) {
	if h.logger == nil {
		return
	}
	uid := p.UserID
	kid := p.APIKeyID
	var taskStr string
	if taskID != uuid.Nil {
		taskStr = taskID.String()
	}
	h.logger.Enqueue(analytics.RequestLog{
		RequestID:             reqID,
		WorkspaceID:           p.WorkspaceID,
		AppID:                 p.AppID,
		UserID:                &uid,
		APIKeyID:              &kid,
		TaskID:                taskStr,
		CapabilityKind:        capItem.Kind,
		CapabilitySlug:        capItem.Slug,
		ProviderSlug:          providerSlug,
		Protocol:              proto,
		StatusCode:            statusCode,
		LatencyMS:             int(time.Since(start).Milliseconds()),
		TTFBMS:                ttfbMS,
		InputTokens:           inTok,
		OutputTokens:          outTok,
		CacheReadTokens:       cacheReadTok,
		CacheWriteTokens:      cacheWriteTok,
		ChargeNanoUSD:         chargeNano,
		UndercollectedNanoUSD: undercollectedNano,
		CostNanoUSD:           costNano,
		CostKnown:             costKnown,
		UsageAnomaly:          anomalyRaw,
		ErrorMessage:          errMsg,
	})
}

func (h *Handler) maybeCaptureSession(
	wsSettings WorkspaceGatewaySettings,
	r *http.Request,
	p auth.Principal,
	reqID string,
	proto protocol.Protocol,
	payload map[string]any,
	respHeaders http.Header,
	respBody []byte,
) {
	if h.logger == nil || !wsSettings.SessionCaptureEnabled {
		return
	}
	hours := wsSettings.SessionCaptureRetentionHours
	if hours <= 0 {
		hours = 24
	}
	if hours > 168 {
		hours = 168
	}
	var reqBodyStr string
	if payload != nil {
		if raw, err := json.Marshal(payload); err == nil {
			reqBodyStr = string(raw)
		}
	}
	uid := p.UserID
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := h.logger.SaveSessionCapture(ctx, analytics.SessionCapture{
		RequestID:       reqID,
		WorkspaceID:     p.WorkspaceID,
		AppID:           p.AppID,
		UserID:          &uid,
		Protocol:        string(proto),
		RequestHeaders:  analytics.RedactHeaders(r.Header),
		RequestBody:     reqBodyStr,
		ResponseHeaders: analytics.RedactHeaders(respHeaders),
		ResponseBody:    string(respBody),
		ExpiresAt:       time.Now().UTC().Add(time.Duration(hours) * time.Hour),
	}); err != nil {
		slog.Warn("save session capture failed", "request_id", reqID, "error", err)
	}
}

func (h *Handler) writeCapabilityError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, capability.ErrCapabilityNotFound):
		httpx.WriteError(w, http.StatusNotFound, "capability_not_found", err.Error())
	case errors.Is(err, capability.ErrAccessDenied):
		httpx.WriteError(w, http.StatusForbidden, "capability_forbidden", err.Error())
	case errors.Is(err, capability.ErrNoAvailableRoutes):
		httpx.WriteError(w, http.StatusServiceUnavailable, "no_available_routes", err.Error())
	default:
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
	}
}

func signPayload(secret []byte, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return "v1=" + hex.EncodeToString(mac.Sum(nil))
}

func requestIDFromRequest(r *http.Request) string {
	if id := strings.TrimSpace(r.Header.Get("X-Request-Id")); id != "" {
		return id
	}
	return "req_" + uuid.NewString()
}

func ensureLeadingSlash(p string) string {
	if p == "" {
		return ""
	}
	if strings.HasPrefix(p, "/") {
		return p
	}
	return "/" + p
}
