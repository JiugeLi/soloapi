package gateway

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/capability"
	"github.com/JiugeLi/soloapi/internal/gateway/protocol"
	"github.com/JiugeLi/soloapi/internal/httpx"
)

const defaultMaxUploadBytes int64 = 25 << 20 // 25 MiB

// SetMaxUploadBytes overrides the gateway multipart/media upload size cap (0 restores 25 MiB default).
func (h *Handler) SetMaxUploadBytes(n int64) {
	if n <= 0 {
		h.maxUploadBytes = defaultMaxUploadBytes
		return
	}
	h.maxUploadBytes = n
}

func (h *Handler) effectiveMaxUploadBytes() int64 {
	if h.maxUploadBytes > 0 {
		return h.maxUploadBytes
	}
	return defaultMaxUploadBytes
}

func (h *Handler) effectiveModelRequestMaxBytes() int64 {
	if h != nil && h.modelRequestMaxBytes > 0 {
		return h.modelRequestMaxBytes
	}
	return 8 << 20
}

func writeAnthropicError(w http.ResponseWriter, status int, errType, message string) {
	httpx.WriteJSON(w, status, map[string]any{
		"type": "error",
		"error": map[string]string{
			"type":    errType,
			"message": message,
		},
	})
}

func (h *Handler) decodeBoundedRequestBody(w http.ResponseWriter, r *http.Request, limit int64) (raw []byte, status int, code, msg string, err error) {
	reqID := requestIDFromRequest(r)
	w.Header().Set("X-Request-Id", reqID)

	enc := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding")))
	switch enc {
	case "", "identity", "gzip", "x-gzip", "deflate":
	default:
		return nil, http.StatusUnsupportedMediaType, "unsupported_content_encoding", fmt.Sprintf("unsupported Content-Encoding: %s", enc), fmt.Errorf("unsupported content-encoding %q", enc)
	}

	if r.ContentLength > limit {
		return nil, http.StatusRequestEntityTooLarge, "request_entity_too_large", fmt.Sprintf("request body exceeds %d byte limit", limit), fmt.Errorf("content-length %d exceeds limit %d", r.ContentLength, limit)
	}

	body := r.Body
	if body == nil {
		body = http.NoBody
	}
	wire, readErr := io.ReadAll(http.MaxBytesReader(w, body, limit))
	if readErr != nil {
		var maxErr *http.MaxBytesError
		if errors.As(readErr, &maxErr) {
			return nil, http.StatusRequestEntityTooLarge, "request_entity_too_large", fmt.Sprintf("request body exceeds %d byte limit", limit), readErr
		}
		return nil, http.StatusBadRequest, "bad_request", "failed to read request body", readErr
	}

	if enc == "" || enc == "identity" {
		return wire, 0, "", "", nil
	}

	var decoded []byte
	var decErr error
	switch enc {
	case "gzip", "x-gzip":
		gz, gzErr := gzip.NewReader(bytes.NewReader(wire))
		if gzErr != nil {
			return nil, http.StatusBadRequest, "bad_request", "invalid gzip request body", gzErr
		}
		defer gz.Close()
		decoded, decErr = io.ReadAll(io.LimitReader(gz, limit+1))
		if decErr != nil {
			return nil, http.StatusBadRequest, "bad_request", "invalid gzip request body", decErr
		}
	case "deflate":
		zr, zErr := zlib.NewReader(bytes.NewReader(wire))
		if zErr == nil {
			defer zr.Close()
			decoded, decErr = io.ReadAll(io.LimitReader(zr, limit+1))
		} else if errors.Is(zErr, zlib.ErrHeader) {
			fr := flate.NewReader(bytes.NewReader(wire))
			defer fr.Close()
			decoded, decErr = io.ReadAll(io.LimitReader(fr, limit+1))
		} else {
			return nil, http.StatusBadRequest, "bad_request", "invalid deflate request body", zErr
		}
		if decErr != nil {
			return nil, http.StatusBadRequest, "bad_request", "invalid deflate request body", decErr
		}
	}

	if int64(len(decoded)) > limit {
		return nil, http.StatusRequestEntityTooLarge, "request_entity_too_large", fmt.Sprintf("request body exceeds %d byte limit", limit), fmt.Errorf("decompressed body exceeds limit %d", limit)
	}
	return decoded, 0, "", "", nil
}

