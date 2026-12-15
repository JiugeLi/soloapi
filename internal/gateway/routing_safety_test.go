package gateway_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/gateway"
	"github.com/JiugeLi/soloapi/internal/gateway/protocol"
)

func TestInputTokenHardLimit(t *testing.T) {
	env, _ := setupMediaGatewayEnv(t)
	ctx := context.Background()

	if got := gateway.EffectiveInputTokenLimit(500_000); got != gateway.MaxInputTokens {
		t.Fatalf("expected EffectiveInputTokenLimit to clamp to %d, got %d", gateway.MaxInputTokens, got)
	}

	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	defer upstream.Close()

	provID := createProvider(t, env, "lim-prov", "openai", upstream.URL, "sk-lim")
	capID := createCapability(t, env, map[string]any{
		"kind": "model", "slug": "lim-model", "name": "Limited Model",
		"input_price_nano_usd": 1_000_000_000, "output_price_nano_usd": 1_000_000_000,
	})
	createRoute(t, env, capID, provID, "lim-up", "/v1/chat/completions", 10)

	// Set workspace max_input_tokens = 120
	patchWS := reqJSON(t, env.handler, http.MethodPatch, "/api/v1/workspaces/"+env.wsID.String(), env.sessToken, nil, map[string]any{
		"solomux_config": map[string]any{
			"max_input_tokens": 120,
		},
	})
	if patchWS.Code != http.StatusOK {
		t.Fatalf("patch workspace config: %d %s", patchWS.Code, patchWS.Body.String())
	}

	// Huge text > 120 tokens -> 400 input_token_limit_exceeded with 0 upstream calls and 0 charge
	oversized := strings.Repeat("token ", 300)
	rec := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"model":    "lim-model",
		"messages": []map[string]any{{"role": "user", "content": oversized}},
	})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "input_token_limit_exceeded") {
		t.Fatalf("expected 400 input_token_limit_exceeded, got %d %s", rec.Code, rec.Body.String())
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("expected 0 upstream hits on limit rejection, got %d", upstreamHits.Load())
	}
	w, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if w.BalanceNanoUSD != 10*billing.NanoUSDPerUSD || w.ReservedNanoUSD != 0 {
		t.Fatalf("expected zero debit on limit rejection, got %+v", w)
	}
}

