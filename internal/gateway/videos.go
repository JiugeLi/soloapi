package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/crypto"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/internal/httpx"
)

const videoHoldTTL = 2 * time.Hour

// VideoJob represents one durable async video generation task in PostgreSQL.
type VideoJob struct {
	ID            uuid.UUID  `json:"id"`
	Object        string     `json:"object"`
	WorkspaceID   uuid.UUID  `json:"workspace_id,omitempty"`
	AppID         uuid.UUID  `json:"app_id,omitempty"`
	UserID        uuid.UUID  `json:"user_id,omitempty"`
	HoldID        *uuid.UUID `json:"hold_id,omitempty"`
	Model         string     `json:"model"`
	CapabilityID  *uuid.UUID `json:"capability_id,omitempty"`
	ProviderID    *uuid.UUID `json:"provider_id,omitempty"`
	ProviderSlug  string     `json:"provider_slug,omitempty"`
	UpstreamJobID string     `json:"upstream_job_id,omitempty"`
	UpstreamModel string     `json:"upstream_model,omitempty"`
	Status        string     `json:"status"`
	Prompt        string     `json:"prompt,omitempty"`
	Seconds       int        `json:"seconds"`
	Size          string     `json:"size,omitempty"`
	ContentURL    string     `json:"content_url,omitempty"`
	ErrorMessage  string     `json:"error,omitempty"`
	ChargeNanoUSD int64      `json:"charge_nano_usd"`
	CostNanoUSD   int64      `json:"cost_nano_usd"`
	CostKnown     bool       `json:"cost_known"`
	SettledAt     *time.Time `json:"settled_at,omitempty"`
	CreatedAt     int64      `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

func (h *Handler) handleCreateVideo(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	reqID := requestIDFromRequest(r)

	rawBody, ok := h.readBoundedRequestBody(w, r, h.effectiveMaxUploadBytes())
	if !ok {
		return
	}

	var (
		modelSlug string
		prompt    string
		seconds   = 5
		size      string
		reqMeta   map[string]any
		buildBody func(upModel string) ([]byte, string, error)
	)

	ct := r.Header.Get("Content-Type")
	mediaType, params, _ := mime.ParseMediaType(ct)
	if strings.HasPrefix(mediaType, "multipart/") && params["boundary"] != "" {
		mr := multipart.NewReader(strings.NewReader(string(rawBody)), params["boundary"])
		form, err := mr.ReadForm(h.effectiveMaxUploadBytes())
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid multipart form data: "+err.Error())
			return
		}
		defer form.RemoveAll()
		modelSlug = firstFormVal(form.Value["model"])
		prompt = firstFormVal(form.Value["prompt"])
		size = firstFormVal(form.Value["size"])
		if rawSec := firstFormVal(form.Value["seconds"]); rawSec != "" {
			if n, err := strconv.Atoi(rawSec); err == nil && n > 0 {
				seconds = n
			}
		}
		reqMeta = map[string]any{"model": modelSlug, "prompt": prompt, "seconds": seconds, "size": size}
		buildBody = func(upModel string) ([]byte, string, error) {
			return encodeMultipartWithModel(form, upModel)
		}
	} else {
		var payload map[string]any
		if err := json.Unmarshal(rawBody, &payload); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
			return
		}
		modelSlug, _ = payload["model"].(string)
		modelSlug = strings.TrimSpace(modelSlug)
		prompt, _ = payload["prompt"].(string)
		size, _ = payload["size"].(string)
		seconds = parsePositiveInt(payload["seconds"], 5)
		reqMeta = payload
		buildBody = func(upModel string) ([]byte, string, error) {
			cloned := cloneJSONMap(payload)
			cloned["model"] = upModel
			b, err := json.Marshal(cloned)
			return b, "application/json", err
		}
	}

	if modelSlug == "" {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "model is required")
		return
	}
	if !checkAPIKeyModelScope(w, p, modelSlug, false) {
		return
	}

	target, err := h.store.ResolveRoutes(r.Context(), p.WorkspaceID, p.AppID, "", modelSlug)
	if err != nil {
		h.writeCapabilityError(w, err)
		return
	}
	if !h.checkRateLimits(w, p, target) {
		return
	}

	reserveAmt := calculateVideoNanoUSD(target.Capability.PricingUnit, target.Capability.UnitPriceNanoUSD, seconds)
	if reserveAmt <= 0 {
		reserveAmt = defaultModelReserveNanoUSD
	}
	pinned := snapshotForCapability(target.Capability)
	hold, err := h.ledger.Reserve(r.Context(), billing.ReserveInput{
		APIKeyID:       p.APIKeyID,
		WorkspaceID:    p.WorkspaceID,
		AppID:          p.AppID,
		UserID:         p.UserID,
		HoldType:       billing.HoldRequest,
		AmountNanoUSD:  reserveAmt,
		IdempotencyKey: requestReserveIdempotencyKey(r, p),
		TTL:            videoHoldTTL,
		PinnedPricing:  &pinned,
		RejectExisting: true,
	})
	if err != nil {
		if !writeReserveBudgetError(w, err) {
			httpx.WriteError(w, http.StatusInternalServerError, "reserve_failed", err.Error())
		}
		return
	}

	resp, usedCand, _, lastErr := h.dispatchMediaUpstream(r.Context(), reqID, target, modelSlug, "/v1/videos", buildBody)
	if resp == nil {
		h.releaseRequestHold(reqID, hold.ID)
		msg := "all upstream providers failed"
		if lastErr != nil {
			msg = lastErr.Error()
		}
		httpx.WriteError(w, http.StatusBadGateway, "upstream_error", msg)
		return
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		h.releaseRequestHold(reqID, hold.ID)
		httpx.WriteError(w, http.StatusBadGateway, "upstream_read_error", err.Error())
		return
	}
	if resp.StatusCode >= 400 {
		h.releaseRequestHold(reqID, hold.ID)
		if ct := resp.Header.Get("Content-Type"); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(respBytes)
		return
	}

	upID, upStatus, contentURL, upErrMsg := parseUpstreamVideoPayload(respBytes)
	upModel := usedCand.UpstreamModel
	if upModel == "" {
		upModel = modelSlug
	}
	reqBytes, _ := json.Marshal(reqMeta)
	if len(respBytes) == 0 {
		respBytes = []byte("{}")
	}

	effCap := applyPinnedPricing(target.Capability, hold.PinnedPricing)
	charge := calculateVideoNanoUSD(effCap.PricingUnit, effCap.UnitPriceNanoUSD, seconds)
	cost := calculateVideoNanoUSD(effCap.PricingUnit, effCap.ProcurementNanoUSD, seconds)

	jobID := uuid.New()
	_, err = h.pool.Exec(r.Context(), `
		INSERT INTO video_jobs (
			id, workspace_id, app_id, user_id, api_key_id, hold_id,
			capability_id, capability_slug, provider_id, provider_slug,
			upstream_job_id, upstream_model, status, prompt, seconds, size,
			content_url, error_message, charge_nano_usd, cost_nano_usd, cost_known,
			request_payload, upstream_response
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23)
	`, jobID, p.WorkspaceID, p.AppID, p.UserID, nullableUUID(p.APIKeyID), hold.ID,
		target.Capability.ID, target.Capability.Slug, usedCand.ProviderID, usedCand.ProviderSlug,
		upID, upModel, upStatus, prompt, seconds, size,
		contentURL, upErrMsg, charge, cost, effCap.ProcurementNanoUSD > 0,
		reqBytes, respBytes,
	)
	if err != nil {
		h.releaseRequestHold(reqID, hold.ID)
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}

	job, err := h.getVideoJob(r.Context(), jobID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if upStatus == "completed" || upStatus == "failed" || upStatus == "cancelled" {
		if finalized, ferr := h.finalizeVideoJob(r.Context(), job, upStatus, contentURL, upErrMsg, respBytes); ferr == nil {
			job = finalized
		}
	}

	w.Header().Set("X-Request-Id", reqID)
	httpx.WriteJSON(w, http.StatusCreated, job)
}

func (h *Handler) handleListVideos(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	rows, err := h.pool.Query(r.Context(), `
		SELECT `+videoJobCols+`
		FROM video_jobs
		WHERE workspace_id = $1 AND app_id = $2 AND user_id = $3 AND status <> 'deleted'
		ORDER BY created_at DESC
		LIMIT 100
	`, p.WorkspaceID, p.AppID, p.UserID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	defer rows.Close()

	jobs := []VideoJob{}
	for rows.Next() {
		j, err := scanVideoJob(rows)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		jobs = append(jobs, j)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   jobs,
	})
}

func (h *Handler) handleGetVideo(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	jobID, err := uuid.Parse(chi.URLParam(r, "videoId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid videoId")
		return
	}
	job, ok := h.loadScopedVideoJob(w, r, p, jobID)
	if !ok {
		return
	}
	if job.Status == "queued" || job.Status == "in_progress" {
		synced, err := h.syncVideoJob(r.Context(), job)
		if err == nil {
			job = synced
		}
	}
	httpx.WriteJSON(w, http.StatusOK, job)
}

func (h *Handler) handleDeleteVideo(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	jobID, err := uuid.Parse(chi.URLParam(r, "videoId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid videoId")
		return
	}
	job, ok := h.loadScopedVideoJob(w, r, p, jobID)
	if !ok {
		return
	}

	if (job.Status == "queued" || job.Status == "in_progress") && job.UpstreamJobID != "" && job.ProviderID != nil {
		_, _ = h.callVideoProvider(r.Context(), *job.ProviderID, http.MethodDelete, "/v1/videos/"+job.UpstreamJobID)
	}

	_, _ = h.finalizeVideoJob(r.Context(), job, "deleted", job.ContentURL, "deleted by caller", nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"id":      job.ID,
		"object":  "video.deleted",
		"deleted": true,
	})
}

func (h *Handler) handleGetVideoContent(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	jobID, err := uuid.Parse(chi.URLParam(r, "videoId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid videoId")
		return
	}
	job, ok := h.loadScopedVideoJob(w, r, p, jobID)
	if !ok {
		return
	}
	if job.Status == "queued" || job.Status == "in_progress" {
		if synced, syncErr := h.syncVideoJob(r.Context(), job); syncErr == nil {
			job = synced
		}
	}
	if job.Status != "completed" {
		httpx.WriteError(w, http.StatusConflict, "video_not_ready", "video status is "+job.Status)
		return
	}
	if job.ProviderID == nil {
		httpx.WriteError(w, http.StatusBadGateway, "upstream_error", "missing video provider reference")
		return
	}

	path := "/v1/videos/" + job.UpstreamJobID + "/content"
	resp, err := h.callVideoProvider(r.Context(), *job.ProviderID, http.MethodGet, path)
	if err != nil {
		httpx.WriteError(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		httpx.WriteError(w, http.StatusBadGateway, "upstream_error", string(body))
		return
	}

	setChargeHeaders(w, job.ChargeNanoUSD, 0)
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	} else {
		w.Header().Set("Content-Type", "video/mp4")
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, resp.Body)
}

func (h *Handler) loadScopedVideoJob(w http.ResponseWriter, r *http.Request, p auth.Principal, jobID uuid.UUID) (VideoJob, bool) {
	row := h.pool.QueryRow(r.Context(), `
		SELECT `+videoJobCols+`
		FROM video_jobs
		WHERE id = $1 AND workspace_id = $2 AND app_id = $3 AND user_id = $4 AND status <> 'deleted'
	`, jobID, p.WorkspaceID, p.AppID, p.UserID)
	job, err := scanVideoJob(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.WriteError(w, http.StatusNotFound, "not_found", "video job not found")
			return VideoJob{}, false
		}
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return VideoJob{}, false
	}
	return job, true
}

func (h *Handler) syncVideoJob(ctx context.Context, job VideoJob) (VideoJob, error) {
	if job.ProviderID == nil || job.UpstreamJobID == "" {
		return job, nil
	}
	resp, err := h.callVideoProvider(ctx, *job.ProviderID, http.MethodGet, "/v1/videos/"+job.UpstreamJobID)
	if err != nil {
		return job, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return job, err
	}
	if resp.StatusCode >= 400 {
		return job, fmt.Errorf("upstream status %d", resp.StatusCode)
	}

	_, status, contentURL, upErr := parseUpstreamVideoPayload(raw)
	if status == job.Status && contentURL == job.ContentURL {
		return job, nil
	}
	return h.finalizeVideoJob(ctx, job, status, contentURL, upErr, raw)
}

func (h *Handler) finalizeVideoJob(ctx context.Context, job VideoJob, newStatus, contentURL, errMsg string, rawResp []byte) (VideoJob, error) {
	if job.HoldID != nil && *job.HoldID != uuid.Nil {
		switch newStatus {
		case "completed":
			if _, err := h.ledger.SettleHold(ctx, *job.HoldID, job.ChargeNanoUSD, "video-settle:"+job.ID.String()); err != nil {
				return job, err
			}
		case "failed", "cancelled", "deleted":
			if _, err := h.ledger.ReleaseHold(ctx, *job.HoldID); err != nil && !errors.Is(err, billing.ErrHoldNotActive) {
				return job, err
			}
		}
	}

	var respArg any
	if len(rawResp) > 0 {
		respArg = rawResp
	}
	if newStatus == "completed" {
		_, err := h.pool.Exec(ctx, `
			UPDATE video_jobs
			SET status = $2,
				content_url = COALESCE(NULLIF($3, ''), content_url),
				error_message = $4,
				upstream_response = COALESCE($5::jsonb, upstream_response),
				settled_at = COALESCE(settled_at, NOW()),
				updated_at = NOW()
			WHERE id = $1
		`, job.ID, newStatus, contentURL, errMsg, respArg)
		if err != nil {
			return job, err
		}
	} else {
		_, err := h.pool.Exec(ctx, `
			UPDATE video_jobs
			SET status = $2,
				content_url = COALESCE(NULLIF($3, ''), content_url),
				error_message = $4,
				upstream_response = COALESCE($5::jsonb, upstream_response),
				updated_at = NOW()
			WHERE id = $1
		`, job.ID, newStatus, contentURL, errMsg, respArg)
		if err != nil {
			return job, err
		}
	}
	return h.getVideoJob(ctx, job.ID)
}

func (h *Handler) callVideoProvider(ctx context.Context, providerID uuid.UUID, method, defaultV1Path string) (*http.Response, error) {
	var (
		wsID    uuid.UUID
		baseURL string
	)
	if err := h.pool.QueryRow(ctx, `SELECT workspace_id, base_url FROM providers WHERE id = $1`, providerID).Scan(&wsID, &baseURL); err != nil {
		return nil, err
	}
	var (
		credID uuid.UUID
		encSec []byte
		nonce  []byte
	)
	var apiKey string
	err := h.pool.QueryRow(ctx, `
		SELECT id, encrypted_secret, nonce
		FROM provider_credentials
		WHERE provider_id = $1 AND is_active = true
		ORDER BY weight DESC, created_at ASC
		LIMIT 1
	`, providerID).Scan(&credID, &encSec, &nonce)
	if err == nil && len(encSec) > 0 {
		plain, decErr := crypto.DecryptAESGCM(h.signingSecret, encSec, nonce, []byte(wsID.String()+":"+providerID.String()+":"+credID.String()))
		if decErr == nil {
			apiKey = string(plain)
		} else if plainOld, decErr2 := crypto.DecryptAESGCM(h.signingSecret, encSec, nonce, []byte(wsID.String()+":"+providerID.String())); decErr2 == nil {
			apiKey = string(plainOld)
		}
	}

	targetURL := resolveMediaURL(baseURL, "", defaultV1Path)
	req, err := http.NewRequestWithContext(ctx, method, targetURL, nil)
	if err != nil {
		return nil, err
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	return h.client.Do(req)
}

// ReconcilePendingVideos polls pending video jobs from PostgreSQL and settles or releases
// their wallet holds idempotently once completed or failed across server restarts.
func (h *Handler) ReconcilePendingVideos(ctx context.Context) (checked, completed, released int, err error) {
	rows, qErr := h.pool.Query(ctx, `
		SELECT `+videoJobCols+`
		FROM video_jobs
		WHERE status IN ('queued', 'in_progress')
		ORDER BY updated_at ASC
		LIMIT 100
	`)
	if qErr != nil {
		return 0, 0, 0, qErr
	}
	defer rows.Close()

	var pending []VideoJob
	for rows.Next() {
		j, scanErr := scanVideoJob(rows)
		if scanErr != nil {
			return 0, 0, 0, scanErr
		}
		pending = append(pending, j)
	}
	if rows.Err() != nil {
		return 0, 0, 0, rows.Err()
	}

	var aggErr error
	for _, job := range pending {
		if ctx.Err() != nil {
			break
		}
		checked++
		updated, syncErr := h.syncVideoJob(ctx, job)
		if syncErr != nil {
			aggErr = errors.Join(aggErr, fmt.Errorf("reconcile video %s: %w", job.ID, syncErr))
			continue
		}
		switch updated.Status {
		case "completed":
			completed++
		case "failed", "cancelled":
			released++
		}
	}
	return checked, completed, released, aggErr
}

// RunVideoReconciliation periodically reconciles in-flight video jobs until ctx cancels.
func (h *Handler) RunVideoReconciliation(ctx context.Context) {
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		sweepCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		_, completed, released, err := h.ReconcilePendingVideos(sweepCtx)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("video reconciliation failed", "error", err)
		}
		if completed > 0 || released > 0 {
			slog.Info("reconciled video jobs", "completed", completed, "released", released)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

const videoJobCols = `id, workspace_id, app_id, user_id, hold_id,
	capability_slug, capability_id, provider_id, provider_slug,
	upstream_job_id, upstream_model, status, prompt, seconds, size,
	content_url, error_message, charge_nano_usd, cost_nano_usd, cost_known,
	settled_at, created_at, updated_at`

func (h *Handler) getVideoJob(ctx context.Context, id uuid.UUID) (VideoJob, error) {
	return scanVideoJob(h.pool.QueryRow(ctx, `SELECT `+videoJobCols+` FROM video_jobs WHERE id = $1`, id))
}

func scanVideoJob(row pgx.Row) (VideoJob, error) {
	var (
		j         VideoJob
		createdAt time.Time
	)
	err := row.Scan(
		&j.ID, &j.WorkspaceID, &j.AppID, &j.UserID, &j.HoldID,
		&j.Model, &j.CapabilityID, &j.ProviderID, &j.ProviderSlug,
		&j.UpstreamJobID, &j.UpstreamModel, &j.Status, &j.Prompt, &j.Seconds, &j.Size,
		&j.ContentURL, &j.ErrorMessage, &j.ChargeNanoUSD, &j.CostNanoUSD, &j.CostKnown,
		&j.SettledAt, &createdAt, &j.UpdatedAt,
	)
	j.Object = "video"
	j.CreatedAt = createdAt.Unix()
	return j, err
}

func parseUpstreamVideoPayload(raw []byte) (upID, status, contentURL, errMsg string) {
	var payload map[string]any
	_ = json.Unmarshal(raw, &payload)
	if payload == nil {
		return "", "queued", "", ""
	}
	upID, _ = payload["id"].(string)
	rawStatus, _ := payload["status"].(string)
	switch strings.ToLower(strings.TrimSpace(rawStatus)) {
	case "completed", "succeeded", "done":
		status = "completed"
	case "failed", "error":
		status = "failed"
	case "cancelled", "canceled":
		status = "cancelled"
	case "in_progress", "processing", "running":
		status = "in_progress"
	default:
		status = "queued"
	}
	contentURL, _ = payload["content_url"].(string)
	if contentURL == "" {
		contentURL, _ = payload["url"].(string)
	}
	switch e := payload["error"].(type) {
	case string:
		errMsg = e
	case map[string]any:
		errMsg, _ = e["message"].(string)
	}
	return upID, status, contentURL, errMsg
}

func calculateVideoNanoUSD(pricingUnit string, unitPriceNano int64, seconds int) int64 {
	if unitPriceNano <= 0 {
		return 0
	}
	switch pricingUnit {
	case "second":
		return int64(max(1, seconds)) * unitPriceNano
	case "minute":
		return (int64(max(1, seconds))*unitPriceNano + 30) / 60
	default:
		return unitPriceNano
	}
}

func nullableUUID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

func init() {
	_ = db.WithTx
}