func (h *Handler) readBoundedRequestBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, bool) {
	raw, status, code, msg, err := h.decodeBoundedRequestBody(w, r, limit)
	if status != 0 {
		slog.Warn("gateway request body rejected",
			"request_id", requestIDFromRequest(r),
			"path", r.URL.Path,
			"status", status,
			"code", code,
			"content_encoding", r.Header.Get("Content-Encoding"),
			"content_type", r.Header.Get("Content-Type"),
			"content_length", r.ContentLength,
			"error", err,
		)
		httpx.WriteError(w, status, code, msg)
		return nil, false
	}
	return raw, true
}

// handleCountTokens implements POST /v1/messages/count_tokens (Anthropic Messages token counting).
func (h *Handler) handleCountTokens(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	reqID := requestIDFromRequest(r)
	rawBody, status, code, msg, decErr := h.decodeBoundedRequestBody(w, r, h.effectiveModelRequestMaxBytes())
	if status != 0 {
		slog.Warn("gateway request body rejected",
			"request_id", reqID,
			"path", r.URL.Path,
			"status", status,
			"code", code,
			"content_encoding", r.Header.Get("Content-Encoding"),
			"content_type", r.Header.Get("Content-Type"),
			"content_length", r.ContentLength,
			"error", decErr,
		)
		writeAnthropicError(w, status, "invalid_request_error", msg)
		return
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
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "invalid JSON request body")
		return
	}
	modelSlug, _ := payload["model"].(string)
	modelSlug = strings.TrimSpace(modelSlug)
	if modelSlug == "" {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	msgs, hasMsgs := payload["messages"].([]any)
	if !hasMsgs || len(msgs) == 0 {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "messages must be a non-empty array")
		return
	}

	// Verify model scope & app binding without allocating any wallet hold.
	if isAuto, profileSlug, valid := ParseSoloAutoModel(modelSlug); isAuto {
		if !valid {
			writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "invalid solo-auto routing profile")
			return
		}
		models, err := h.store.ListSoloAutoModels(r.Context(), p.WorkspaceID, p.AppID)
		if err != nil {
			writeAnthropicError(w, http.StatusInternalServerError, "api_error", err.Error())
			return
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
				checkAPIKeyModelScope(w, p, autoName, true)
				return
			}
			models = filtered
		}
		var profile *RoutingProfile
		if profileSlug != "" {
			wsSettings, _ := h.loadWorkspaceGatewaySettings(r.Context(), p.WorkspaceID)
			prof, ok := wsSettings.RoutingProfiles[profileSlug]
			if !ok {
				writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "unknown routing profile: "+profileSlug)
				return
			}
			profile = &prof
		}
		if _, err := ResolveSoloAutoDecision(models, msgs, false, profileSlug, profile); err != nil {
			writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
	} else {
		if !checkAPIKeyModelScope(w, p, modelSlug, true) {
			return
		}
		if _, err := h.store.ResolveRoutes(r.Context(), p.WorkspaceID, p.AppID, "model", modelSlug); err != nil {
			switch {
			case errors.Is(err, capability.ErrAccessDenied):
				writeAnthropicError(w, http.StatusForbidden, "permission_error", err.Error())
			case errors.Is(err, capability.ErrCapabilityNotFound):
				writeAnthropicError(w, http.StatusNotFound, "not_found_error", err.Error())
			default:
				writeAnthropicError(w, http.StatusServiceUnavailable, "api_error", err.Error())
			}
			return
		}
	}

	tokens, _ := EstimateInputTokens(payload, MaxInputTokens)
	httpx.WriteJSON(w, http.StatusOK, map[string]int{"input_tokens": tokens})
}

func (h *Handler) handleImageGenerations(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	rawBody, ok := h.readBoundedRequestBody(w, r, 8<<20)
	if !ok {
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	modelSlug, _ := payload["model"].(string)
	modelSlug = strings.TrimSpace(modelSlug)
	if modelSlug == "" {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "model is required")
		return
	}
	nImages := parsePositiveInt(payload["n"], 1)
	h.dispatchImageRequest(w, r, p, modelSlug, nImages, "/v1/images/generations", func(upModel string) ([]byte, string, error) {
		cloned := cloneJSONMap(payload)
		cloned["model"] = upModel
		b, err := json.Marshal(cloned)
		return b, "application/json", err
	})
}