func TestContextCompactionPreservesToolPairsAndFallsBack(t *testing.T) {
	// 1. Unit tests on PlanCompaction across Chat, Anthropic, and Responses shapes
	chatMsgs := []any{
		map[string]any{"role": "system", "content": "Be helpful."},
		map[string]any{"role": "user", "content": "Task 1"},
		map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c1"}}},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "tool out"},
		map[string]any{"role": "user", "content": "Follow up"},
		map[string]any{"role": "assistant", "content": "Done"},
	}
	plan := gateway.PlanCompaction(chatMsgs, gateway.ShapeChat, 2)
	if plan == nil || plan.HeadEnd != 1 || plan.Cut != 4 {
		t.Fatalf("expected chat plan cut at user turn index 4, got %+v", plan)
	}
	rebuilt := gateway.ApplyCompaction(map[string]any{"messages": chatMsgs, "tools": []any{map[string]any{"name": "t"}}}, gateway.ShapeChat, plan, "summary text")
	outMsgs := rebuilt["messages"].([]any)
	// System + summary note + user("Follow up") + assistant("Done") -> first retained msg is NOT role=tool
	if len(outMsgs) != 4 || outMsgs[0].(map[string]any)["role"] != "system" || outMsgs[2].(map[string]any)["role"] != "user" {
		t.Fatalf("unexpected rebuilt chat messages: %+v", outMsgs)
	}
	if _, hasTools := rebuilt["tools"]; !hasTools {
		t.Fatalf("expected tools preserved after compaction")
	}

	// Responses shape: reasoning item precedes function_call -> cut must not start on function_call_output or orphan reasoning
	respItems := []any{
		map[string]any{"type": "message", "role": "system", "content": "Sys"},
		map[string]any{"type": "message", "role": "user", "content": "Initial task"},
		map[string]any{"type": "reasoning", "id": "r1"},
		map[string]any{"type": "function_call", "call_id": "fc1"},
		map[string]any{"type": "function_call_output", "call_id": "fc1", "output": "ok"},
		map[string]any{"type": "message", "role": "assistant", "content": "step2"},
		map[string]any{"type": "message", "role": "assistant", "content": "final"},
	}
	rPlan := gateway.PlanCompaction(respItems, gateway.ShapeResponses, 2)
	if rPlan == nil || rPlan.Cut != 5 || rPlan.Anchor != 1 {
		t.Fatalf("expected agent-loop anchor=1 cut=5 on Responses shape, got %+v", rPlan)
	}

	// 2. Integration test: live compaction with summarizer model + graceful fallback on summarizer 500
	env, _ := setupMediaGatewayEnv(t)
	var (
		mu              sync.Mutex
		failSummarizer  atomic.Bool
		seenChatPayload map[string]any
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		m, _ := body["model"].(string)
		if m == "sum-up" {
			if failSummarizer.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"Compacted checkpoint."}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`)
			return
		}
		mu.Lock()
		seenChatPayload = body
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"answer"}}],"usage":{"prompt_tokens":20,"completion_tokens":5}}`)
	}))
	defer upstream.Close()

	provID := createProvider(t, env, "cmp-prov", "openai", upstream.URL, "sk-cmp")
	sumCap := createCapability(t, env, map[string]any{"kind": "model", "slug": "sum-model", "name": "Summarizer"})
	createRoute(t, env, sumCap, provID, "sum-up", "/v1/chat/completions", 10)
	chatCap := createCapability(t, env, map[string]any{"kind": "model", "slug": "cmp-chat", "name": "Compacted Chat"})
	createRoute(t, env, chatCap, provID, "chat-up", "/v1/chat/completions", 10)

	if rec := reqJSON(t, env.handler, http.MethodPatch, "/api/v1/workspaces/"+env.wsID.String(), env.sessToken, nil, map[string]any{
		"solomux_config": map[string]any{
			"context_compaction": map[string]any{
				"enabled":              true,
				"threshold_tokens":     1000,
				"keep_recent_messages": 2,
				"summary_model":        "sum-model",
			},
		},
	}); rec.Code != http.StatusOK {
		t.Fatalf("patch ws compaction: %d %s", rec.Code, rec.Body.String())
	}

	// Send long multi-turn conversation (> 1000 tokens) triggering compaction
	reqBody := map[string]any{
		"model": "cmp-chat",
		"messages": []map[string]any{
			{"role": "system", "content": "Keep formatting strict."},
			{"role": "user", "content": strings.Repeat("old history detail ", 250)},
			{"role": "assistant", "content": strings.Repeat("old reply detail ", 250)},
			{"role": "user", "content": "Latest question?"},
		},
	}
	res1 := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, reqBody)
	if res1.Code != http.StatusOK {
		t.Fatalf("compacted request failed: %d %s", res1.Code, res1.Body.String())
	}
	mu.Lock()
	forwarded, _ := json.Marshal(seenChatPayload)
	mu.Unlock()
	if !strings.Contains(string(forwarded), "[SoloAPI context compaction]") || !strings.Contains(string(forwarded), "Compacted checkpoint.") {
		t.Fatalf("expected compacted summary note forwarded upstream, got: %s", string(forwarded))
	}

	// When summarizer returns 500 -> graceful fallback forwards original payload and still returns 200
	failSummarizer.Store(true)
	res2 := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, reqBody)
	if res2.Code != http.StatusOK {
		t.Fatalf("expected graceful fallback when summarizer fails, got %d %s", res2.Code, res2.Body.String())
	}
	mu.Lock()
	forwarded2, _ := json.Marshal(seenChatPayload)
	mu.Unlock()
	if strings.Contains(string(forwarded2), "[SoloAPI context compaction]") || !strings.Contains(string(forwarded2), "old history detail") {
		t.Fatalf("expected original uncompacted body on fallback, got: %s", string(forwarded2))
	}
}

