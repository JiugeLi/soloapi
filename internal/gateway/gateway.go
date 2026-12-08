package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JiugeLi/soloapi/internal/analytics"
	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/capability"
	"github.com/JiugeLi/soloapi/internal/httpx"
)

const (
	defaultModelReserveNanoUSD int64 = 1_000_000 // $0.001 initial pre-auth if unit_price_nano_usd is 0
	defaultCooldownDuration          = 30 * time.Second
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
	pool          *pgxpool.Pool
	store         *capability.Store
	ledger        *billing.Ledger
	logger        *analytics.Writer
	limiter       *RateLimiter
	client        *http.Client
	signingSecret []byte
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
		pool:          pool,
		store:         store,
		ledger:        ledger,
		logger:        logger,
		limiter:       NewRateLimiter(),
		client:        &http.Client{Transport: transport},
		signingSecret: signingSecret,
	}
}

// RegisterRoutes mounts all /v1/* gateway endpoints and admin router simulator.
func (h *Handler) RegisterRoutes(r chi.Router, authSvc *auth.Service) {
	r.Group(func(ar chi.Router) {
		ar.Use(authSvc.RequireAuth)
		ar.Use(auth.RequireSystemPermission("providers:manage"))
		ar.Post("/api/v1/router/simulate", h.handleRouterSimulate)
	})

	r.Group(func(gr chi.Router) {
		gr.Use(authSvc.RequireAPIKey)

		gr.Get("/v1/models", h.handleListModels)
		gr.Post("/v1/chat/completions", h.handleChatCompletions)
		gr.Post("/v1/messages", h.handleAnthropicMessages)

		gr.Post("/v1/tools/{slug}/invoke", h.handleInvokeKind("tool"))
		gr.Post("/v1/mcp/{slug}", h.handleInvokeKind("mcp"))
		gr.Post("/v1/agents/{slug}/invoke", h.handleInvokeKind("agent"))
		gr.Post("/v1/capabilities/{slug}/invoke", h.handleInvokeKind(""))

		gr.Post("/v1/tasks", h.handleCreateTask)
		gr.Post("/v1/tasks/{taskId}/complete", h.handleCompleteTask)
	})
}