func (h *Handler) handleImageEdits(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	rawBody, ok := h.readBoundedRequestBody(w, r, h.effectiveMaxUploadBytes())
	if !ok {
		return
	}
	ct := r.Header.Get("Content-Type")
	mediaType, params, _ := mime.ParseMediaType(ct)
	if strings.HasPrefix(mediaType, "multipart/") && params["boundary"] != "" {
		mr := multipart.NewReader(bytes.NewReader(rawBody), params["boundary"])
		form, err := mr.ReadForm(h.effectiveMaxUploadBytes())
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid multipart form data: "+err.Error())
			return
		}
		defer form.RemoveAll()
		modelSlug := firstFormVal(form.Value["model"])
		if modelSlug == "" {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "model is required")
			return
		}
		nImages := 1
		if rawN := firstFormVal(form.Value["n"]); rawN != "" {
			if parsed, err := strconv.Atoi(rawN); err == nil && parsed > 0 {
				nImages = parsed
			}
		}
		h.dispatchImageRequest(w, r, p, modelSlug, nImages, "/v1/images/edits", func(upModel string) ([]byte, string, error) {
			return encodeMultipartWithModel(form, upModel)
		})
		return
	}

	var payload map[string]any
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid JSON or multipart request")
		return
	}
	modelSlug, _ := payload["model"].(string)
	modelSlug = strings.TrimSpace(modelSlug)
	if modelSlug == "" {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "model is required")
		return
	}
	nImages := parsePositiveInt(payload["n"], 1)
	h.dispatchImageRequest(w, r, p, modelSlug, nImages, "/v1/images/edits", func(upModel string) ([]byte, string, error) {
		cloned := cloneJSONMap(payload)
		cloned["model"] = upModel
		b, err := json.Marshal(cloned)
		return b, "application/json", err
	})
}

func (h *Handler) dispatchImageRequest(
	w http.ResponseWriter,
	r *http.Request,
	p auth.Principal,
	modelSlug string,
	requestedCount int,
	defaultPath string,
	buildBody func(upModel string) ([]byte, string, error),
) {
	start := time.Now()
	reqID := requestIDFromRequest(r)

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

	unitPrice := target.Capability.UnitPriceNanoUSD
	reserveAmt := int64(max(1, requestedCount)) * unitPrice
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
		PinnedPricing:  &pinned,
		RejectExisting: true,
	})
	if err != nil {
		if !writeReserveBudgetError(w, err) {
			httpx.WriteError(w, http.StatusInternalServerError, "reserve_failed", err.Error())
		}
		return
	}
	effCap := applyPinnedPricing(target.Capability, hold.PinnedPricing)
	stopLease := h.ledger.KeepRequestHoldAlive(r.Context(), hold.ID)
	defer stopLease()

	resp, usedCand, attemptStart, lastErr := h.dispatchMediaUpstream(r.Context(), reqID, target, modelSlug, defaultPath, buildBody)
	if resp == nil {
		h.releaseRequestHold(reqID, hold.ID)
		msg := "all upstream providers failed"
		if lastErr != nil {
			msg = lastErr.Error()
		}
		h.enqueueLog(p, reqID, uuid.Nil, effCap, usedCand.ProviderSlug, http.StatusBadGateway, start, 0, 0, 0, 0, 0, 0, true, msg)
		httpx.WriteError(w, http.StatusBadGateway, "upstream_error", msg)
		return
	}
	defer resp.Body.Close()

	ttfbMS := int(time.Since(attemptStart).Milliseconds())
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		h.releaseRequestHold(reqID, hold.ID)
		httpx.WriteError(w, http.StatusBadGateway, "upstream_read_error", err.Error())
		return
	}

	var charge, cost int64
	if resp.StatusCode < 400 {
		actualCount := max(1, requestedCount)
		var parsed struct {
			Data []any `json:"data"`
		}
		if json.Unmarshal(respBytes, &parsed) == nil && len(parsed.Data) > 0 {
			actualCount = len(parsed.Data)
		}
		charge = int64(actualCount) * effCap.UnitPriceNanoUSD
		cost = int64(actualCount) * effCap.ProcurementNanoUSD
	}

	actual, undercollected, settleErr := h.settleCharge(reqID, uuid.Nil, hold.ID, effCap, protocol.Usage{}, charge, cost)
	var errMsg string
	if settleErr != nil {
		errMsg = settleErr.Error()
	} else if undercollected > 0 {
		errMsg = fmt.Sprintf("charge capped at %d of %d nano-USD (undercollected %d)", actual, charge, undercollected)
	}
	h.enqueueLog(p, reqID, uuid.Nil, effCap, usedCand.ProviderSlug, resp.StatusCode, start, ttfbMS, 0, 0, actual, undercollected, cost, effCap.ProcurementNanoUSD > 0, errMsg)
	if settleErr != nil {
		writeGatewayResultError(w, settleErr)
		return
	}
	setChargeHeaders(w, actual, undercollected)

	w.Header().Set("X-Request-Id", reqID)
	w.Header().Set("X-SoloAPI-Provider", usedCand.ProviderSlug)
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	} else {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBytes)
}