func TestUsageAnomalyCappingAndAudit(t *testing.T) {
	env, _ := setupMediaGatewayEnv(t)
	ctx := context.Background()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(raw), "previous_response_id") {
			_, _ = io.WriteString(w, `{"id":"resp_anom","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}],"usage":{"input_tokens":200000,"output_tokens":10}}`)
			return
		}
		// Inflated 200,000 prompt tokens!
		_, _ = io.WriteString(w, `{"id":"chatcmpl-anom","object":"chat.completion","choices":[{"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":200000,"completion_tokens":10,"prompt_tokens_details":{"cached_tokens":100000}}}`)
	}))
	defer upstream.Close()

	provID := createProvider(t, env, "anom-prov", "openai", upstream.URL, "sk-anom")
	capID := createCapability(t, env, map[string]any{
		"kind":                  "model",
		"slug":                  "anom-model",
		"name":                  "Anomaly Model",
		"input_price_nano_usd":  1_000_000_000, // $1 / 1M input
		"output_price_nano_usd": 1_000_000_000, // $1 / 1M output
	})
	createRoute(t, env, capID, provID, "anom-up", "/v1/chat/completions", 10)

	// 1. Plain request with bodyCoversInput=true -> 200,000 capped!
	rec1 := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"model":    "anom-model",
		"messages": []map[string]any{{"role": "user", "content": "hello"}},
	})
	if rec1.Code != http.StatusOK {
		t.Fatalf("anomaly request 1: %d %s", rec1.Code, rec1.Body.String())
	}
	w1, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	spent1 := 10*billing.NanoUSDPerUSD - w1.BalanceNanoUSD
	// 200k uncapped would cost > 100,000,000 nano-USD; capped (~36 input + 10 output) = 46,000 nano-USD
	if spent1 <= 0 || spent1 >= 200_000 {
		t.Fatalf("expected anomalous usage capped below 200000 nano-USD, spent %d", spent1)
	}

	// 2. Request with previous_response_id (server-side state -> bodyCoversInput=false) -> NOT capped!
	rec2 := reqJSON(t, env.handler, http.MethodPost, "/v1/responses", env.apiKey, nil, map[string]any{
		"model":                "anom-model",
		"previous_response_id": "resp_prev_123",
		"input":                "continue",
	})
	if rec2.Code != http.StatusOK {
		t.Fatalf("responses with previous_response_id: %d %s", rec2.Code, rec2.Body.String())
	}
	w2, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	spent2 := w1.BalanceNanoUSD - w2.BalanceNanoUSD
	// 200,000*1e9/1e6 + 10*1e9/1e6 = 200_010_000 nano-USD (since Responses API uses input_tokens_details or uncached 200k -> wait: protocol translates prompt_tokens -> check value >= 100_000_000)
	if spent2 < 100_000_000 {
		t.Fatalf("expected previous_response_id request NOT to cap upstream usage, spent %d", spent2)
	}

	logCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	env.logger.Close(logCtx)

	var anomalyStr *string
	if err := env.pool.QueryRow(ctx, `
		SELECT usage_anomaly::text FROM request_logs WHERE capability_slug = 'anom-model' ORDER BY created_at ASC LIMIT 1
	`).Scan(&anomalyStr); err != nil || anomalyStr == nil {
		t.Fatalf("expected usage_anomaly audit JSON in request_logs, got %v err=%v", anomalyStr, err)
	}
	var anom gateway.UsageAnomaly
	if err := json.Unmarshal([]byte(*anomalyStr), &anom); err != nil || anom.ProviderInputTokens != 200000 || anom.AdmittedInputTokens <= 0 {
		t.Fatalf("unexpected usage_anomaly payload: %s err=%v", *anomalyStr, err)
	}
}