func (h *Handler) handleRouterSimulate(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var body struct {
		Messages []any `json:"messages"`
		HasTools bool  `json:"has_tools"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	tier, reason := ClassifyComplexity(body.Messages, body.HasTools)
	models, err := h.store.ListSoloAutoModels(r.Context(), p.WorkspaceID, p.AppID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	selected, ok := SelectSoloAutoModel(models, tier)
	var selectedModel any
	if ok {
		selectedModel = selected
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"tier":                    tier,
		"reason":                  reason,
		"selected_model":          selectedModel,
		"available_tiered_models": models,
	})
}

func (h *Handler) handleListModels(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	models, err := h.store.ListSoloAutoModels(r.Context(), p.WorkspaceID, p.AppID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}

	type modelCard struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		OwnedBy string `json:"owned_by"`
		Tier    *int   `json:"solo_auto_tier,omitempty"`
	}

	data := make([]modelCard, 0, len(models)+1)
	hasTiered := false
	for _, m := range models {
		if m.SoloAutoTier != nil {
			hasTiered = true
		}
		data = append(data, modelCard{
			ID:      m.Slug,
			Object:  "model",
			OwnedBy: "soloapi",
			Tier:    m.SoloAutoTier,
		})
	}
	if hasTiered {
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

func (h *Handler) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "failed to read request body")
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}

	requestedModel, _ := payload["model"].(string)
	if strings.TrimSpace(requestedModel) == "" {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "model is required")
		return
	}

	resolvedSlug := requestedModel
	var autoReason string
	if requestedModel == "solo-auto" {
		models, err := h.store.ListSoloAutoModels(r.Context(), p.WorkspaceID, p.AppID)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		msgs, _ := payload["messages"].([]any)
		tools, _ := payload["tools"].([]any)
		tier, reason := ClassifyComplexity(msgs, len(tools) > 0)
		chosen, ok := SelectSoloAutoModel(models, tier)
		if !ok {
			httpx.WriteError(w, http.StatusServiceUnavailable, "no_models", "no solo-auto tiered models available")
			return
		}
		resolvedSlug = chosen.Slug
		autoReason = reason
	}

	isStream, _ := payload["stream"].(bool)
	if isStream {
		if _, exists := payload["stream_options"]; !exists {
			payload["stream_options"] = map[string]any{"include_usage": true}
		}
	}

	h.dispatchModel(w, r, p, "model", resolvedSlug, payload, isStream, false, autoReason)
}

func (h *Handler) handleAnthropicMessages(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "failed to read request body")
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	requestedModel, _ := payload["model"].(string)
	if strings.TrimSpace(requestedModel) == "" {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "model is required")
		return
	}
	isStream, _ := payload["stream"].(bool)
	h.dispatchModel(w, r, p, "model", requestedModel, payload, isStream, true, "")
}

func (h *Handler) handleInvokeKind(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		slug := chi.URLParam(r, "slug")
		rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "failed to read request body")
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
			if err := json.Unmarshal(rawBody, &payload); err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
				return
			}
			isStream, _ := payload["stream"].(bool)
			h.dispatchModel(w, r, p, "model", slug, payload, isStream, false, "")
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
	if body.IdempotencyKey == "" {
		body.IdempotencyKey = "task:" + uuid.NewString()
	}
	ttl := 30 * time.Minute
	if body.TTLSeconds > 0 {
		ttl = time.Duration(body.TTLSeconds) * time.Second
	}

	hold, err := h.ledger.Reserve(r.Context(), billing.ReserveInput{
		WorkspaceID:    p.WorkspaceID,
		AppID:          p.AppID,
		UserID:         p.UserID,
		HoldType:       billing.HoldTask,
		AmountNanoUSD:  body.BudgetNanoUSD,
		IdempotencyKey: body.IdempotencyKey,
		TTL:            ttl,
	})
	if err != nil {
		if errors.Is(err, billing.ErrInsufficientBalance) {
			httpx.WriteError(w, http.StatusPaymentRequired, "insufficient_balance", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "task_reserve_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"task_id":           hold.ID,
		"budget_nano_usd":   hold.ReservedNanoUSD,
		"consumed_nano_usd": hold.ConsumedNanoUSD,
		"expires_at":        hold.ExpiresAt,
	})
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

func (h *Handler) dispatchModel(
	w http.ResponseWriter,
	r *http.Request,
	p auth.Principal,
	kind, slug string,
	payload map[string]any,
	isStream, isAnthropic bool,
	autoReason string,
) {
	start := time.Now()
	reqID := requestIDFromRequest(r)

	target, err := h.store.ResolveRoutes(r.Context(), p.WorkspaceID, p.AppID, kind, slug)
	if err != nil {
		h.writeCapabilityError(w, err)
		return
	}

	if !h.checkRateLimits(w, p, target) {
		return
	}

	taskID, hasTask, err := h.validateTaskHeader(r.Context(), p, r.Header.Get("X-SoloAPI-Task-Id"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "invalid_task", err.Error())
		return
	}

	var hold billing.WalletHold
	if !hasTask {
		reserveAmt := target.Capability.UnitPriceNanoUSD
		if reserveAmt <= 0 {
			reserveAmt = defaultModelReserveNanoUSD
		}
		hold, err = h.ledger.Reserve(r.Context(), billing.ReserveInput{
			WorkspaceID:    p.WorkspaceID,
			AppID:          p.AppID,
			UserID:         p.UserID,
			HoldType:       billing.HoldRequest,
			AmountNanoUSD:  reserveAmt,
			IdempotencyKey: "reserve:" + reqID,
		})
		if err != nil {
			if errors.Is(err, billing.ErrInsufficientBalance) {
				httpx.WriteError(w, http.StatusPaymentRequired, "insufficient_balance", err.Error())
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, "reserve_failed", err.Error())
			return
		}
	}

	var (
		resp     *http.Response
		usedCand capability.RouteCandidate
		lastErr  error
	)

	for _, cand := range target.Candidates {
		upstreamPayload := cloneMap(payload)
		if cand.UpstreamModel != "" {
			upstreamPayload["model"] = cand.UpstreamModel
		} else {
			upstreamPayload["model"] = slug
		}
		bodyBytes, _ := json.Marshal(upstreamPayload)

		path := cand.UpstreamPath
		if path == "" {
			if isAnthropic {
				path = "/v1/messages"
			} else {
				path = "/v1/chat/completions"
			}
		}
		targetURL := cand.BaseURL + ensureLeadingSlash(path)
		req, reqErr := http.NewRequestWithContext(r.Context(), http.MethodPost, targetURL, bytes.NewReader(bodyBytes))
		if reqErr != nil {
			lastErr = reqErr
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Request-Id", reqID)
		if cand.APIKey != "" {
			if isAnthropic || cand.Protocol == "anthropic" {
				req.Header.Set("x-api-key", cand.APIKey)
				req.Header.Set("anthropic-version", "2023-06-01")
			} else {
				req.Header.Set("Authorization", "Bearer "+cand.APIKey)
			}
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
		if !hasTask {
			_, _ = h.ledger.ReleaseHold(context.Background(), hold.ID)
		}
		msg := "all upstream providers failed"
		if lastErr != nil {
			msg = lastErr.Error()
		}
		h.enqueueLog(p, reqID, taskID, target.Capability, usedCand.ProviderSlug, http.StatusBadGateway, start, 0, 0, 0, 0, 0, msg)
		httpx.WriteError(w, http.StatusBadGateway, "upstream_error", msg)
		return
	}
	defer resp.Body.Close()

	ttfbMS := int(time.Since(start).Milliseconds())
	if autoReason != "" {
		w.Header().Set("X-SoloAPI-Route-Model", slug)
		w.Header().Set("X-SoloAPI-Auto-Reason", autoReason)
	}
	w.Header().Set("X-Request-Id", reqID)

	if isStream && resp.StatusCode < 400 && strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		inTok, outTok := h.streamSSE(w, resp)
		h.finalizeBillingAndLog(p, reqID, taskID, hasTask, hold.ID, target.Capability, usedCand.ProviderSlug, resp.StatusCode, start, ttfbMS, inTok, outTok, "")
		return
	}

	respBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if readErr != nil {
		if !hasTask {
			_, _ = h.ledger.ReleaseHold(context.Background(), hold.ID)
		}
		h.enqueueLog(p, reqID, taskID, target.Capability, usedCand.ProviderSlug, http.StatusBadGateway, start, ttfbMS, 0, 0, 0, 0, readErr.Error())
		httpx.WriteError(w, http.StatusBadGateway, "upstream_read_error", readErr.Error())
		return
	}

	inTok, outTok := extractJSONUsage(respBytes, isAnthropic)
	if resp.StatusCode >= 400 {
		inTok, outTok = 0, 0
	}

	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	} else {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBytes)

	h.finalizeBillingAndLog(p, reqID, taskID, hasTask, hold.ID, target.Capability, usedCand.ProviderSlug, resp.StatusCode, start, ttfbMS, inTok, outTok, "")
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

	taskID, hasTask, err := h.validateTaskHeader(r.Context(), p, r.Header.Get("X-SoloAPI-Task-Id"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "invalid_task", err.Error())
		return
	}

	var hold billing.WalletHold
	if isBillable && !hasTask && target.Capability.UnitPriceNanoUSD > 0 {
		hold, err = h.ledger.Reserve(r.Context(), billing.ReserveInput{
			WorkspaceID:    p.WorkspaceID,
			AppID:          p.AppID,
			UserID:         p.UserID,
			HoldType:       billing.HoldRequest,
			AmountNanoUSD:  target.Capability.UnitPriceNanoUSD,
			IdempotencyKey: "reserve:" + reqID,
		})
		if err != nil {
			if errors.Is(err, billing.ErrInsufficientBalance) {
				httpx.WriteError(w, http.StatusPaymentRequired, "insufficient_balance", err.Error())
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, "reserve_failed", err.Error())
			return
		}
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
		if cand.APIKey != "" {
			req.Header.Set("Authorization", "Bearer "+cand.APIKey)
		}
		if target.Capability.Kind == "tool" {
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
			_, _ = h.ledger.ReleaseHold(context.Background(), hold.ID)
		}
		msg := "all upstream providers failed"
		if lastErr != nil {
			msg = lastErr.Error()
		}
		h.enqueueLog(p, reqID, taskID, target.Capability, usedCand.ProviderSlug, http.StatusBadGateway, start, 0, 0, 0, 0, 0, msg)
		httpx.WriteError(w, http.StatusBadGateway, "upstream_error", msg)
		return
	}
	defer resp.Body.Close()

	ttfbMS := int(time.Since(start).Milliseconds())
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		if hold.ID != uuid.Nil {
			_, _ = h.ledger.ReleaseHold(context.Background(), hold.ID)
		}
		httpx.WriteError(w, http.StatusBadGateway, "upstream_read_error", err.Error())
		return
	}

	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		w.Header().Set("Mcp-Session-Id", sid)
	}
	w.Header().Set("X-Request-Id", reqID)
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBytes)

	var charge, cost int64
	if isBillable && resp.StatusCode < 400 {
		charge = target.Capability.UnitPriceNanoUSD
		cost = target.Capability.ProcurementNanoUSD
	}

	if hasTask && isBillable && charge > 0 {
		_, _ = h.ledger.ConsumeTaskHold(context.Background(), billing.ConsumeTaskHoldInput{
			HoldID:         taskID,
			CapabilityKind: target.Capability.Kind,
			CapabilitySlug: target.Capability.Slug,
			RequestID:      reqID,
			ChargeNanoUSD:  charge,
			CostNanoUSD:    cost,
		})
	} else if hold.ID != uuid.Nil {
		_, _ = h.ledger.SettleHold(context.Background(), hold.ID, charge, "settle:"+reqID)
	}

	h.enqueueLog(p, reqID, taskID, target.Capability, usedCand.ProviderSlug, resp.StatusCode, start, ttfbMS, 0, 0, charge, cost, "")
}

func (h *Handler) finalizeBillingAndLog(
	p auth.Principal,
	reqID string,
	taskID uuid.UUID,
	hasTask bool,
	holdID uuid.UUID,
	capItem capability.Capability,
	providerSlug string,
	statusCode int,
	start time.Time,
	ttfbMS int,
	inTok, outTok int,
	errMsg string,
) {
	var chargeNano, costNano int64
	if statusCode < 400 {
		if capItem.InputPriceNanoUSD > 0 || capItem.OutputPriceNanoUSD > 0 {
			// Prices are nano-USD per 1,000,000 tokens.
			chargeNano = (int64(inTok)*capItem.InputPriceNanoUSD + int64(outTok)*capItem.OutputPriceNanoUSD) / 1_000_000
		} else if capItem.UnitPriceNanoUSD > 0 {
			chargeNano = capItem.UnitPriceNanoUSD
		}
		if capItem.ProcurementNanoUSD > 0 {
			costNano = (int64(inTok+outTok) * capItem.ProcurementNanoUSD) / 1_000_000
		}
	}

	bg := context.Background()
	if hasTask {
		if statusCode < 400 && chargeNano > 0 {
			_, _ = h.ledger.ConsumeTaskHold(bg, billing.ConsumeTaskHoldInput{
				HoldID:         taskID,
				CapabilityKind: capItem.Kind,
				CapabilitySlug: capItem.Slug,
				RequestID:      reqID,
				ChargeNanoUSD:  chargeNano,
				CostNanoUSD:    costNano,
				Units:          map[string]any{"input_tokens": inTok, "output_tokens": outTok},
			})
		}
	} else if holdID != uuid.Nil {
		_, _ = h.ledger.SettleHold(bg, holdID, chargeNano, "settle:"+reqID)
	}

	h.enqueueLog(p, reqID, taskID, capItem, providerSlug, statusCode, start, ttfbMS, inTok, outTok, chargeNano, costNano, errMsg)
}

func (h *Handler) streamSSE(w http.ResponseWriter, resp *http.Response) (inTok, outTok int) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(resp.StatusCode)

	flusher, canFlush := w.(http.Flusher)
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := scanner.Bytes()
		if bytes.HasPrefix(line, []byte("data: ")) {
			data := bytes.TrimSpace(line[6:])
			if len(data) > 0 && !bytes.Equal(data, []byte("[DONE]")) {
				in, out := extractStreamChunkUsage(data)
				if in > 0 {
					inTok = in
				}
				if out > 0 {
					outTok = out
				}
			}
		}
		_, _ = w.Write(line)
		_, _ = w.Write([]byte("\n"))
		if len(line) == 0 && canFlush {
			flusher.Flush()
		}
	}
	if canFlush {
		flusher.Flush()
	}
	return inTok, outTok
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

func (h *Handler) validateTaskHeader(ctx context.Context, p auth.Principal, raw string) (uuid.UUID, bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return uuid.Nil, false, nil
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, false, errors.New("invalid X-SoloAPI-Task-Id")
	}
	var valid bool
	err = h.pool.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM wallet_holds
			WHERE id = $1 AND workspace_id = $2 AND app_id = $3 AND user_id = $4
			  AND hold_type = 'task' AND status = 'active'
		)
	`, id, p.WorkspaceID, p.AppID, p.UserID).Scan(&valid)
	if err != nil || !valid {
		return uuid.Nil, false, errors.New("active task hold not found")
	}
	return id, true, nil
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
	chargeNano, costNano int64,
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
		RequestID:      reqID,
		WorkspaceID:    p.WorkspaceID,
		AppID:          p.AppID,
		UserID:         &uid,
		APIKeyID:       &kid,
		TaskID:         taskStr,
		CapabilityKind: capItem.Kind,
		CapabilitySlug: capItem.Slug,
		ProviderSlug:   providerSlug,
		StatusCode:     statusCode,
		LatencyMS:      int(time.Since(start).Milliseconds()),
		TTFBMS:         ttfbMS,
		InputTokens:    inTok,
		OutputTokens:   outTok,
		ChargeNanoUSD:  chargeNano,
		CostNanoUSD:    costNano,
		ErrorMessage:   errMsg,
	})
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