func (h *Handler) handleAudioSpeech(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	start := time.Now()
	reqID := requestIDFromRequest(r)

	rawBody, ok := h.readBoundedRequestBody(w, r, 8<<20)
	if !ok {
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	modelSlug, _ := payload["model"].(string)
	modelSlug = strings.TrimSpace(modelSlug)
	if modelSlug == "" {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "model is required")
		return
	}
	inputText, _ := payload["input"].(string)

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

	reserveAmt := target.Capability.UnitPriceNanoUSD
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
		PinnedPricing:  &pinned,
		RejectExisting: true,
	})
	if err != nil {
		if !writeReserveBudgetError(w, err) {
			httpx.WriteError(w, http.StatusInternalServerError, "reserve_failed", err.Error())
		}
		return
	}
	effCap := applyPinnedPricing(target.Capability, hold.PinnedPricing)
	stopLease := h.ledger.KeepRequestHoldAlive(r.Context(), hold.ID)
	defer stopLease()

	resp, usedCand, attemptStart, lastErr := h.dispatchMediaUpstream(r.Context(), reqID, target, modelSlug, "/v1/audio/speech", func(upModel string) ([]byte, string, error) {
		cloned := cloneJSONMap(payload)
		cloned["model"] = upModel
		b, err := json.Marshal(cloned)
		return b, "application/json", err
	})
	if resp == nil {
		h.releaseRequestHold(reqID, hold.ID)
		msg := "all upstream providers failed"
		if lastErr != nil {
			msg = lastErr.Error()
		}
		h.enqueueLog(p, reqID, uuid.Nil, effCap, usedCand.ProviderSlug, http.StatusBadGateway, start, 0, 0, 0, 0, 0, 0, true, msg)
		httpx.WriteError(w, http.StatusBadGateway, "upstream_error", msg)
		return
	}
	defer resp.Body.Close()

	ttfbMS := int(time.Since(attemptStart).Milliseconds())
	audioBytes, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		h.releaseRequestHold(reqID, hold.ID)
		httpx.WriteError(w, http.StatusBadGateway, "upstream_read_error", err.Error())
		return
	}

	var charge, cost int64
	if resp.StatusCode < 400 {
		respFormat, _ := payload["response_format"].(string)
		durationSec := AudioDurationSeconds(audioBytes, resp.Header.Get("Content-Type"), "speech."+respFormat)
		if durationSec <= 0 {
			durationSec = max(1.0, float64(len(inputText))/15.0)
		}
		charge = calculateDurationNanoUSD(effCap.PricingUnit, effCap.UnitPriceNanoUSD, durationSec)
		cost = calculateDurationNanoUSD(effCap.PricingUnit, effCap.ProcurementNanoUSD, durationSec)
	}

	actual, undercollected, settleErr := h.settleCharge(reqID, uuid.Nil, hold.ID, effCap, protocol.Usage{}, charge, cost)
	var errMsg string
	if settleErr != nil {
		errMsg = settleErr.Error()
	} else if undercollected > 0 {
		errMsg = fmt.Sprintf("charge capped at %d of %d nano-USD (undercollected %d)", actual, charge, undercollected)
	}
	h.enqueueLog(p, reqID, uuid.Nil, effCap, usedCand.ProviderSlug, resp.StatusCode, start, ttfbMS, 0, 0, actual, undercollected, cost, effCap.ProcurementNanoUSD > 0, errMsg)
	if settleErr != nil {
		writeGatewayResultError(w, settleErr)
		return
	}
	setChargeHeaders(w, actual, undercollected)

	w.Header().Set("X-Request-Id", reqID)
	w.Header().Set("X-SoloAPI-Provider", usedCand.ProviderSlug)
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	} else {
		w.Header().Set("Content-Type", "audio/mpeg")
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(audioBytes)
}

