package gateway_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWorkspaceDefaultModelBehavior(t *testing.T) {
	env, _ := setupMediaGatewayEnv(t)

	var lastUpstreamModel string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &req)
		lastUpstreamModel, _ = req["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-dm","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`)
	}))
	defer upstream.Close()

	provID := createProvider(t, env, "dm-prov", "openai", upstream.URL, "sk-dm")
	capID := createCapability(t, env, map[string]any{
		"kind":                  "model",
		"slug":                  "ws-default-model",
		"name":                  "Workspace Default Model",
		"solo_auto_tier":        1,
		"input_price_nano_usd":  1_000_000_000,
		"output_price_nano_usd": 1_000_000_000,
	})
	createRoute(t, env, capID, provID, "upstream-ws-default", "/v1/chat/completions", 10)

	// Without default_model configured, omitting model returns 400
	noModel := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	})
	if noModel.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when no model & no workspace default_model, got %d %s", noModel.Code, noModel.Body.String())
	}

	// Configure workspace default_model = "ws-default-model"
	patchWS := reqJSON(t, env.handler, http.MethodPatch, "/api/v1/workspaces/"+env.wsID.String(), env.sessToken, nil, map[string]any{
		"solomux_config": map[string]any{
			"default_model": "ws-default-model",
		},
	})
	if patchWS.Code != http.StatusOK {
		t.Fatalf("patch workspace default_model: %d %s", patchWS.Code, patchWS.Body.String())
	}

	// 1. Omitted model resolves to ws-default-model
	res1 := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"messages": []map[string]any{{"role": "user", "content": "hello"}},
	})
	if res1.Code != http.StatusOK || res1.Header().Get("X-SoloAPI-Resolved-Model") != "ws-default-model" || lastUpstreamModel != "upstream-ws-default" {
		t.Fatalf("expected resolved ws-default-model, got code=%d hdr=%q up=%q body=%s", res1.Code, res1.Header().Get("X-SoloAPI-Resolved-Model"), lastUpstreamModel, res1.Body.String())
	}

	// 2. Explicit "default" sentinel also resolves to workspace default_model ("solo-auto")
	patchWS2 := reqJSON(t, env.handler, http.MethodPatch, "/api/v1/workspaces/"+env.wsID.String(), env.sessToken, nil, map[string]any{
		"solomux_config": map[string]any{
			"default_model": "solo-auto",
		},
	})
	if patchWS2.Code != http.StatusOK {
		t.Fatalf("patch workspace solo-auto default: %d %s", patchWS2.Code, patchWS2.Body.String())
	}
	res2 := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"model":    "default",
		"messages": []map[string]any{{"role": "user", "content": "hello via auto"}},
	})
	if res2.Code != http.StatusOK || res2.Header().Get("X-SoloAPI-Resolved-Model") != "ws-default-model" || res2.Header().Get("X-SoloAPI-Auto-Reason") == "" {
		t.Fatalf("expected default->solo-auto->ws-default-model, got code=%d hdrs=%+v body=%s", res2.Code, res2.Header(), res2.Body.String())
	}
}