func extractJSONUsage(body []byte, isAnthropic bool) (inTok, outTok int) {
	var parsed struct {
		Usage *struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			InputTokens      int `json:"input_tokens"`
			OutputTokens     int `json:"output_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(body, &parsed) != nil || parsed.Usage == nil {
		return 0, 0
	}
	if isAnthropic || parsed.Usage.InputTokens > 0 || parsed.Usage.OutputTokens > 0 {
		return parsed.Usage.InputTokens, parsed.Usage.OutputTokens
	}
	return parsed.Usage.PromptTokens, parsed.Usage.CompletionTokens
}

func extractStreamChunkUsage(data []byte) (inTok, outTok int) {
	var chunk struct {
		Usage *struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			InputTokens      int `json:"input_tokens"`
			OutputTokens     int `json:"output_tokens"`
		} `json:"usage"`
		Message *struct {
			Usage *struct {
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(data, &chunk) != nil {
		return 0, 0
	}
	if chunk.Usage != nil {
		inTok = max(chunk.Usage.PromptTokens, chunk.Usage.InputTokens)
		outTok = max(chunk.Usage.CompletionTokens, chunk.Usage.OutputTokens)
	}
	if chunk.Message != nil && chunk.Message.Usage != nil {
		inTok = max(inTok, chunk.Message.Usage.InputTokens)
		outTok = max(outTok, chunk.Message.Usage.OutputTokens)
	}
	return inTok, outTok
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

func cloneMap(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}