func (h *Handler) handleAudioTranscriptions(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	start := time.Now()
	reqID := requestIDFromRequest(r)

	rawBody, ok := h.readBoundedRequestBody(w, r, h.effectiveMaxUploadBytes())
	if !ok {
		return
	}
	mediaType, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if !strings.HasPrefix(mediaType, "multipart/") || params["boundary"] == "" {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "multipart/form-data required")
		return
	}
	mr := multipart.NewReader(bytes.NewReader(rawBody), params["boundary"])
	form, err := mr.ReadForm(h.effectiveMaxUploadBytes())
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid multipart form data: "+err.Error())
		return
	}
	defer form.RemoveAll()

	modelSlug := firstFormVal(form.Value["model"])
	if modelSlug == "" {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "model is required")
		return
	}

	var detectedDuration float64
	if files := form.File["file"]; len(files) > 0 {
		fh := files[0]
		if f, err := fh.Open(); err == nil {
			fileBytes, _ := io.ReadAll(io.LimitReader(f, h.effectiveMaxUploadBytes()))
			_ = f.Close()
			detectedDuration = AudioDurationSeconds(fileBytes, fh.Header.Get("Content-Type"), fh.Filename)
		}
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

	reserveAmt := target.Capability.UnitPriceNanoUSD
	if detectedDuration > 0 {
		reserveAmt = calculateDurationNanoUSD(target.Capability.PricingUnit, target.Capability.UnitPriceNanoUSD, detectedDuration)
	}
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
		PinnedPricing:  &pinned,
		RejectExisting: true,
	})
	if err != nil {
		if !writeReserveBudgetError(w, err) {
			httpx.WriteError(w, http.StatusInternalServerError, "reserve_failed", err.Error())
		}
		return
	}
	effCap := applyPinnedPricing(target.Capability, hold.PinnedPricing)
	stopLease := h.ledger.KeepRequestHoldAlive(r.Context(), hold.ID)
	defer stopLease()

	resp, usedCand, attemptStart, lastErr := h.dispatchMediaUpstream(r.Context(), reqID, target, modelSlug, "/v1/audio/transcriptions", func(upModel string) ([]byte, string, error) {
		return encodeMultipartWithModel(form, upModel)
	})
	if resp == nil {
		h.releaseRequestHold(reqID, hold.ID)
		msg := "all upstream providers failed"
		if lastErr != nil {
			msg = lastErr.Error()
		}
		h.enqueueLog(p, reqID, uuid.Nil, effCap, usedCand.ProviderSlug, http.StatusBadGateway, start, 0, 0, 0, 0, 0, 0, true, msg)
		httpx.WriteError(w, http.StatusBadGateway, "upstream_error", msg)
		return
	}
	defer resp.Body.Close()

	ttfbMS := int(time.Since(attemptStart).Milliseconds())
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		h.releaseRequestHold(reqID, hold.ID)
		httpx.WriteError(w, http.StatusBadGateway, "upstream_read_error", err.Error())
		return
	}

	var charge, cost int64
	if resp.StatusCode < 400 {
		durationSec := detectedDuration
		var parsed struct {
			Duration float64 `json:"duration"`
		}
		if json.Unmarshal(respBytes, &parsed) == nil && parsed.Duration > 0 {
			durationSec = parsed.Duration
		}
		if durationSec <= 0 {
			durationSec = 1.0
		}
		charge = calculateDurationNanoUSD(effCap.PricingUnit, effCap.UnitPriceNanoUSD, durationSec)
		cost = calculateDurationNanoUSD(effCap.PricingUnit, effCap.ProcurementNanoUSD, durationSec)
	}

	actual, undercollected, settleErr := h.settleCharge(reqID, uuid.Nil, hold.ID, effCap, protocol.Usage{}, charge, cost)
	var errMsg string
	if settleErr != nil {
		errMsg = settleErr.Error()
	} else if undercollected > 0 {
		errMsg = fmt.Sprintf("charge capped at %d of %d nano-USD (undercollected %d)", actual, charge, undercollected)
	}
	h.enqueueLog(p, reqID, uuid.Nil, effCap, usedCand.ProviderSlug, resp.StatusCode, start, ttfbMS, 0, 0, actual, undercollected, cost, effCap.ProcurementNanoUSD > 0, errMsg)
	if settleErr != nil {
		writeGatewayResultError(w, settleErr)
		return
	}
	setChargeHeaders(w, actual, undercollected)

	w.Header().Set("X-Request-Id", reqID)
	w.Header().Set("X-SoloAPI-Provider", usedCand.ProviderSlug)
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	} else {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBytes)
}

