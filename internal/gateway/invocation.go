package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/capability"
	"github.com/JiugeLi/soloapi/internal/gateway/protocol"
	"github.com/JiugeLi/soloapi/internal/httpx"
	"github.com/google/uuid"
)

var nonBillableMCPMethods = map[string]bool{
	"initialize":                true,
	"notifications/initialized": true,
	"ping":                      true,
	"tools/list":                true,
	"resources/list":            true,
	"prompts/list":              true,
}

// Public invocations remain POST. Only workspace configuration selects the
// upstream method. Prepare once before reserving funds or trying providers.
type invocation struct {
	service  *capability.BoundService
	method   string
	body     []byte
	query    url.Values
	billable bool
}

func prepareInvocation(c capability.Capability, body []byte) (invocation, error) {
	call := invocation{method: http.MethodPost, body: body, billable: true}
	switch c.Kind {
	case "tool":
		method, err := c.ToolMethod()
		if err != nil {
			return call, err
		}
		var meta struct {
			Service *capability.BoundService `json:"provider_service"`
		}
		if len(c.Metadata) > 0 {
			if err := json.Unmarshal(c.Metadata, &meta); err != nil {
				return call, err
			}
		}
		call.service = meta.Service
		if svc := call.service; svc != nil {
			method = "POST"
			if svc.Method != "" {
				method = svc.Method
			}
			switch svc.Adapter {
			case "media", "async", "aliyun-tts", "mcp", "gemini", "tts":
				var obj map[string]json.RawMessage
				if json.Unmarshal(body, &obj) != nil || obj == nil {
					return call, errors.New("expected a JSON object")
				}
				if svc.Adapter == "media" || svc.Adapter == "async" || svc.Adapter == "aliyun-tts" {
					obj["model"], _ = json.Marshal(svc.Name)
					call.body, _ = json.Marshal(obj)
				}
			}
		}
		call.method = method
		if method == http.MethodGet {
			var params map[string]json.RawMessage
			if json.Unmarshal(body, &params) != nil || params == nil {
				return call, errors.New("GET tools require a JSON object")
			}
			call.query = make(url.Values)
			for k, v := range params {
				value := string(v)
				switch v[0] {
				case '"':
					if err := json.Unmarshal(v, &value); err != nil {
						return call, err
					}
				case '[', '{', 'n':
					return call, errors.New("GET parameters must be strings, numbers or booleans")
				}
				call.query.Set(k, value)
			}
			call.body = nil
		}
	case "mcp":
		var rpc struct {
			Version string `json:"jsonrpc"`
			Method  string `json:"method"`
		}
		if json.Unmarshal(body, &rpc) != nil || rpc.Version != "2.0" || strings.TrimSpace(rpc.Method) == "" {
			return call, errors.New("expected a JSON-RPC 2.0 method")
		}
		call.billable = !nonBillableMCPMethods[rpc.Method]
	case "agent":
		// Preserve the App-defined payload verbatim for the signed webhook.
		return call, nil
	default:
		return call, errors.New("unsupported capability kind")
	}
	return call, nil
}

func (call invocation) request(r *http.Request, kind string, cand capability.RouteCandidate, reqID string, secret []byte) (*http.Request, error) {
	target := cand.BaseURL + ensureLeadingSlash(cand.UpstreamPath)
	if svc := call.service; svc != nil {
		if svc.ProviderID != cand.ProviderID {
			return nil, errors.New("service provider mismatch")
		}
		target = cand.BaseURL
		if svc.Path != "" {
			base, err := url.Parse(cand.BaseURL)
			if err != nil || !strings.HasPrefix(svc.Path, "/") {
				return nil, errors.New("invalid service path")
			}
			target = base.Scheme + "://" + base.Host + svc.Path
		}
	}
	req, err := http.NewRequestWithContext(r.Context(), call.method, target, bytes.NewReader(call.body))
	if err != nil {
		return nil, errors.New("invalid upstream URL")
	}
	signed := call.body
	if call.method == http.MethodGet {
		q := req.URL.Query()
		for k, values := range call.query {
			if q.Has(k) {
				return nil, errors.New("reserved upstream parameter")
			}
			q[k] = values
		}
		req.URL.RawQuery = q.Encode()
		signed = []byte(req.URL.RawQuery)
	} else {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-SoloAPI-Request-Id", reqID)
	if key := cand.PrimaryAPIKey(); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if svc := call.service; svc != nil {
		switch svc.Adapter {
		case "gemini":
			req.Header.Del("Authorization")
			req.Header.Set("x-goog-api-key", cand.PrimaryAPIKey())
		case "async":
			req.Header.Set("X-DashScope-Async", "enable")
		case "ocr":
			req.Header.Set("Content-Type", r.Header.Get("Content-Type"))
		}
	}
	if kind == "mcp" {
		req.Header.Set("Accept", "application/json, text/event-stream")
		for _, header := range []string{"Mcp-Session-Id", "MCP-Protocol-Version"} {
			if value := r.Header.Get(header); value != "" {
				req.Header.Set(header, value)
			}
		}
	} else {
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		req.Header.Set("X-SoloAPI-Timestamp", ts)
		req.Header.Set("X-SoloAPI-Signature", signPayload(secret, ts, signed))
		if kind == "agent" && strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			req.Header.Set("Accept", "text/event-stream")
		}
	}
	return req, nil
}