func TestNamedRoutingProfiles(t *testing.T) {
	env, _ := setupMediaGatewayEnv(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": body["model"]}}},
			"usage":   map[string]any{"prompt_tokens": 5, "completion_tokens": 2},
		})
	}))
	defer upstream.Close()

	provID := createProvider(t, env, "prof-prov", "openai", upstream.URL, "sk-prof")
	capFast := createCapability(t, env, map[string]any{"kind": "model", "slug": "m-fast", "name": "Fast", "solo_auto_tiers": []int{0, 1}})
	createRoute(t, env, capFast, provID, "m-fast-up", "/v1/chat/completions", 10)
	capStrong := createCapability(t, env, map[string]any{"kind": "model", "slug": "m-strong", "name": "Strong", "solo_auto_tiers": []int{2, 3}})
	createRoute(t, env, capStrong, provID, "m-strong-up", "/v1/chat/completions", 10)

	if rec := reqJSON(t, env.handler, http.MethodPatch, "/api/v1/workspaces/"+env.wsID.String(), env.sessToken, nil, map[string]any{
		"solomux_config": map[string]any{
			"routing_profiles": map[string]any{
				"economy": map[string]any{
					"tier_models": map[string]string{"0": "m-fast", "1": "m-fast", "2": "m-fast", "3": "m-fast"},
				},
				"coding": map[string]any{
					"allowed_models": []string{"m-strong"},
					"min_tier":       2,
				},
			},
		},
	}); rec.Code != http.StatusOK {
		t.Fatalf("patch profiles: %d %s", rec.Code, rec.Body.String())
	}

	// 1. Complex prompt with solo-auto-economy still picks m-fast per profile!
	rEcon := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"model":    "solo-auto-economy",
		"messages": []map[string]any{{"role": "user", "content": "Refactor distributed postgresql kubernetes architecture ```go func main()```"}},
	})
	if rEcon.Code != http.StatusOK || rEcon.Header().Get("X-SoloAPI-Route-Model") != "m-fast" {
		t.Fatalf("expected solo-auto-economy -> m-fast, got %d model=%s %s", rEcon.Code, rEcon.Header().Get("X-SoloAPI-Route-Model"), rEcon.Body.String())
	}

	// 2. Simple prompt with solo-auto-coding picks m-strong per allowed_models + min_tier!
	rCod := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"model":    "solo-auto-coding",
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	})
	if rCod.Code != http.StatusOK || rCod.Header().Get("X-SoloAPI-Route-Model") != "m-strong" {
		t.Fatalf("expected solo-auto-coding -> m-strong, got %d model=%s %s", rCod.Code, rCod.Header().Get("X-SoloAPI-Route-Model"), rCod.Body.String())
	}

	// 3. Unknown & malformed profile -> 400 invalid_routing_profile (never silent fallback)
	for _, bad := range []string{"solo-auto-nonexistent", "solo-auto-bad space", "solo-auto-"} {
		badRec := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
			"model":    bad,
			"messages": []map[string]any{{"role": "user", "content": "hi"}},
		})
		if badRec.Code != http.StatusBadRequest || !strings.Contains(badRec.Body.String(), "invalid_routing_profile") {
			t.Fatalf("profile %q: expected 400 invalid_routing_profile, got %d %s", bad, badRec.Code, badRec.Body.String())
		}
	}
}

func TestSessionAffinityWeightedRR(t *testing.T) {
	env, _ := setupMediaGatewayEnv(t)

	var (
		mu            sync.Mutex
		seenSessionID string
	)
	upstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenSessionID = r.Header.Get("session_id")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"A"}}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`)
	}))
	defer upstreamA.Close()
	upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenSessionID = r.Header.Get("session_id")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"B"}}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`)
	}))
	defer upstreamB.Close()

	pA := createProvider(t, env, "aff-a", "openai", upstreamA.URL, "sk-a")
	pB := createProvider(t, env, "aff-b", "openai", upstreamB.URL, "sk-b")
	capID := createCapability(t, env, map[string]any{
		"kind": "model", "slug": "aff-model", "name": "Affinity Model",
		"routing_strategy": "weighted_rr",
	})
	createRoute(t, env, capID, pA, "aff-up", "/v1/chat/completions", 10)
	createRoute(t, env, capID, pB, "aff-up", "/v1/chat/completions", 10)

	var firstProvider, firstSess string
	for i := range 8 {
		rec := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, map[string]string{
			"X-Session-Id": "conv-cache-hit-42",
		}, map[string]any{
			"model":    "aff-model",
			"messages": []map[string]any{{"role": "user", "content": "turn"}}},
		)
		if rec.Code != http.StatusOK {
			t.Fatalf("turn %d failed: %d %s", i, rec.Code, rec.Body.String())
		}
		prov := rec.Header().Get("X-SoloAPI-Provider")
		mu.Lock()
		sid := seenSessionID
		mu.Unlock()
		if !strings.HasPrefix(sid, "soloapi-") || strings.Contains(sid, env.wsID.String()) || strings.Contains(sid, env.userID.String()) {
			t.Fatalf("session_id must be opaque without tenant UUIDs, got %q", sid)
		}
		if i == 0 {
			firstProvider = prov
			firstSess = sid
		} else if prov != firstProvider || sid != firstSess {
			t.Fatalf("turn %d broke affinity: got (%s, %s), want (%s, %s)", i, prov, sid, firstProvider, firstSess)
		}
	}
}