func (h *Handler) dispatchMediaUpstream(
	ctx context.Context,
	reqID string,
	target capability.ResolvedTarget,
	modelSlug, defaultPath string,
	buildBody func(upModel string) ([]byte, string, error),
) (*http.Response, capability.RouteCandidate, time.Time, error) {
	ordered := OrderCandidates(target.Candidates, target.Capability.RoutingStrategy, protocol.ProtocolOpenAIChat, h.metrics, h.negCache)
	var (
		usedCand     capability.RouteCandidate
		attemptStart time.Time
		lastErr      error
	)
	for _, cand := range ordered {
		upModel := cand.UpstreamModel
		if upModel == "" {
			upModel = modelSlug
		}
		bodyBytes, contentType, err := buildBody(upModel)
		if err != nil {
			lastErr = err
			continue
		}
		targetURL := resolveMediaURL(cand.BaseURL, cand.UpstreamPath, defaultPath)
		attemptStart = time.Now()
		upResp, doErr := h.store.WithModelCredentials(ctx, cand.RouteCandidate, func(apiKey string) (*http.Response, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(bodyBytes))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", contentType)
			req.Header.Set("X-Request-Id", reqID)
			if apiKey != "" {
				req.Header.Set("Authorization", "Bearer "+apiKey)
			}
			return h.client.Do(req)
		})
		if doErr != nil {
			lastErr = doErr
			h.metrics.Record(cand.RouteID, int(time.Since(attemptStart).Milliseconds()), true)
			if ctx.Err() == nil {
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
		usedCand = cand.RouteCandidate
		h.metrics.Record(cand.RouteID, int(time.Since(attemptStart).Milliseconds()), upResp.StatusCode >= 400)
		return upResp, usedCand, attemptStart, nil
	}
	return nil, usedCand, attemptStart, lastErr
}

func resolveMediaURL(baseURL, upstreamPath, defaultV1Path string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if up := strings.TrimSpace(upstreamPath); up != "" {
		return base + ensureLeadingSlash(up)
	}
	if strings.HasSuffix(base, "/v1") && strings.HasPrefix(defaultV1Path, "/v1/") {
		return base + strings.TrimPrefix(defaultV1Path, "/v1")
	}
	return base + defaultV1Path
}

func encodeMultipartWithModel(form *multipart.Form, upstreamModel string) ([]byte, string, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	wroteModel := false
	for k, vals := range form.Value {
		if k == "model" {
			if err := mw.WriteField("model", upstreamModel); err != nil {
				return nil, "", err
			}
			wroteModel = true
			continue
		}
		for _, v := range vals {
			if err := mw.WriteField(k, v); err != nil {
				return nil, "", err
			}
		}
	}
	if !wroteModel {
		if err := mw.WriteField("model", upstreamModel); err != nil {
			return nil, "", err
		}
	}
	for field, files := range form.File {
		for _, fh := range files {
			hdr := make(textproto.MIMEHeader)
			hdr.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, escapeQuotes(field), escapeQuotes(fh.Filename)))
			ct := fh.Header.Get("Content-Type")
			if ct == "" {
				ct = "application/octet-stream"
			}
			hdr.Set("Content-Type", ct)
			pw, err := mw.CreatePart(hdr)
			if err != nil {
				return nil, "", err
			}
			f, err := fh.Open()
			if err != nil {
				return nil, "", err
			}
			_, copyErr := io.Copy(pw, f)
			_ = f.Close()
			if copyErr != nil {
				return nil, "", copyErr
			}
		}
	}
	if err := mw.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), mw.FormDataContentType(), nil
}

func escapeQuotes(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
}

func calculateDurationNanoUSD(pricingUnit string, unitPriceNano int64, seconds float64) int64 {
	if unitPriceNano <= 0 || seconds <= 0 {
		return 0
	}
	switch pricingUnit {
	case "minute":
		return int64(math.Round((seconds / 60.0) * float64(unitPriceNano)))
	case "second":
		units := int64(math.Ceil(seconds))
		if units < 1 {
			units = 1
		}
		return units * unitPriceNano
	default:
		return unitPriceNano
	}
}

func firstFormVal(vals []string) string {
	if len(vals) == 0 {
		return ""
	}
	return strings.TrimSpace(vals[0])
}

func parsePositiveInt(raw any, fallback int) int {
	switch v := raw.(type) {
	case float64:
		if int(v) > 0 {
			return int(v)
		}
	case int:
		if v > 0 {
			return v
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}

func cloneJSONMap(src map[string]any) map[string]any {
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}