type eventWriter struct{ w http.ResponseWriter }

func (e eventWriter) Write(p []byte) (int, error) {
	n, err := e.w.Write(p)
	if err == nil {
		_ = http.NewResponseController(e.w).Flush()
	}
	return n, err
}

func (h *Handler) dispatchCapability(w http.ResponseWriter, r *http.Request, p auth.Principal, target capability.ResolvedTarget, rawBody []byte) {
	start := time.Now()
	reqID := requestIDFromRequest(r)

	if !h.checkRateLimits(w, p, target) {
		return
	}

	call, err := prepareInvocation(target.Capability, rawBody)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if call.service != nil && call.service.Adapter == "ocr" {
		typ, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || typ != "multipart/form-data" || params["boundary"] == "" {
			httpx.WriteError(w, 400, "bad_request", "OCR requires multipart/form-data")
			return
		}
	}
	isBillable := call.billable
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
	client := h.client
	if call.service != nil {
		scoped := *h.client
		scoped.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &scoped
	}
	for _, cand := range target.Candidates {
		req, reqErr := call.request(r, target.Capability.Kind, cand, reqID, h.signingSecret)
		if reqErr != nil {
			lastErr = reqErr
			continue
		}
		var upResp *http.Response
		var doErr error
		if svc := call.service; svc != nil && svc.Adapter == "mcp" {
			upResp, doErr = capability.CallMCPTool(r.Context(), client, req.URL.String(), cand.PrimaryAPIKey(), svc.Name, call.body)
		} else {
			upResp, doErr = client.Do(req)
		}
		if doErr != nil {
			lastErr = errors.New("upstream request failed")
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
	var respBytes []byte
	ct := resp.Header.Get("Content-Type")
	stream := (effCap.Kind == "agent" || effCap.Kind == "mcp") && strings.EqualFold(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0]), "text/event-stream")
	w.Header().Set("X-Request-Id", reqID)
	if effCap.Kind == "mcp" && resp.Header.Get("Mcp-Session-Id") != "" {
		w.Header().Set("Mcp-Session-Id", resp.Header.Get("Mcp-Session-Id"))
	}
	if stream {
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Trailer", "X-SoloAPI-Charge-Nano-USD, X-SoloAPI-Undercollected-Nano-USD, X-SoloAPI-Stream-Error")
		w.WriteHeader(resp.StatusCode)
		_, err = io.Copy(eventWriter{w}, resp.Body)
	} else {
		respBytes, err = io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	}
	if err != nil && !stream {
		if hold.ID != uuid.Nil {
			h.releaseRequestHold(reqID, hold.ID)
		}
		httpx.WriteError(w, http.StatusBadGateway, "upstream_read_error", err.Error())
		return
	}

	if err != nil {
		w.Header().Set("X-SoloAPI-Stream-Error", "interrupted")
	}
	charge, undercollected, err := h.finalizeBillingAndLog(p, reqID, taskID, hold.ID, effCap, usedCand, protocol.Protocol(effCap.Kind), resp.StatusCode, start, ttfbMS, protocol.Usage{}, isBillable, err, nil)
	if err != nil {
		if stream {
			w.Header().Set("X-SoloAPI-Stream-Error", "settlement")
			return
		}
		writeGatewayResultError(w, err)
		return
	}
	setChargeHeaders(w, charge, undercollected)

	if stream {
		return
	}
	if ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBytes)
}