func TestStuckLoopEscalationAndSimulatorLiveParity(t *testing.T) {
	env, _ := setupMediaGatewayEnv(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"escalated answer"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`)
	}))
	defer upstream.Close()

	provID := createProvider(t, env, "esc-prov", "openai", upstream.URL, "sk-esc")
	capT1 := createCapability(t, env, map[string]any{"kind": "model", "slug": "m-t1", "name": "T1", "solo_auto_tiers": []int{0, 1}})
	createRoute(t, env, capT1, provID, "t1-up", "/v1/chat/completions", 10)
	capT2 := createCapability(t, env, map[string]any{"kind": "model", "slug": "m-t2", "name": "T2", "solo_auto_tiers": []int{2, 3}})
	createRoute(t, env, capT2, provID, "t2-up", "/v1/chat/completions", 10)

	// Simple user prompt + two recent tool failures -> base_tier=1 (medium or simple -> let's make 4 turns -> base_tier=1), stuck loop escalates +1 -> tier 2 -> m-t2!
	stuckMessages := []any{
		map[string]any{"role": "user", "content": "Check status"},
		map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "1", "function": map[string]any{"name": "run", "arguments": "{}"}}}},
		map[string]any{"role": "tool", "tool_call_id": "1", "content": "Error: command failed"},
		map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "2", "function": map[string]any{"name": "run", "arguments": "{}"}}}},
		map[string]any{"role": "tool", "tool_call_id": "2", "content": "Error: command failed again"},
	}

	simRec := reqJSON(t, env.handler, http.MethodPost, "/api/v1/router/simulate", env.sessToken, nil, map[string]any{
		"model":    "solo-auto",
		"messages": stuckMessages,
	})
	if simRec.Code != http.StatusOK {
		t.Fatalf("simulate: %d %s", simRec.Code, simRec.Body.String())
	}
	var sim struct {
		BaseTier      int    `json:"base_tier"`
		Tier          int    `json:"tier"`
		Escalated     bool   `json:"escalated"`
		StuckLoop     string `json:"stuck_loop"`
		Reason        string `json:"reason"`
		SelectedModel struct {
			Slug string `json:"slug"`
		} `json:"selected_model"`
	}
	_ = json.Unmarshal(simRec.Body.Bytes(), &sim)
	if !sim.Escalated || sim.Tier <= sim.BaseTier || sim.SelectedModel.Slug != "m-t2" {
		t.Fatalf("expected stuck-loop escalation to m-t2, got %+v", sim)
	}

	liveRec := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"model":    "solo-auto",
		"messages": stuckMessages,
	})
	if liveRec.Code != http.StatusOK {
		t.Fatalf("live dispatch: %d %s", liveRec.Code, liveRec.Body.String())
	}
	if liveRec.Header().Get("X-SoloAPI-Route-Model") != sim.SelectedModel.Slug || liveRec.Header().Get("X-SoloAPI-Auto-Reason") != sim.Reason {
		t.Fatalf("simulator/live mismatch: live=(%s, %s) sim=(%s, %s)",
			liveRec.Header().Get("X-SoloAPI-Route-Model"), liveRec.Header().Get("X-SoloAPI-Auto-Reason"),
			sim.SelectedModel.Slug, sim.Reason)
	}
}

func TestNoRetryAfterStreamStart(t *testing.T) {
	env, _ := setupMediaGatewayEnv(t)

	var primaryCalls, backupCalls atomic.Int32
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: {\"id\":\"1\",\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		if hj, ok := w.(http.Hijacker); ok {
			conn, _, err := hj.Hijack()
			if err == nil {
				_ = conn.Close()
			}
		}
	}))
	defer primary.Close()

	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backupCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"2\",\"choices\":[{\"delta\":{\"content\":\"backup\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer backup.Close()

	p1 := createProvider(t, env, "stream-p1", "openai", primary.URL, "sk-1")
	p2 := createProvider(t, env, "stream-p2", "openai", backup.URL, "sk-2")
	capID := createCapability(t, env, map[string]any{"kind": "model", "slug": "stream-model", "name": "Stream Model"})
	createRoute(t, env, capID, p1, "stream-up", "/v1/chat/completions", 1)
	createRoute(t, env, capID, p2, "stream-up", "/v1/chat/completions", 2)

	rec := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"model":    "stream-model",
		"stream":   true,
		"messages": []map[string]any{{"role": "user", "content": "stream"}},
	})
	_ = protocol.Usage{}
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "partial") {
		t.Fatalf("expected streamed partial output before disconnect, got %d %s", rec.Code, rec.Body.String())
	}
	if primaryCalls.Load() != 1 || backupCalls.Load() != 0 {
		t.Fatalf("must NEVER retry after stream start: primaryCalls=%d backupCalls=%d", primaryCalls.Load(), backupCalls.Load())
	}
}

func TestMixedInputRoutesWithoutLossOrDebitOnRejection(t *testing.T) {
	env, _ := setupMediaGatewayEnv(t)
	var lost atomic.Int32
	wrong := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { lost.Add(1); w.WriteHeader(500) }))
	defer wrong.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got map[string]any
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		expected := map[string]any{"model": "up", "reasoning_effort": "high", "messages": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "review"}, map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.test/i", "detail": "low"}}, map[string]any{"type": "file", "file": map[string]any{"file_id": "file-contract"}}}}}}
		if !reflect.DeepEqual(expected, got) {
			t.Errorf("upstream received %#v", got)
		}
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":1}}`)
	}))
	defer good.Close()
	capID := createCapability(t, env, map[string]any{"kind": "model", "slug": "mixed", "name": "Mixed", "routing_strategy": "priority", "unit_price_nano_usd": 100})
	badID := createProvider(t, env, "wrong", "anthropic", wrong.URL, "key")
	createRouteWithPricing(t, env, capID, badID, "up", "/v1/messages", "anthropic_messages", 0, 0, 1, 1)
	var payload map[string]any
	json.Unmarshal([]byte(`{"model":"mixed","reasoning":{"effort":"high"},"input":[{"role":"user","content":[{"type":"input_text","text":"review"},{"type":"input_image","image_url":"https://example.test/i","detail":"low"},{"type":"input_file","file_id":"file-contract"}]}]}`), &payload)
	wallet := func() billing.Wallet {
		w, err := env.ledger.GetWallet(context.Background(), env.wsID, env.appID, env.userID)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	before := wallet()
	rec := reqJSON(t, env.handler, "POST", "/v1/responses", env.apiKey, nil, payload)
	after := wallet()
	if rec.Code != 422 || !strings.Contains(rec.Body.String(), "unsupported_input") || before.BalanceNanoUSD != after.BalanceNanoUSD || before.ReservedNanoUSD != after.ReservedNanoUSD {
		t.Fatalf("rejection %d %s wallets %v %v", rec.Code, rec.Body.String(), before, after)
	}
	goodID := createProvider(t, env, "compatible", "openai", good.URL, "key")
	createRouteWithPricing(t, env, capID, goodID, "up", "/v1/chat/completions", "openai_chat", 0, 0, 2, 1)
	rec = reqJSON(t, env.handler, "POST", "/v1/responses", env.apiKey, nil, payload)
	if rec.Code != 200 || lost.Load() != 0 {
		t.Fatalf("route %d %s incompatible hits %d", rec.Code, rec.Body.String(), lost.Load())
	}
}

func TestModelRequestBodyLimit(t *testing.T) {
	env, gw := setupMediaGatewayEnv(t)
	gw.SetModelRequestMaxBytes(64)
	for _, path := range []string{"/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1/messages/count_tokens"} {
		rec := reqJSON(t, env.handler, http.MethodPost, path, env.apiKey, nil, map[string]any{"model": strings.Repeat("x", 80)})
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s returned %d: %s", path, rec.Code, rec.Body.String())
		}
	}
}
