package gateway_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JiugeLi/soloapi/internal/billing"
)

// A gateway request may carry Idempotency-Key, which pins its admission pricing.
// Reusing that key once the request hold exists must not dispatch another metered
// upstream call or report a charge that was never debited. A fresh key must still
// bill normally, and task creation keeps its idempotent retry.
func TestReusedRequestIdempotencyKeyIsRejectedWithoutSecondDispatch(t *testing.T) {
	env := setupGatewayEnv(t)
	ctx := context.Background()

	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-idem","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":500,"total_tokens":1500}}`)
	}))
	defer upstream.Close()

	provID := createProvider(t, env, "idem-prov", "openai", upstream.URL, "sk-idem")
	capID := createCapability(t, env, map[string]any{
		"kind":                  "model",
		"slug":                  "idem-model",
		"name":                  "Idempotency Model",
		"input_price_nano_usd":  1_000_000_000,
		"output_price_nano_usd": 2_000_000_000,
	})
	createRoute(t, env, capID, provID, "idem-up", "/v1/chat/completions", 10)

	body := map[string]any{
		"model":    "idem-model",
		"messages": []map[string]string{{"role": "user", "content": "hello"}},
	}
	headers := map[string]string{"Idempotency-Key": "retry-k1"}
	// 1000 input tokens at $1/M plus 500 output tokens at $2/M = 2_000_000 nano-USD.
	const wantCharge = "2000000"

	first := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, headers, body)
	if first.Code != http.StatusOK {
		t.Fatalf("first request: %d %s", first.Code, first.Body.String())
	}
	if got := first.Header().Get("X-SoloAPI-Charge-Nano-USD"); got != wantCharge {
		t.Fatalf("first charge header = %q, want %s", got, wantCharge)
	}
	if upstreamHits.Load() != 1 {
		t.Fatalf("first request upstream hits = %d, want 1", upstreamHits.Load())
	}

	// Replaying the same Idempotency-Key must be rejected before any upstream call.
	second := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, headers, body)
	if second.Code != http.StatusConflict || !strings.Contains(second.Body.String(), "idempotency_key_reused") {
		t.Fatalf("replayed key: got %d %s, want 409 idempotency_key_reused", second.Code, second.Body.String())
	}
	if got := second.Header().Get("X-SoloAPI-Charge-Nano-USD"); got != "" {
		t.Fatalf("rejected replay reported a charge header %q", got)
	}
	if upstreamHits.Load() != 1 {
		t.Fatalf("replayed key dispatched upstream %d times, want 1", upstreamHits.Load())
	}

	// A fresh key is a new metered request and settles exactly once.
	fresh := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, map[string]string{"Idempotency-Key": "retry-k2"}, body)
	if fresh.Code != http.StatusOK || fresh.Header().Get("X-SoloAPI-Charge-Nano-USD") != wantCharge {
		t.Fatalf("fresh key: got %d charge=%q %s", fresh.Code, fresh.Header().Get("X-SoloAPI-Charge-Nano-USD"), fresh.Body.String())
	}
	if upstreamHits.Load() != 2 {
		t.Fatalf("fresh key upstream hits = %d, want 2", upstreamHits.Load())
	}

	w, err := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if err != nil {
		t.Fatalf("get wallet: %v", err)
	}
	spent := 10*billing.NanoUSDPerUSD - w.BalanceNanoUSD
	if spent != 4_000_000 || w.ReservedNanoUSD != 0 {
		t.Fatalf("wallet after calls: spent=%d reserved=%d, want spent=4000000 reserved=0", spent, w.ReservedNanoUSD)
	}
	if err := env.ledger.ReconcileWallet(ctx, w.ID); err != nil {
		t.Fatalf("reconcile wallet: %v", err)
	}

	// Task creation keeps its idempotent retry: the same key returns the same task.
	taskReq := map[string]any{"budget_nano_usd": 5_000_000, "idempotency_key": "task-retry-1"}
	task1 := reqJSON(t, env.handler, http.MethodPost, "/v1/tasks", env.apiKey, nil, taskReq)
	task2 := reqJSON(t, env.handler, http.MethodPost, "/v1/tasks", env.apiKey, nil, taskReq)
	if task1.Code != http.StatusCreated || task2.Code != http.StatusCreated {
		t.Fatalf("task retry: first %d %s, second %d %s", task1.Code, task1.Body.String(), task2.Code, task2.Body.String())
	}
	var tb1, tb2 struct {
		TaskID string `json:"task_id"`
	}
	if err := json.Unmarshal(task1.Body.Bytes(), &tb1); err != nil {
		t.Fatalf("decode first task: %v", err)
	}
	if err := json.Unmarshal(task2.Body.Bytes(), &tb2); err != nil {
		t.Fatalf("decode second task: %v", err)
	}
	if tb1.TaskID == "" || tb1.TaskID != tb2.TaskID {
		t.Fatalf("task retry ids differ: first=%q second=%q", tb1.TaskID, tb2.TaskID)
	}

	logCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	env.logger.Close(logCtx)

	var loggedCalls int
	var loggedCharges int64
	if err := env.pool.QueryRow(ctx, `
		SELECT count(*), COALESCE(sum(charge_nano_usd),0)
		FROM request_logs
		WHERE workspace_id=$1 AND app_id=$2 AND user_id=$3 AND task_id=''`,
		env.wsID, env.appID, env.userID).Scan(&loggedCalls, &loggedCharges); err != nil {
		t.Fatalf("sum request log charges: %v", err)
	}
	if loggedCalls != 2 || loggedCharges != spent {
		t.Fatalf("request logs: %d billed calls totaling %d, want 2 calls totaling the wallet spend %d", loggedCalls, loggedCharges, spent)
	}
}

