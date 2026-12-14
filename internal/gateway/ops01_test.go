package gateway_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/JiugeLi/soloapi/internal/account"
	"github.com/JiugeLi/soloapi/internal/analytics"
	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/capability"
	"github.com/JiugeLi/soloapi/internal/gateway"
)

func TestAPIKeyLifecycleExpirationScopesRotationAndPricing(t *testing.T) {
	env, _ := setupMediaGatewayEnv(t)
	ctx := context.Background()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-ops1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":1000,"total_tokens":2000}}`)
	}))
	defer upstream.Close()

	provID := createProvider(t, env, "ops1-prov", "openai", upstream.URL, "sk-ops1")
	capAID := createCapability(t, env, map[string]any{
		"kind":                  "model",
		"slug":                  "model-a",
		"name":                  "Model A",
		"input_price_nano_usd":  1_000_000_000, // $1 / 1M -> 1000 tokens = 1_000_000 nano-USD
		"output_price_nano_usd": 1_000_000_000, // $1 / 1M -> 1000 tokens = 1_000_000 nano-USD
	})
	capBID := createCapability(t, env, map[string]any{
		"kind":                  "model",
		"slug":                  "model-b",
		"name":                  "Model B",
		"input_price_nano_usd":  1_000_000_000,
		"output_price_nano_usd": 1_000_000_000,
	})
	createRoute(t, env, capAID, provID, "up-a", "/v1/chat/completions", 10)
	createRoute(t, env, capBID, provID, "up-b", "/v1/chat/completions", 10)

	// 1. Past expires_at is rejected with 400
	past := time.Now().UTC().Add(-10 * time.Minute)
	badKeyRec := reqJSON(t, env.handler, http.MethodPost, "/api/v1/api-keys", env.sessToken, nil, map[string]any{
		"name":       "expired-on-create",
		"expires_at": past.Format(time.RFC3339),
	})
	if badKeyRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for past expires_at, got %d %s", badKeyRec.Code, badKeyRec.Body.String())
	}

	// 2. Create scoped API key allowing only model-a with future expires_at
	future := time.Now().UTC().Add(2 * time.Hour)
	createRec := reqJSON(t, env.handler, http.MethodPost, "/api/v1/api-keys", env.sessToken, nil, map[string]any{
		"name":                 "scoped-key",
		"allowed_models":       []string{"model-a"},
		"rpm_limit":            60,
		"daily_limit_nano_usd": 5 * billing.NanoUSDPerUSD,
		"expires_at":           future.Format(time.RFC3339),
	})
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create scoped key: %d %s", createRec.Code, createRec.Body.String())
	}
	var scopedKey struct {
		ID            string   `json:"id"`
		Key           string   `json:"key"`
		AllowedModels []string `json:"allowed_models"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &scopedKey); err != nil {
		t.Fatalf("decode created key: %v", err)
	}
	if len(scopedKey.AllowedModels) != 1 || scopedKey.AllowedModels[0] != "model-a" {
		t.Fatalf("expected allowed_models=[model-a], got %+v", scopedKey.AllowedModels)
	}

	// /v1/models only lists model-a for scopedKey
	modelsRec := reqJSON(t, env.handler, http.MethodGet, "/v1/models", scopedKey.Key, nil, nil)
	if modelsRec.Code != http.StatusOK || !strings.Contains(modelsRec.Body.String(), "model-a") || strings.Contains(modelsRec.Body.String(), "model-b") {
		t.Fatalf("expected /v1/models filtered to model-a, got %d %s", modelsRec.Code, modelsRec.Body.String())
	}

	// model-b is rejected with 403 model_not_allowed
	denyRec := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", scopedKey.Key, nil, map[string]any{
		"model":    "model-b",
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	})
	if denyRec.Code != http.StatusForbidden || !strings.Contains(denyRec.Body.String(), "model_not_allowed") {
		t.Fatalf("expected 403 model_not_allowed for model-b, got %d %s", denyRec.Code, denyRec.Body.String())
	}

	// model-a succeeds and charges 2_000_000 nano-USD (1000 in + 1000 out at $1/1M)
	beforeWallet, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	okRec := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", scopedKey.Key, nil, map[string]any{
		"model":    "model-a",
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	})
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for model-a, got %d %s", okRec.Code, okRec.Body.String())
	}
	afterFirst, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if delta := beforeWallet.BalanceNanoUSD - afterFirst.BalanceNanoUSD; delta != 2_000_000 {
		t.Fatalf("expected first charge 2_000_000 nano-USD, got %d", delta)
	}

	// 3. Edit capability price via HTTP -> immediate effect on next request
	patchCap := reqJSON(t, env.handler, http.MethodPatch, "/api/v1/capabilities/"+capAID, env.sessToken, nil, map[string]any{
		"input_price_nano_usd":  5_000_000_000,
		"output_price_nano_usd": 5_000_000_000,
	})
	if patchCap.Code != http.StatusOK {
		t.Fatalf("patch cap price: %d %s", patchCap.Code, patchCap.Body.String())
	}
	okRec2 := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", scopedKey.Key, nil, map[string]any{
		"model":    "model-a",
		"messages": []map[string]any{{"role": "user", "content": "hi again"}},
	})
	if okRec2.Code != http.StatusOK {
		t.Fatalf("expected 200 after cap price update, got %d %s", okRec2.Code, okRec2.Body.String())
	}
	afterSecond, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if delta := afterFirst.BalanceNanoUSD - afterSecond.BalanceNanoUSD; delta != 10_000_000 {
		t.Fatalf("expected second charge 10_000_000 nano-USD after cap price edit, got %d", delta)
	}

	// 4. Set app price_override via HTTP -> immediate effect on next request
	overrideRec := reqJSON(t, env.handler, http.MethodPut, "/api/v1/apps/"+env.appID.String()+"/capabilities/"+capAID, env.sessToken, nil, map[string]any{
		"is_allowed": true,
		"price_override": map[string]any{
			"input_price_nano_usd":  2_000_000_000,
			"output_price_nano_usd": 3_000_000_000,
		},
	})
	if overrideRec.Code != http.StatusOK {
		t.Fatalf("set app price_override: %d %s", overrideRec.Code, overrideRec.Body.String())
	}
	okRec3 := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", scopedKey.Key, nil, map[string]any{
		"model":    "model-a",
		"messages": []map[string]any{{"role": "user", "content": "override check"}},
	})
	if okRec3.Code != http.StatusOK {
		t.Fatalf("expected 200 after app override, got %d %s", okRec3.Code, okRec3.Body.String())
	}
	afterThird, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if delta := afterSecond.BalanceNanoUSD - afterThird.BalanceNanoUSD; delta != 5_000_000 {
		t.Fatalf("expected third charge 5_000_000 nano-USD from app price_override, got %d", delta)
	}

	// 5. Patch API key: deactivate -> 401; reactivate + expand allowed_models -> model-b 200
	deactivateRec := reqJSON(t, env.handler, http.MethodPatch, "/api/v1/api-keys/"+scopedKey.ID, env.sessToken, nil, map[string]any{
		"is_active": false,
	})
	if deactivateRec.Code != http.StatusOK {
		t.Fatalf("deactivate key: %d %s", deactivateRec.Code, deactivateRec.Body.String())
	}
	inactiveCall := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", scopedKey.Key, nil, map[string]any{
		"model":    "model-a",
		"messages": []map[string]any{{"role": "user", "content": "blocked"}},
	})
	if inactiveCall.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for inactive key, got %d %s", inactiveCall.Code, inactiveCall.Body.String())
	}

	reactivateRec := reqJSON(t, env.handler, http.MethodPatch, "/api/v1/api-keys/"+scopedKey.ID, env.sessToken, nil, map[string]any{
		"is_active":      true,
		"allowed_models": []string{"model-a", "model-b"},
	})
	if reactivateRec.Code != http.StatusOK {
		t.Fatalf("reactivate key: %d %s", reactivateRec.Code, reactivateRec.Body.String())
	}
	modelBCall := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", scopedKey.Key, nil, map[string]any{
		"model":    "model-b",
		"messages": []map[string]any{{"role": "user", "content": "now allowed"}},
	})
	if modelBCall.Code != http.StatusOK {
		t.Fatalf("expected 200 for model-b after scope update, got %d %s", modelBCall.Code, modelBCall.Body.String())
	}

	// 6. Rotate key: old key immediately 401, new key inherits scopes and returns 200
	rotRec := reqJSON(t, env.handler, http.MethodPost, "/api/v1/api-keys/"+scopedKey.ID+"/rotate", env.sessToken, nil, nil)
	if rotRec.Code != http.StatusCreated {
		t.Fatalf("rotate key: %d %s", rotRec.Code, rotRec.Body.String())
	}
	var rotated struct {
		ID            string   `json:"id"`
		ReplacedKeyID string   `json:"replaced_key_id"`
		Key           string   `json:"key"`
		AllowedModels []string `json:"allowed_models"`
	}
	if err := json.Unmarshal(rotRec.Body.Bytes(), &rotated); err != nil {
		t.Fatalf("decode rotated key: %v", err)
	}
	if rotated.ReplacedKeyID != scopedKey.ID || rotated.Key == scopedKey.Key || len(rotated.AllowedModels) != 2 {
		t.Fatalf("unexpected rotated key payload: %+v", rotated)
	}
	oldAfterRot := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", scopedKey.Key, nil, map[string]any{
		"model":    "model-a",
		"messages": []map[string]any{{"role": "user", "content": "old key"}},
	})
	if oldAfterRot.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for rotated-out old key, got %d", oldAfterRot.Code)
	}
	newAfterRot := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", rotated.Key, nil, map[string]any{
		"model":    "model-b",
		"messages": []map[string]any{{"role": "user", "content": "new key"}},
	})
	if newAfterRot.Code != http.StatusOK {
		t.Fatalf("expected 200 for rotated new key, got %d %s", newAfterRot.Code, newAfterRot.Body.String())
	}

	// 7. Expiration enforcement: push expires_at into the past -> 401
	if _, err := env.pool.Exec(ctx, `UPDATE api_keys SET expires_at = NOW() - INTERVAL '1 minute' WHERE id = $1`, rotated.ID); err != nil {
		t.Fatalf("expire key in db: %v", err)
	}
	expiredCall := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", rotated.Key, nil, map[string]any{
		"model":    "model-a",
		"messages": []map[string]any{{"role": "user", "content": "expired"}},
	})
	if expiredCall.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for expired key, got %d %s", expiredCall.Code, expiredCall.Body.String())
	}
}

func TestMultiInstanceRevocationAndDisablement(t *testing.T) {
	env, _ := setupMediaGatewayEnv(t)
	ctx := context.Background()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-mi","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":10,"total_tokens":20}}`)
	}))
	defer upstream.Close()

	provID := createProvider(t, env, "mi-prov", "openai", upstream.URL, "sk-mi")
	capID := createCapability(t, env, map[string]any{
		"kind":                  "model",
		"slug":                  "mi-model",
		"name":                  "Multi-Instance Model",
		"input_price_nano_usd":  1_000_000_000,
		"output_price_nano_usd": 1_000_000_000,
	})
	createRoute(t, env, capID, provID, "mi-up", "/v1/chat/completions", 10)

	// Build two completely independent server instances sharing only PostgreSQL.
	buildInstance := func() *httptest.Server {
		aSvc := auth.NewService(env.pool)
		lgr := billing.NewLedger(env.pool)
		acc := account.NewHandler(env.pool)
		st := capability.NewStore(env.pool, testMasterKey)
		wr := analytics.NewWriter(env.pool)
		gw := gateway.NewHandler(env.pool, st, lgr, wr, testMasterKey)

		r := chi.NewRouter()
		r.Use(aSvc.WorkspaceMiddleware)
		aSvc.RegisterRoutes(r)
		lgr.RegisterRoutes(r, aSvc)
		acc.RegisterRoutes(r, aSvc)
		st.RegisterRoutes(r, aSvc)
		wr.RegisterRoutes(r, aSvc)
		gw.RegisterRoutes(r, aSvc)
		srv := httptest.NewServer(r)
		t.Cleanup(srv.Close)
		return srv
	}

	srv1 := buildInstance()
	srv2 := buildInstance()

	httpCall := func(baseURL, method, path, bearer string, body any) (int, []byte) {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req, err := http.NewRequest(method, baseURL+path, &buf)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("http do: %v", err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}

	chatBody := map[string]any{
		"model":    "mi-model",
		"messages": []map[string]any{{"role": "user", "content": "ping"}},
	}

	// Create key on Instance 1
	code, raw := httpCall(srv1.URL, http.MethodPost, "/api/v1/api-keys", env.sessToken, map[string]any{"name": "mi-key-1"})
	if code != http.StatusCreated {
		t.Fatalf("create key on srv1: %d %s", code, string(raw))
	}
	var k1 struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	_ = json.Unmarshal(raw, &k1)

	// Works on both Instance 1 and Instance 2
	if c, b := httpCall(srv1.URL, http.MethodPost, "/v1/chat/completions", k1.Key, chatBody); c != http.StatusOK {
		t.Fatalf("expected 200 on srv1, got %d %s", c, string(b))
	}
	if c, b := httpCall(srv2.URL, http.MethodPost, "/v1/chat/completions", k1.Key, chatBody); c != http.StatusOK {
		t.Fatalf("expected 200 on srv2, got %d %s", c, string(b))
	}

	// 1. Rotate on Instance 1 -> old key immediately rejected on Instance 2; new key works on Instance 2
	code, raw = httpCall(srv1.URL, http.MethodPost, "/api/v1/api-keys/"+k1.ID+"/rotate", env.sessToken, nil)
	if code != http.StatusCreated {
		t.Fatalf("rotate on srv1: %d %s", code, string(raw))
	}
	var k2 struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	_ = json.Unmarshal(raw, &k2)
	if c, _ := httpCall(srv2.URL, http.MethodPost, "/v1/chat/completions", k1.Key, chatBody); c != http.StatusUnauthorized {
		t.Fatalf("expected 401 on srv2 for rotated old key, got %d", c)
	}
	if c, b := httpCall(srv2.URL, http.MethodPost, "/v1/chat/completions", k2.Key, chatBody); c != http.StatusOK {
		t.Fatalf("expected 200 on srv2 for rotated new key, got %d %s", c, string(b))
	}

	// 2. Revoke on Instance 1 -> immediately rejected on Instance 2
	if c, b := httpCall(srv1.URL, http.MethodDelete, "/api/v1/api-keys/"+k2.ID, env.sessToken, nil); c != http.StatusOK {
		t.Fatalf("revoke on srv1: %d %s", c, string(b))
	}
	if c, _ := httpCall(srv2.URL, http.MethodPost, "/v1/chat/completions", k2.Key, chatBody); c != http.StatusUnauthorized {
		t.Fatalf("expected 401 on srv2 immediately after revoke on srv1, got %d", c)
	}

	// 3. Fresh key works on Instance 2 -> disable user -> immediately rejected on Instance 2
	code, raw = httpCall(srv1.URL, http.MethodPost, "/api/v1/api-keys", env.sessToken, map[string]any{"name": "mi-key-3"})
	if code != http.StatusCreated {
		t.Fatalf("create k3: %d %s", code, string(raw))
	}
	var k3 struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	_ = json.Unmarshal(raw, &k3)
	if c, b := httpCall(srv2.URL, http.MethodPost, "/v1/chat/completions", k3.Key, chatBody); c != http.StatusOK {
		t.Fatalf("expected 200 on srv2 for k3, got %d %s", c, string(b))
	}
	if _, err := env.pool.Exec(ctx, `UPDATE users SET status = 'disabled' WHERE id = $1`, env.userID); err != nil {
		t.Fatalf("disable user: %v", err)
	}
	if c, _ := httpCall(srv2.URL, http.MethodPost, "/v1/chat/completions", k3.Key, chatBody); c != http.StatusUnauthorized {
		t.Fatalf("expected 401 on srv2 immediately after disabling user, got %d", c)
	}

	// 4. Re-enable user -> works on Instance 2 -> disable app -> immediately rejected on Instance 2
	if _, err := env.pool.Exec(ctx, `UPDATE users SET status = 'active' WHERE id = $1`, env.userID); err != nil {
		t.Fatalf("re-enable user: %v", err)
	}
	if c, b := httpCall(srv2.URL, http.MethodPost, "/v1/chat/completions", k3.Key, chatBody); c != http.StatusOK {
		t.Fatalf("expected 200 on srv2 after re-enabling user, got %d %s", c, string(b))
	}
	if _, err := env.pool.Exec(ctx, `UPDATE apps SET status = 'disabled' WHERE id = $1`, env.appID); err != nil {
		t.Fatalf("disable app: %v", err)
	}
	if c, _ := httpCall(srv2.URL, http.MethodPost, "/v1/chat/completions", k3.Key, chatBody); c != http.StatusUnauthorized {
		t.Fatalf("expected 401 on srv2 immediately after disabling app, got %d", c)
	}
}