// A request covered by a request-quota grant is still a metered gateway request.
// Replaying its Idempotency-Key must not consume a second grant unit, fall back
// to the wallet for a second upstream call, or report a charge that never
// debited. A fresh key still consumes the next grant unit.
func TestReusedQuotaCoveredRequestIdempotencyKeyIsRejectedWithoutSecondDispatch(t *testing.T) {
	env := setupGatewayEnv(t)
	ctx := context.Background()

	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-quota-idem","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":500,"total_tokens":1500}}`)
	}))
	defer upstream.Close()

	provID := createProvider(t, env, "quota-idem-prov", "openai", upstream.URL, "sk-quota-idem")
	capID := createCapability(t, env, map[string]any{
		"kind":                  "model",
		"slug":                  "quota-idem-model",
		"name":                  "Quota Idempotency Model",
		"input_price_nano_usd":  1_000_000_000,
		"output_price_nano_usd": 2_000_000_000,
	})
	createRoute(t, env, capID, provID, "quota-idem-up", "/v1/chat/completions", 10)

	grantRec := reqJSON(t, env.handler, http.MethodPost, "/api/v1/billing/quota-grants", env.sessToken, nil, map[string]any{
		"name":        "Idempotency Quota 3",
		"limit_count": 3,
	})
	if grantRec.Code != http.StatusCreated {
		t.Fatalf("create quota grant: %d %s", grantRec.Code, grantRec.Body.String())
	}

	body := map[string]any{
		"model":    "quota-idem-model",
		"messages": []map[string]string{{"role": "user", "content": "hello"}},
	}

	first := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, map[string]string{"Idempotency-Key": "quota-retry-k1"}, body)
	if first.Code != http.StatusOK || first.Header().Get("X-SoloAPI-Billing-Source") != "quota" {
		t.Fatalf("first request: %d source=%q %s", first.Code, first.Header().Get("X-SoloAPI-Billing-Source"), first.Body.String())
	}
	if upstreamHits.Load() != 1 {
		t.Fatalf("first request upstream hits = %d, want 1", upstreamHits.Load())
	}

	// Replaying the settled quota-covered key must be rejected before reserving
	// another grant unit or falling back to a wallet hold and upstream dispatch.
	second := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, map[string]string{"Idempotency-Key": "quota-retry-k1"}, body)
	if second.Code != http.StatusConflict || !strings.Contains(second.Body.String(), "idempotency_key_reused") {
		t.Fatalf("replayed key: got %d %s, want 409 idempotency_key_reused", second.Code, second.Body.String())
	}
	if got := second.Header().Get("X-SoloAPI-Charge-Nano-USD"); got != "" {
		t.Fatalf("rejected replay reported a charge header %q", got)
	}
	if upstreamHits.Load() != 1 {
		t.Fatalf("replayed key dispatched upstream %d times, want 1", upstreamHits.Load())
	}

	var used, reserved, limit int
	if err := env.pool.QueryRow(ctx, `
		SELECT used_count, reserved_count, limit_count FROM quota_grants
		WHERE workspace_id=$1 AND app_id=$2 AND user_id=$3
	`, env.wsID, env.appID, env.userID).Scan(&used, &reserved, &limit); err != nil {
		t.Fatalf("query quota grant: %v", err)
	}
	if used != 1 || reserved != 0 || limit != 3 {
		t.Fatalf("quota grant after replay: used=%d reserved=%d limit=%d, want used=1 reserved=0 limit=3", used, reserved, limit)
	}
	w, err := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if err != nil {
		t.Fatalf("get wallet: %v", err)
	}
	if w.BalanceNanoUSD != 10*billing.NanoUSDPerUSD || w.ReservedNanoUSD != 0 {
		t.Fatalf("wallet after replay: balance=%d reserved=%d, want untouched 10 USD", w.BalanceNanoUSD, w.ReservedNanoUSD)
	}

	// A fresh key consumes the next grant unit rather than touching the wallet.
	fresh := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, map[string]string{"Idempotency-Key": "quota-retry-k2"}, body)
	if fresh.Code != http.StatusOK || fresh.Header().Get("X-SoloAPI-Billing-Source") != "quota" {
		t.Fatalf("fresh key: %d source=%q %s", fresh.Code, fresh.Header().Get("X-SoloAPI-Billing-Source"), fresh.Body.String())
	}
	if upstreamHits.Load() != 2 {
		t.Fatalf("fresh key upstream hits = %d, want 2", upstreamHits.Load())
	}
	if err := env.pool.QueryRow(ctx, `
		SELECT used_count, reserved_count FROM quota_grants
		WHERE workspace_id=$1 AND app_id=$2 AND user_id=$3
	`, env.wsID, env.appID, env.userID).Scan(&used, &reserved); err != nil {
		t.Fatalf("query quota grant after fresh call: %v", err)
	}
	if used != 2 || reserved != 0 {
		t.Fatalf("quota grant after fresh call: used=%d reserved=%d, want used=2 reserved=0", used, reserved)
	}
	w, err = env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if err != nil {
		t.Fatalf("get wallet after fresh call: %v", err)
	}
	if w.BalanceNanoUSD != 10*billing.NanoUSDPerUSD || w.ReservedNanoUSD != 0 {
		t.Fatalf("wallet after fresh call: balance=%d reserved=%d, want untouched 10 USD", w.BalanceNanoUSD, w.ReservedNanoUSD)
	}
	if err := env.ledger.ReconcileWallet(ctx, w.ID); err != nil {
		t.Fatalf("reconcile wallet: %v", err)
	}
}
