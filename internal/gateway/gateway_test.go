package gateway_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JiugeLi/soloapi/internal/account"
	"github.com/JiugeLi/soloapi/internal/analytics"
	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/capability"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/internal/gateway"
	"github.com/JiugeLi/soloapi/internal/gateway/protocol"
	"github.com/JiugeLi/soloapi/migrations"
)

var testMasterKey = []byte("0123456789abcdef0123456789abcdef")

type testEnv struct {
	handler   http.Handler
	pool      *pgxpool.Pool
	ledger    *billing.Ledger
	logger    *analytics.Writer
	wsID      uuid.UUID
	appID     uuid.UUID
	userID    uuid.UUID
	walletID  uuid.UUID
	sessToken string
	apiKey    string
}

func setupGatewayEnv(t *testing.T) *testEnv {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable"
	}
	ctx := context.Background()
	pool, err := db.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect test db: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("migrate test db: %v", err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE workspaces CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	authSvc := auth.NewService(pool)
	ledger := billing.NewLedger(pool)
	accHandler := account.NewHandler(pool)
	capStore := capability.NewStore(pool, testMasterKey)
	logger := analytics.NewWriter(pool)
	gw := gateway.NewHandler(pool, capStore, ledger, logger, testMasterKey)

	r := chi.NewRouter()
	r.Use(authSvc.WorkspaceMiddleware)
	authSvc.RegisterRoutes(r)
	ledger.RegisterRoutes(r, authSvc)
	accHandler.RegisterRoutes(r, authSvc)
	capStore.RegisterRoutes(r, authSvc)
	logger.RegisterRoutes(r, authSvc)
	gw.RegisterRoutes(r, authSvc)

	// Bootstrap owner
	initRes, err := authSvc.SetupInit(ctx, auth.SetupInitInput{
		WorkspaceName: "Gateway Test",
		WorkspaceSlug: "gw-test",
		Email:         "owner@soloapi.dev",
		Password:      "StrongPass123!",
	})
	if err != nil {
		t.Fatalf("setup init: %v", err)
	}

	// Credit $10.00
	w, err := ledger.Credit(ctx, billing.CreditInput{
		WorkspaceID:    initRes.WorkspaceID,
		AppID:          initRes.AppID,
		UserID:         initRes.UserID,
		AmountNanoUSD:  10 * billing.NanoUSDPerUSD,
		EntryType:      "admin_credit",
		IdempotencyKey: "seed-10-usd",
	})
	if err != nil {
		t.Fatalf("credit: %v", err)
	}

	// Create API Key via HTTP handler
	rec := reqJSON(t, r, http.MethodPost, "/api/v1/api-keys", initRes.Token, nil, map[string]any{
		"name": "gw-test-key",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create api key: %d %s", rec.Code, rec.Body.String())
	}
	var keyRes struct {
		Key string `json:"key"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &keyRes)

	return &testEnv{
		handler:   r,
		pool:      pool,
		ledger:    ledger,
		logger:    logger,
		wsID:      initRes.WorkspaceID,
		appID:     initRes.AppID,
		userID:    initRes.UserID,
		walletID:  w.ID,
		sessToken: initRes.Token,
		apiKey:    keyRes.Key,
	}
}

func reqJSON(t *testing.T, h http.Handler, method, path, token string, headers map[string]string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestGatewayChatStreamFailoverSoloAutoToolMCPAndTask(t *testing.T) {
	env := setupGatewayEnv(t)

	// 1. Start mock upstreams:
	// - Primary LLM fails with 502 to test failover + cooldown
	var primaryHits atomic.Int32
	primaryLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"bad gateway"}`))
	}))
	defer primaryLLM.Close()

	// - Secondary LLM handles both sync JSON and SSE streaming
	var secondaryHits atomic.Int32
	secondaryLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondaryHits.Add(1)
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)

		model, _ := body["model"].(string)
		stream, _ := body["stream"].(bool)
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, "data: {\"id\":\"chatcmpl-1\",\"model\":%q,\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n", model)
			_, _ = fmt.Fprintf(w, "data: {\"id\":\"chatcmpl-1\",\"model\":%q,\"choices\":[],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":500}}\n\n", model)
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "chatcmpl-sync",
			"model": model,
			"choices": []map[string]any{
				{"message": map[string]any{"role": "assistant", "content": "ok:" + model}},
			},
			"usage": map[string]any{
				"prompt_tokens":     2000,
				"completion_tokens": 1000,
			},
		})
	}))
	defer secondaryLLM.Close()

	// - Tool upstream verifies HMAC signature
	toolSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ts := r.Header.Get("X-SoloAPI-Timestamp")
		sig := r.Header.Get("X-SoloAPI-Signature")
		raw, _ := io.ReadAll(r.Body)

		mac := hmac.New(sha256.New, testMasterKey)
		mac.Write([]byte(ts + "."))
		mac.Write(raw)
		expected := "v1=" + hex.EncodeToString(mac.Sum(nil))
		if sig != expected {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"bad signature"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":["ok"]}`))
	}))
	defer toolSrv.Close()

	// - MCP upstream
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &rpc)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      rpc["id"],
			"result":  map[string]any{"method": rpc["method"]},
		})
	}))
	defer mcpSrv.Close()

	// 2. Register providers
	prov1ID := createProvider(t, env, "primary-llm", "openai", primaryLLM.URL, "sk-1")
	prov2ID := createProvider(t, env, "secondary-llm", "openai", secondaryLLM.URL, "sk-2")
	provToolID := createProvider(t, env, "search-prov", "http", toolSrv.URL, "tool-key")
	provMcpID := createProvider(t, env, "mcp-prov", "mcp", mcpSrv.URL, "")

	// 3. Register T0 & T3 models + Tool + MCP capabilities
	// Fast T0 model: $1.00 / 1M input, $2.00 / 1M output
	t0CapID := createCapability(t, env, map[string]any{
		"kind": "model", "slug": "solo-fast", "name": "Solo Fast",
		"input_price_nano_usd": 1_000_000_000, "output_price_nano_usd": 2_000_000_000,
		"procurement_nano_usd": 500_000_000, "solo_auto_tier": 0,
	})
	// Strong T3 model: $10.00 / 1M input, $20.00 / 1M output
	t3CapID := createCapability(t, env, map[string]any{
		"kind": "model", "slug": "solo-pro", "name": "Solo Pro",
		"input_price_nano_usd": 10_000_000_000, "output_price_nano_usd": 20_000_000_000,
		"procurement_nano_usd": 5_000_000_000, "solo_auto_tier": 3,
	})
	// Tool: $0.05 per call (50,000,000 nano-USD)
	toolCapID := createCapability(t, env, map[string]any{
		"kind": "tool", "slug": "web.search", "name": "Web Search",
		"unit_price_nano_usd": 50_000_000, "procurement_nano_usd": 10_000_000,
	})
	// MCP: $0.02 per call (20,000,000 nano-USD)
	mcpCapID := createCapability(t, env, map[string]any{
		"kind": "mcp", "slug": "mcp.echo", "name": "MCP Echo",
		"unit_price_nano_usd": 20_000_000,
	})

	// Routes: solo-fast tries primary (priority 10) then secondary (priority 20)
	createRoute(t, env, t0CapID, prov1ID, "fast-upstream", "/v1/chat/completions", 10)
	createRoute(t, env, t0CapID, prov2ID, "fast-upstream", "/v1/chat/completions", 20)
	createRoute(t, env, t3CapID, prov2ID, "pro-upstream", "/v1/chat/completions", 10)
	createRoute(t, env, toolCapID, provToolID, "", "/search", 10)
	createRoute(t, env, mcpCapID, provMcpID, "", "/mcp", 10)

	// 4. Verify /v1/models exposes solo-auto + models
	rec := reqJSON(t, env.handler, http.MethodGet, "/v1/models", env.apiKey, nil, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"solo-auto"`) {
		t.Fatalf("models list missing solo-auto: %d %s", rec.Code, rec.Body.String())
	}

	// 5. Simple greeting -> solo-auto picks T0 (solo-fast); primary fails 502 -> fails over to secondary!
	// Usage: 2000 input ($0.002) + 1000 output ($0.002) = $0.004 (4,000,000 nano-USD)
	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"model":    "solo-auto",
		"messages": []map[string]any{{"role": "user", "content": "hello"}},
	})
	if rec.Code != http.StatusOK || rec.Header().Get("X-SoloAPI-Route-Model") != "solo-fast" {
		t.Fatalf("expected solo-fast failover 200, got %d route=%s body=%s", rec.Code, rec.Header().Get("X-SoloAPI-Route-Model"), rec.Body.String())
	}
	if primaryHits.Load() != 1 || secondaryHits.Load() != 1 {
		t.Fatalf("expected 1 primary + 1 secondary hit, got %d / %d", primaryHits.Load(), secondaryHits.Load())
	}

	// 6. Streaming SSE on solo-fast: primary is now in cooldown so primaryHits must stay 1!
	// Usage: 1000 input ($0.001) + 500 output ($0.001) = $0.002 (2,000,000 nano-USD)
	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"model":    "solo-fast",
		"stream":   true,
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "data: [DONE]") {
		t.Fatalf("SSE failed: %d %s", rec.Code, rec.Body.String())
	}
	if primaryHits.Load() != 1 || secondaryHits.Load() != 2 {
		t.Fatalf("expected primary skipped in cooldown, got primary=%d secondary=%d", primaryHits.Load(), secondaryHits.Load())
	}

	// 7. Complex architecture prompt -> solo-auto picks T3 (solo-pro)
	// Usage: 2000 input ($0.02) + 1000 output ($0.02) = $0.04 (40,000,000 nano-USD)
	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"model": "solo-auto",
		"tools": []map[string]any{{"type": "function", "function": map[string]any{"name": "search"}}},
		"messages": []map[string]any{
			{"role": "user", "content": "Please design a distributed PostgreSQL architecture and implement ```go code```"},
		},
	})
	if rec.Code != http.StatusOK || rec.Header().Get("X-SoloAPI-Route-Model") != "solo-pro" {
		t.Fatalf("expected solo-pro routing, got %d route=%s", rec.Code, rec.Header().Get("X-SoloAPI-Route-Model"))
	}

	// 8. MCP tools/list (free) vs tools/call ($0.02)
	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/mcp/mcp.echo", env.apiKey, nil, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/list",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("mcp tools/list failed: %d", rec.Code)
	}
	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/mcp/mcp.echo", env.apiKey, nil, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]any{"name": "echo"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("mcp tools/call failed: %d", rec.Code)
	}

	// 9. Task-level workflow budget ($5.00 reserve) -> 1 chat ($0.004) + 1 tool ($0.05) -> complete task
	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/tasks", env.apiKey, nil, map[string]any{
		"budget_nano_usd": 5_000_000_000,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create task failed: %d %s", rec.Code, rec.Body.String())
	}
	var taskRes struct {
		TaskID string `json:"task_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &taskRes)

	taskHeader := map[string]string{"X-SoloAPI-Task-Id": taskRes.TaskID}
	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, taskHeader, map[string]any{
		"model":    "solo-fast",
		"messages": []map[string]any{{"role": "user", "content": "step 1"}},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("task chat failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/tools/web.search/invoke", env.apiKey, taskHeader, map[string]any{
		"query": "soloapi",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("task tool failed: %d %s", rec.Code, rec.Body.String())
	}

	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/tasks/"+taskRes.TaskID+"/complete", env.apiKey, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("complete task failed: %d %s", rec.Code, rec.Body.String())
	}

	// Total charges:
	// Request-level: 4,000,000 (solo-fast sync) + 2,000,000 (solo-fast sse) + 40,000,000 (solo-pro) + 0 (mcp tools/list) + 20,000,000 (mcp tools/call) = 66,000,000
	// Task-level:    4,000,000 (solo-fast) + 50,000,000 (web.search) = 54,000,000
	// Grand total = 120,000,000 nano-USD ($0.12)
	expectedBalance := 10*billing.NanoUSDPerUSD - 120_000_000
	finalWallet, err := env.ledger.GetWallet(context.Background(), env.wsID, env.appID, env.userID)
	if err != nil {
		t.Fatalf("get wallet: %v", err)
	}
	if finalWallet.BalanceNanoUSD != expectedBalance || finalWallet.ReservedNanoUSD != 0 {
		t.Fatalf("expected balance=%d reserved=0, got balance=%d reserved=%d", expectedBalance, finalWallet.BalanceNanoUSD, finalWallet.ReservedNanoUSD)
	}
	if err := env.ledger.ReconcileWallet(context.Background(), env.walletID); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	// Flush async request_logs writer and verify 7 logs persisted
	closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	env.logger.Close(closeCtx)

	rec = reqJSON(t, env.handler, http.MethodGet, "/api/v1/request-logs", env.sessToken, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list request-logs: %d %s", rec.Code, rec.Body.String())
	}
	var logsRes struct {
		Logs []analytics.RequestLog `json:"logs"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &logsRes)
	if len(logsRes.Logs) != 7 {
		t.Fatalf("expected 7 async request_logs persisted, got %d", len(logsRes.Logs))
	}
}

func createProvider(t *testing.T, env *testEnv, slug, protocol, baseURL, apiKey string) string {
	t.Helper()
	rec := reqJSON(t, env.handler, http.MethodPost, "/api/v1/providers", env.sessToken, nil, map[string]any{
		"slug":     slug,
		"name":     slug,
		"protocol": protocol,
		"base_url": baseURL,
		"api_key":  apiKey,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create provider %s: %d %s", slug, rec.Code, rec.Body.String())
	}
	var res struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	return res.ID
}

func createCapability(t *testing.T, env *testEnv, payload map[string]any) string {
	t.Helper()
	rec := reqJSON(t, env.handler, http.MethodPost, "/api/v1/capabilities", env.sessToken, nil, payload)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create capability: %d %s", rec.Code, rec.Body.String())
	}
	var res struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	return res.ID
}

func createRoute(t *testing.T, env *testEnv, capID, provID, model, path string, priority int) {
	t.Helper()
	rec := reqJSON(t, env.handler, http.MethodPost, "/api/v1/capabilities/"+capID+"/routes", env.sessToken, nil, map[string]any{
		"provider_id":    provID,
		"upstream_model": model,
		"upstream_path":  path,
		"priority":       priority,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create route: %d %s", rec.Code, rec.Body.String())
	}
}

func createRouteWithPricing(t *testing.T, env *testEnv, capID, provID, model, path, upstreamProto string, procIn, procOut int64, priority, weight int) {
	t.Helper()
	rec := reqJSON(t, env.handler, http.MethodPost, "/api/v1/capabilities/"+capID+"/routes", env.sessToken, nil, map[string]any{
		"provider_id":                 provID,
		"upstream_model":              model,
		"upstream_path":               path,
		"upstream_protocol":           upstreamProto,
		"procurement_input_nano_usd":  procIn,
		"procurement_output_nano_usd": procOut,
		"priority":                    priority,
		"weight":                      weight,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create route with pricing: %d %s", rec.Code, rec.Body.String())
	}
}

func TestMultiProviderPoolingPriceLatencyAnd3WayProtocolBridging(t *testing.T) {
	env := setupGatewayEnv(t)

	// Slow & expensive upstream A: supports /v1/models and /v1/chat/completions only (404 on /v1/responses)
	var hitsA atomic.Int32
	var respEndpointHitsA atomic.Int32
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"upstream-a"}]}`))
			return
		}
		if r.URL.Path == "/v1/responses" {
			respEndpointHitsA.Add(1)
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"unknown path"}`))
			return
		}
		if r.URL.Path == "/v1/messages" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		hitsA.Add(1)
		time.Sleep(60 * time.Millisecond)
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		model, _ := body["model"].(string)
		stream, _ := body["stream"].(bool)
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: {\"id\":\"ca\",\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"from-A\"}}]}\n\n", model)
			_, _ = fmt.Fprintf(w, "data: {\"id\":\"ca\",\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":20}}\n\n", model)
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "chatcmpl-A",
			"model": model,
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message":       map[string]any{"role": "assistant", "content": "ok:" + model},
			}},
			"usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 20},
		})
	}))
	defer srvA.Close()

	// Fast & cheap upstream B (Chat completions only)
	var hitsB atomic.Int32
	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/responses" || r.URL.Path == "/v1/messages" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		hitsB.Add(1)
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		model, _ := body["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "chatcmpl-B",
			"model": model,
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message":       map[string]any{"role": "assistant", "content": "ok:" + model},
			}},
			"usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 20},
		})
	}))
	defer srvB.Close()

	provA := createProvider(t, env, "prov-a", "openai", srvA.URL, "sk-a")
	provB := createProvider(t, env, "prov-b", "openai", srvB.URL, "sk-b")

	// TestProvider auto-detects supported wire protocols on prov-a (only openai_chat)
	rec := reqJSON(t, env.handler, http.MethodPost, "/api/v1/providers/"+provA+"/test", env.sessToken, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("test provider failed: %d %s", rec.Code, rec.Body.String())
	}
	var testRes struct {
		OK                bool     `json:"ok"`
		DetectedProtocols []string `json:"detected_protocols"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &testRes)
	if !testRes.OK || len(testRes.DetectedProtocols) != 1 || testRes.DetectedProtocols[0] != "openai_chat" {
		t.Fatalf("expected detected_protocols=[openai_chat], got %+v", testRes)
	}
	respEndpointHitsA.Store(0)

	// Single unified model in marketplace -> 2 providers with DIFFERENT upstream model IDs!
	unifiedID := createCapability(t, env, map[string]any{
		"kind": "model", "slug": "unified-v3", "name": "Unified DeepSeek V3",
		"input_price_nano_usd": 1_000_000_000, "output_price_nano_usd": 2_000_000_000,
		"routing_strategy": "price_first",
	})
	// Prov A: priority 10 (better priority), MORE EXPENSIVE ($0.80 / $1.60), slower
	createRouteWithPricing(t, env, unifiedID, provA, "upstream-a", "/v1/chat/completions", "auto", 800_000_000, 1_600_000_000, 10, 100)
	// Prov B: priority 20 (worse priority), CHEAPER ($0.20 / $0.40), faster
	createRouteWithPricing(t, env, unifiedID, provB, "upstream-b", "/v1/chat/completions", "auto", 200_000_000, 400_000_000, 20, 100)

	// 1. price_first must pick Prov B (upstream-b) despite Prov A having higher priority
	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"model":    "unified-v3",
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	})
	if rec.Code != http.StatusOK || rec.Header().Get("X-SoloAPI-Provider") != "prov-b" || !strings.Contains(rec.Body.String(), "ok:upstream-b") {
		t.Fatalf("expected price_first -> prov-b (upstream-b), got code=%d prov=%s body=%s", rec.Code, rec.Header().Get("X-SoloAPI-Provider"), rec.Body.String())
	}

	// 2. Client sends Anthropic /v1/messages to same unified-v3 (backed by OpenAI upstream Prov B) -> bridged back to Anthropic format!
	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/messages", env.apiKey, nil, map[string]any{
		"model":      "unified-v3",
		"max_tokens": 128,
		"messages":   []map[string]any{{"role": "user", "content": "hello anthropic"}},
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"type":"message"`) || !strings.Contains(rec.Body.String(), "ok:upstream-b") {
		t.Fatalf("expected bridged Anthropic message, got %d %s", rec.Code, rec.Body.String())
	}

	// 3. Switch strategy to priority -> Prov A (priority 10) becomes primary!
	rec = reqJSON(t, env.handler, http.MethodPatch, "/api/v1/capabilities/"+unifiedID, env.sessToken, nil, map[string]any{
		"routing_strategy": "priority",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch strategy failed: %d %s", rec.Code, rec.Body.String())
	}

	// Client sends /v1/responses -> Prov A auto-probes /v1/responses (404), caches negative, falls back to /v1/chat/completions, returns /v1/responses JSON!
	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/responses", env.apiKey, nil, map[string]any{
		"model": "unified-v3",
		"input": "hello responses",
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"object":"response"`) || !strings.Contains(rec.Body.String(), "ok:upstream-a") {
		t.Fatalf("expected responses fallback via prov-a, got %d %s", rec.Code, rec.Body.String())
	}
	if respEndpointHitsA.Load() != 1 {
		t.Fatalf("expected 1 probe hit to /v1/responses on prov-a, got %d", respEndpointHitsA.Load())
	}

	// Second /v1/responses call (SSE streaming): must NOT hit /v1/responses again thanks to negative cache!
	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/responses", env.apiKey, nil, map[string]any{
		"model":  "unified-v3",
		"input":  "stream responses",
		"stream": true,
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "response.output_text.delta") || !strings.Contains(rec.Body.String(), "from-A") {
		t.Fatalf("expected bridged responses SSE, got %d %s", rec.Code, rec.Body.String())
	}
	if respEndpointHitsA.Load() != 1 {
		t.Fatalf("expected negative cache to skip /v1/responses probe on 2nd call, got hits=%d", respEndpointHitsA.Load())
	}

	// 4. Now Prov A has EWMA latency ~60ms+ while Prov B has ~1ms! Switch to latency_first -> must choose Prov B!
	rec = reqJSON(t, env.handler, http.MethodPatch, "/api/v1/capabilities/"+unifiedID, env.sessToken, nil, map[string]any{
		"routing_strategy": "latency_first",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch latency_first failed: %d", rec.Code)
	}
	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"model":    "unified-v3",
		"messages": []map[string]any{{"role": "user", "content": "fast please"}},
	})
	if rec.Code != http.StatusOK || rec.Header().Get("X-SoloAPI-Provider") != "prov-b" {
		t.Fatalf("expected latency_first -> prov-b, got %s", rec.Header().Get("X-SoloAPI-Provider"))
	}

	// 5. Verify /api/v1/router/metrics returns EWMA stats
	rec = reqJSON(t, env.handler, http.MethodGet, "/api/v1/router/metrics", env.sessToken, nil, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ewma_ttfb_ms") {
		t.Fatalf("expected router metrics, got %d %s", rec.Code, rec.Body.String())
	}

	// 6. Test cooldown-last-resort: single-provider model whose provider goes into cooldown must STILL recover via last-resort!
	var blipCount atomic.Int32
	flakySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := blipCount.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","model":"flaky","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"recovered"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
	}))
	defer flakySrv.Close()

	flakyProv := createProvider(t, env, "flaky-prov", "openai", flakySrv.URL, "sk-f")
	flakyCap := createCapability(t, env, map[string]any{
		"kind": "model", "slug": "solo-blip", "name": "Solo Blip",
		"input_price_nano_usd": 1_000_000_000, "output_price_nano_usd": 2_000_000_000,
	})
	createRoute(t, env, flakyCap, flakyProv, "flaky", "/v1/chat/completions", 10)

	// Call 1 fails with 500 -> marks flaky-prov into cooldown
	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"model":    "solo-blip",
		"messages": []map[string]any{{"role": "user", "content": "ping1"}},
	})
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on first blip, got %d", rec.Code)
	}
	// Call 2 must STILL route via cooldown-last-resort instead of returning 503!
	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"model":    "solo-blip",
		"messages": []map[string]any{{"role": "user", "content": "ping2"}},
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "recovered") {
		t.Fatalf("expected cooldown-last-resort 200 recovered, got %d %s", rec.Code, rec.Body.String())
	}

	closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	env.logger.Close(closeCtx)
}

func TestProviderPricingProbeAndMergeCapabilities(t *testing.T) {
	env := setupGatewayEnv(t)

	// OpenRouter-style /v1/models returning pricing.prompt/completion on 1 model and omitting pricing on deepseek-chat
	orSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"data": [
					{"id": "openai/gpt-4o-mini", "pricing": {"prompt": "0.00000015", "completion": "0.0000006", "input_cache_read": "0.000000075", "input_cache_write": "0.00000015"}},
					{"id": "deepseek-chat"}
				]
			}`))
			return
		}
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		model, _ := body["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "chatcmpl-or",
			"model": model,
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message":       map[string]any{"role": "assistant", "content": "merged-ok:" + model},
			}},
			"usage": map[string]any{"prompt_tokens": 50, "completion_tokens": 10},
		})
	}))
	defer orSrv.Close()

	provOR := createProvider(t, env, "openrouter-mock", "openai", orSrv.URL, "sk-or")
	rec := reqJSON(t, env.handler, http.MethodPost, "/api/v1/providers/"+provOR+"/test", env.sessToken, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("test provider failed: %d %s", rec.Code, rec.Body.String())
	}
	var probe struct {
		OK           bool `json:"ok"`
		ModelDetails []struct {
			ID              string  `json:"id"`
			InputUSDPer1M   float64 `json:"input_usd_per_1m"`
			OutputUSDPer1M  float64 `json:"output_usd_per_1m"`
			CacheReadUSD1M  float64 `json:"cache_read_usd_per_1m"`
			CacheWriteUSD1M float64 `json:"cache_write_usd_per_1m"`
			PricingSource   string  `json:"pricing_source"`
		} `json:"model_details"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &probe)
	if !probe.OK || len(probe.ModelDetails) != 2 {
		t.Fatalf("expected 2 model_details, got %+v", probe)
	}
	if probe.ModelDetails[0].PricingSource != "upstream_api" || probe.ModelDetails[0].InputUSDPer1M != 0.15 || probe.ModelDetails[0].OutputUSDPer1M != 0.6 || probe.ModelDetails[0].CacheReadUSD1M != 0.075 || probe.ModelDetails[0].CacheWriteUSD1M != 0.15 {
		t.Fatalf("expected upstream_api 4-part pricing 0.15/0.6/0.075/0.15, got %+v", probe.ModelDetails[0])
	}
	if probe.ModelDetails[1].PricingSource != "reference" || probe.ModelDetails[1].InputUSDPer1M <= 0 || probe.ModelDetails[1].CacheReadUSD1M <= 0 {
		t.Fatalf("expected reference 4-part fallback pricing for deepseek-chat, got %+v", probe.ModelDetails[1])
	}

	// Create two separate capabilities simulating duplicate import, then merge source -> target
	targetID := createCapability(t, env, map[string]any{
		"kind": "model", "slug": "deepseek-flash", "name": "DeepSeek Flash",
		"input_price_nano_usd": 1_000_000_000, "output_price_nano_usd": 2_000_000_000,
		"routing_strategy": "price_first",
	})
	dupID := createCapability(t, env, map[string]any{
		"kind": "model", "slug": "deepseek-ai/DeepSeek-V4.1-Flash", "name": "DeepSeek V4.1 Flash",
		"input_price_nano_usd": 1_000_000_000, "output_price_nano_usd": 2_000_000_000,
	})
	createRouteWithPricing(t, env, dupID, provOR, "deepseek-ai/DeepSeek-V4.1-Flash", "/v1/chat/completions", "openai_chat", 100_000_000, 200_000_000, 10, 100)

	rec = reqJSON(t, env.handler, http.MethodPost, "/api/v1/capabilities/merge", env.sessToken, nil, map[string]any{
		"source_capability_id": dupID,
		"target_capability_id": targetID,
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"moved_routes":1`) {
		t.Fatalf("merge capabilities failed: %d %s", rec.Code, rec.Body.String())
	}

	// Verify merged route serves requests under target slug "deepseek-flash"
	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"model":    "deepseek-flash",
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "merged-ok:deepseek-ai/DeepSeek-V4.1-Flash") {
		t.Fatalf("expected merged route to execute under deepseek-flash, got %d %s", rec.Code, rec.Body.String())
	}

	// Verify renaming public capability slug via PATCH works and routes under the new slug
	rec = reqJSON(t, env.handler, http.MethodPatch, "/api/v1/capabilities/"+targetID, env.sessToken, nil, map[string]any{
		"slug": "deepseek-v4-flash",
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deepseek-v4-flash"`) {
		t.Fatalf("expected slug rename 200, got %d %s", rec.Code, rec.Body.String())
	}
	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"model":    "deepseek-v4-flash",
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "merged-ok:deepseek-ai/DeepSeek-V4.1-Flash") {
		t.Fatalf("expected renamed slug to route to upstream, got %d %s", rec.Code, rec.Body.String())
	}

	closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	env.logger.Close(closeCtx)
}

func TestCachePricingAndMultiTierSoloAuto(t *testing.T) {
	env := setupGatewayEnv(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// prompt_tokens = 1000 total (of which 600 are cached_tokens -> 400 non-cached + 600 cache_read), completion_tokens = 500
		_, _ = w.Write([]byte(`{
			"id":"chatcmpl-cache",
			"model":"flex-model",
			"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"cached ok"}}],
			"usage":{
				"prompt_tokens":1000,
				"completion_tokens":500,
				"prompt_tokens_details":{"cached_tokens":600}
			}
		}`))
	}))
	defer srv.Close()

	provID := createProvider(t, env, "cache-prov", "openai", srv.URL, "sk-cache")
	// Selling price ($/1M): In $1.00, Out $2.00, CacheRead $0.10, CacheWrite $1.00
	// Assign BOTH T0 and T2 via solo_auto_tiers: [0, 2]
	capID := createCapability(t, env, map[string]any{
		"kind":                       "model",
		"slug":                       "flex-model",
		"name":                       "Flex Model",
		"input_price_nano_usd":       1_000_000_000,
		"output_price_nano_usd":      2_000_000_000,
		"cache_read_price_nano_usd":  100_000_000,
		"cache_write_price_nano_usd": 1_000_000_000,
		"solo_auto_tiers":            []int{0, 2},
	})
	rec := reqJSON(t, env.handler, http.MethodPost, "/api/v1/capabilities/"+capID+"/routes", env.sessToken, nil, map[string]any{
		"provider_id":                      provID,
		"upstream_model":                   "flex-model",
		"upstream_protocol":                "openai_chat",
		"procurement_input_nano_usd":       500_000_000,
		"procurement_output_nano_usd":      1_000_000_000,
		"procurement_cache_read_nano_usd":  50_000_000,
		"procurement_cache_write_nano_usd": 500_000_000,
		"priority":                         10,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create route: %d %s", rec.Code, rec.Body.String())
	}

	// Simulate T0 (simple) and T2 (medium + tools -> score=2+1=3 -> tier 2) both selecting flex-model
	simT0 := reqJSON(t, env.handler, http.MethodPost, "/api/v1/router/simulate", env.sessToken, nil, map[string]any{
		"messages": []map[string]any{{"role": "user", "content": "hi"}}, "has_tools": false,
	})
	if simT0.Code != http.StatusOK || !strings.Contains(simT0.Body.String(), `"flex-model"`) {
		t.Fatalf("expected flex-model on T0: %d %s", simT0.Code, simT0.Body.String())
	}
	simT2 := reqJSON(t, env.handler, http.MethodPost, "/api/v1/router/simulate", env.sessToken, nil, map[string]any{
		"messages": []map[string]any{
			{"role": "user", "content": "a"}, {"role": "assistant", "content": "b"},
			{"role": "user", "content": "c"}, {"role": "assistant", "content": "d"},
		},
		"has_tools": true,
	})
	if simT2.Code != http.StatusOK || !strings.Contains(simT2.Body.String(), `"tier":2`) || !strings.Contains(simT2.Body.String(), `"flex-model"`) {
		t.Fatalf("expected flex-model on T2: %d %s", simT2.Code, simT2.Body.String())
	}

	// Execute real call via solo-auto -> check cache-aware billing:
	// Non-cached input: 400 * $1.00/1M = 400,000 nano-USD
	// Cache read:       600 * $0.10/1M =  60,000 nano-USD
	// Output:           500 * $2.00/1M = 1,000,000 nano-USD
	// Total charge = 1,460,000 nano-USD ($0.00146)
	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"model":    "solo-auto",
		"messages": []map[string]any{{"role": "user", "content": "hello"}},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("solo-auto cache call failed: %d %s", rec.Code, rec.Body.String())
	}

	expectedBalance := 10*billing.NanoUSDPerUSD - 1_460_000
	w, err := env.ledger.GetWallet(context.Background(), env.wsID, env.appID, env.userID)
	if err != nil {
		t.Fatalf("get wallet: %v", err)
	}
	if w.BalanceNanoUSD != expectedBalance || w.ReservedNanoUSD != 0 {
		t.Fatalf("expected cache-billed balance=%d reserved=0, got balance=%d reserved=%d", expectedBalance, w.BalanceNanoUSD, w.ReservedNanoUSD)
	}
	if err := env.ledger.ReconcileWallet(context.Background(), env.walletID); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	env.logger.Close(closeCtx)
}

func TestGatewayLogsActualChargesAndIncompleteUsage(t *testing.T) {
	env := setupGatewayEnv(t)
	ctx := context.Background()
	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		var body struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"id\":\"partial\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
			return
		}
		_, _ = io.WriteString(w, `{"id":"complete","choices":[{"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":4000,"completion_tokens":1000}}`)
	}))
	defer upstream.Close()
	provider := createProvider(t, env, "metered", "openai", upstream.URL, "")
	model := createCapability(t, env, map[string]any{
		"kind": "model", "slug": "metered", "name": "Metered",
		"input_price_nano_usd": 1_000_000_000, "output_price_nano_usd": 1_000_000_000,
	})
	createRoute(t, env, model, provider, "metered", "/v1/chat/completions", 10)

	chat := func(reqID string, stream bool, taskID string) *httptest.ResponseRecorder {
		headers := map[string]string{"X-Request-Id": reqID}
		if taskID != "" {
			headers["X-SoloAPI-Task-Id"] = taskID
		}
		return reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, headers, map[string]any{
			"model": "metered", "stream": stream, "messages": []map[string]string{{"role": "user", "content": "hi"}},
		})
	}

	partial := chat("partial", true, "")
	if partial.Code != http.StatusOK || partial.Result().Trailer.Get("X-SoloAPI-Stream-Error") != "upstream_usage_missing" {
		t.Fatalf("expected a streaming usage error, got status %d and trailers %v", partial.Code, partial.Result().Trailer)
	}

	// Reserve all but 2,000,000 nano-USD in a separate task. The measured
	// 5,000,000 nano-USD request may debit only the unreserved 2,000,000.
	protected, err := env.ledger.Reserve(ctx, billing.ReserveInput{
		WorkspaceID: env.wsID, AppID: env.appID, UserID: env.userID, HoldType: billing.HoldTask,
		AmountNanoUSD: 10*billing.NanoUSDPerUSD - 2_000_000, IdempotencyKey: "protected-task",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec := chat("capped", false, ""); rec.Code != http.StatusOK {
		t.Fatalf("capped call: %d %s", rec.Code, rec.Body)
	}
	if _, err := env.ledger.ReleaseHold(ctx, protected.ID); err != nil {
		t.Fatal(err)
	}

	task, err := env.ledger.Reserve(ctx, billing.ReserveInput{
		WorkspaceID: env.wsID, AppID: env.appID, UserID: env.userID, HoldType: billing.HoldTask,
		AmountNanoUSD: 4_000_000, IdempotencyKey: "limited-task",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec := chat("task-over", false, task.ID.String()); rec.Code != http.StatusPaymentRequired {
		t.Fatalf("expected task overage to fail: %d %s", rec.Code, rec.Body)
	}
	if _, err := env.ledger.ConsumeTaskHold(ctx, billing.ConsumeTaskHoldInput{
		HoldID: task.ID, RequestID: "fill-task", ChargeNanoUSD: task.ReservedNanoUSD,
	}); err != nil {
		t.Fatal(err)
	}
	before := upstreamHits.Load()
	if rec := chat("task-exhausted", false, task.ID.String()); rec.Code != http.StatusPaymentRequired || upstreamHits.Load() != before {
		t.Fatalf("expected exhausted task to be rejected before forwarding: %d %s", rec.Code, rec.Body)
	}

	if _, err := env.ledger.SettleHold(ctx, task.ID, -1, ""); err != nil {
		t.Fatal(err)
	}
	wallet, err := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if err != nil || wallet.BalanceNanoUSD != 10*billing.NanoUSDPerUSD-6_000_000 || wallet.ReservedNanoUSD != 0 {
		t.Fatalf("unexpected wallet after finalization: %+v, %v", wallet, err)
	}
	if err := env.ledger.ReconcileWallet(ctx, env.walletID); err != nil {
		t.Fatal(err)
	}
	logCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	env.logger.Close(logCtx)
	for _, want := range []struct {
		id      string
		charge  int64
		message string
	}{
		{"partial", 0, "upstream stream incomplete"},
		{"capped", 2_000_000, "charge capped"},
		{"task-over", 0, "task hold budget exceeded"},
	} {
		var charge int64
		var message string
		err := env.pool.QueryRow(ctx, `SELECT charge_nano_usd, error_message FROM request_logs WHERE request_id = $1`, want.id).Scan(&charge, &message)
		if err != nil || charge != want.charge || !strings.Contains(message, want.message) {
			t.Errorf("request log %s: got %d, %q, %v", want.id, charge, message, err)
		}
	}
}

func TestProviderKeyPoolRotatesAndFailsOverWithinModelRoute(t *testing.T) {
	env := setupGatewayEnv(t)
	var preferredStatus atomic.Int32
	preferredStatus.Store(http.StatusOK)
	var rejectRemaining atomic.Bool
	var lastKey atomic.Value
	var preferredHits, backupHits, replacementHits, fallbackHits atomic.Int32

	upstream := func(fallback bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			lastKey.Store(key)
			switch key {
			case "preferred-fake-secret":
				preferredHits.Add(1)
				if status := int(preferredStatus.Load()); status != http.StatusOK {
					w.Header().Set("Retry-After", "60")
					w.WriteHeader(status)
					_, _ = io.WriteString(w, "rejected "+key)
					return
				}
			case "backup-fake-secret":
				backupHits.Add(1)
			case "replacement-fake-secret":
				replacementHits.Add(1)
			case "fallback-fake-secret":
				fallbackHits.Add(1)
				if !fallback {
					t.Error("second provider credential was sent to the first provider")
				}
			default:
				t.Error("unexpected provider credential")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}

			if rejectRemaining.Load() && !fallback {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, "rejected "+key)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"id\":\"key-test\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":20}}\n\ndata: [DONE]\n\n")
		}
	}
	primary := httptest.NewServer(upstream(false))
	defer primary.Close()
	fallback := httptest.NewServer(upstream(true))
	defer fallback.Close()

	providerID := createProvider(t, env, "key-pool", "openai", primary.URL, "preferred-fake-secret")
	res := reqJSON(t, env.handler, http.MethodPatch, "/api/v1/providers/"+providerID, env.sessToken, nil, map[string]any{
		"add_credentials": []map[string]string{{"name": "Backup", "api_key": "backup-fake-secret"}},
	})
	if res.Code != http.StatusOK || strings.Contains(res.Body.String(), "fake-secret") {
		t.Fatalf("append key: %d %s", res.Code, res.Body)
	}
	var provider struct {
		Credentials []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"credentials"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &provider); err != nil || len(provider.Credentials) != 2 {
		t.Fatalf("expected two credential records, got %+v, %v", provider, err)
	}
	var originalID string
	for _, entry := range provider.Credentials {
		if entry.Name == "default" {
			originalID = entry.ID
		}
	}
	if originalID == "" {
		t.Fatal("the existing legacy key was not retained")
	}

	modelID := createCapability(t, env, map[string]any{
		"kind": "model", "slug": "key-test-model", "name": "Key Test",
		"input_price_nano_usd": 1_000_000_000, "output_price_nano_usd": 1_000_000_000,
	})
	createRoute(t, env, modelID, providerID, "same-model", "/v1/chat/completions", 10)
	fallbackID := createProvider(t, env, "other-provider", "openai", fallback.URL, "fallback-fake-secret")
	createRoute(t, env, modelID, fallbackID, "same-model", "/v1/chat/completions", 20)

	chat := func() *httptest.ResponseRecorder {
		return reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
			"model": "key-test-model", "stream": true,
			"messages": []map[string]string{{"role": "user", "content": "hello"}},
		})
	}
	checkStream := func(providerSlug, expectedKey string) {
		t.Helper()
		rec := chat()
		if rec.Code != http.StatusOK || rec.Header().Get("X-SoloAPI-Provider") != providerSlug ||
			!strings.Contains(rec.Body.String(), "data: [DONE]") || strings.Contains(rec.Body.String(), "fake-secret") {
			t.Fatalf("unexpected stream: %d %s %s", rec.Code, rec.Header().Get("X-SoloAPI-Provider"), rec.Body)
		}
		if lastKey.Load() != expectedKey {
			t.Fatalf("expected upstream to use %s, got %v", expectedKey, lastKey.Load())
		}
	}

	checkStream("key-pool", "preferred-fake-secret")
	checkStream("key-pool", "backup-fake-secret")

	preferredStatus.Store(http.StatusBadRequest)
	if rec := chat(); rec.Code != http.StatusBadRequest || backupHits.Load() != 1 || fallbackHits.Load() != 0 {
		t.Fatalf("a malformed request was retried: %d, backup hits %d", rec.Code, backupHits.Load())
	}

	preferredStatus.Store(http.StatusTooManyRequests)
	checkStream("key-pool", "backup-fake-secret") // Next healthy key by round robin.
	checkStream("key-pool", "backup-fake-secret") // Preferred key rejects, backup serves this request.
	checkStream("key-pool", "backup-fake-secret") // Preferred key is still cooling down.
	if preferredHits.Load() != 3 || backupHits.Load() != 4 || fallbackHits.Load() != 0 {
		t.Fatalf("unexpected attempt counts: preferred=%d backup=%d fallback=%d", preferredHits.Load(), backupHits.Load(), fallbackHits.Load())
	}

	res = reqJSON(t, env.handler, http.MethodPatch, "/api/v1/providers/"+providerID, env.sessToken, nil, map[string]any{
		"add_credentials":       []map[string]string{{"name": "Replacement", "api_key": "replacement-fake-secret"}},
		"remove_credential_ids": []string{originalID},
	})
	if res.Code != http.StatusOK || strings.Contains(res.Body.String(), originalID) || strings.Contains(res.Body.String(), "fake-secret") {
		t.Fatalf("replace key: %d %s", res.Code, res.Body)
	}
	checkStream("key-pool", "backup-fake-secret")
	checkStream("key-pool", "replacement-fake-secret")
	if preferredHits.Load() != 3 || replacementHits.Load() != 1 {
		t.Fatal("the saved replacement did not take effect on the next requests")
	}

	rejectRemaining.Store(true)
	checkStream("other-provider", "fallback-fake-secret")
	if fallbackHits.Load() != 1 || replacementHits.Load() != 2 {
		t.Fatal("the route did not exhaust the first provider's remaining keys before falling back")
	}

	ctx := context.Background()
	wallet, err := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if err != nil || wallet.BalanceNanoUSD != 10*billing.NanoUSDPerUSD-8*120_000 || wallet.ReservedNanoUSD != 0 {
		t.Fatalf("each successful stream should settle exactly once: %+v, %v", wallet, err)
	}
	logCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	env.logger.Close(logCtx)
}

func TestSharedModelSelectsUsableSupplierByRoutingStrategy(t *testing.T) {
	env := setupGatewayEnv(t)
	var rejectCheapModel atomic.Bool
	var cheapHits, backupHits atomic.Int32

	supplier := func(cheap bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Model string `json:"model"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if cheap {
				cheapHits.Add(1)
				if req.Model != "cheap-alias" && req.Model != "other-alias" {
					t.Errorf("wrong model sent to the lowest-cost supplier: %s", req.Model)
				}
				if rejectCheapModel.Load() && req.Model == "cheap-alias" {
					status := http.StatusNotFound
					if r.Header.Get("Authorization") == "Bearer cheap-a" {
						status = http.StatusForbidden
					}
					w.WriteHeader(status)
					_, _ = io.WriteString(w, `{"error":{"code":"model_not_found","message":"model access is unavailable"}}`)
					return
				}
			} else {
				backupHits.Add(1)
				if req.Model != "backup-alias" {
					t.Errorf("wrong model sent to the fallback supplier: %s", req.Model)
				}
			}
			_, _ = io.WriteString(w, `{"id":"routed","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":100,"completion_tokens":20}}`)
		}
	}
	cheap := httptest.NewServer(supplier(true))
	defer cheap.Close()
	backup := httptest.NewServer(supplier(false))
	defer backup.Close()

	cheapID := createProvider(t, env, "lowest-cost", "openai", cheap.URL, "cheap-a")
	backupID := createProvider(t, env, "backup", "openai", backup.URL, "backup-a")
	rec := reqJSON(t, env.handler, http.MethodPatch, "/api/v1/providers/"+cheapID, env.sessToken, nil, map[string]any{
		"add_credentials": []map[string]string{{"name": "Second", "api_key": "cheap-b"}},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("append supplier key: %d %s", rec.Code, rec.Body)
	}

	model := createCapability(t, env, map[string]any{
		"kind": "model", "slug": "shared-model", "name": "Shared Model", "routing_strategy": "price_first",
		"input_price_nano_usd": 1_000_000_000, "output_price_nano_usd": 1_000_000_000,
	})
	createRouteWithPricing(t, env, model, cheapID, "cheap-alias", "", "openai_chat", 100, 100, 20, 100)
	createRouteWithPricing(t, env, model, backupID, "backup-alias", "", "openai_chat", 200, 200, 10, 100)
	other := createCapability(t, env, map[string]any{"kind": "model", "slug": "other-model", "name": "Other Model"})
	createRoute(t, env, other, cheapID, "other-alias", "", 10)

	checkSupplier := func(model, expected string) {
		t.Helper()
		rec := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
			"model":    model,
			"messages": []map[string]string{{"role": "user", "content": "hello"}},
		})
		if rec.Code != http.StatusOK || rec.Header().Get("X-SoloAPI-Provider") != expected {
			t.Fatalf("%s: expected supplier %s, got %d %s (%s)", model, expected, rec.Code, rec.Body, rec.Header().Get("X-SoloAPI-Provider"))
		}
	}

	checkSupplier("shared-model", "lowest-cost")
	rejectCheapModel.Store(true)
	checkSupplier("shared-model", "backup")
	checkSupplier("shared-model", "backup")
	if cheapHits.Load() != 3 || backupHits.Load() != 2 {
		t.Fatalf("expected two rejected keys then direct fallback, got hits %d/%d", cheapHits.Load(), backupHits.Load())
	}
	checkSupplier("other-model", "lowest-cost")

	ctx := context.Background()
	wallet, err := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if err != nil || wallet.BalanceNanoUSD != 10*billing.NanoUSDPerUSD-3*120_000 || wallet.ReservedNanoUSD != 0 {
		t.Fatalf("expected one debit per successful shared-model request: %+v, %v", wallet, err)
	}
	logCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	env.logger.Close(logCtx)
}

func TestDailySpendLimitCountsConcurrentReservationsAndCapsOverage(t *testing.T) {
	env := setupGatewayEnv(t)
	const reserveNanoUSD = 1_000_000
	const dailyLimitNanoUSD = 2 * reserveNanoUSD
	rec := reqJSON(t, env.handler, http.MethodPost, "/api/v1/api-keys", env.sessToken, nil, map[string]any{
		"name": "limited", "daily_limit_nano_usd": dailyLimitNanoUSD,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create limited key: %d %s", rec.Code, rec.Body)
	}
	var key struct {
		ID  uuid.UUID `json:"id"`
		Key string    `json:"key"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &key); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	hits := make(chan struct{}, 8)
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits <- struct{}{}
		<-release
		_, _ = io.WriteString(w, `{"id":"completion","choices":[{"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":2000,"completion_tokens":2000}}`)
	}))
	defer upstream.Close()
	open := sync.OnceFunc(func() { close(release) })
	defer open()
	providerID := createProvider(t, env, "budget-upstream", "openai", upstream.URL, "")
	capID := createCapability(t, env, map[string]any{
		"kind": "model", "slug": "budget-model", "name": "Budget Model",
		"input_price_nano_usd": 1_000_000_000, "output_price_nano_usd": 1_000_000_000,
	})
	createRoute(t, env, capID, providerID, "budget-model", "/v1/chat/completions", 10)

	const concurrent = 8
	results := make(chan *httptest.ResponseRecorder, concurrent)
	for range concurrent {
		go func() {
			results <- reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", key.Key, nil, map[string]any{
				"model": "budget-model", "messages": []map[string]string{{"role": "user", "content": "hello"}},
			})
		}()
	}
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for range 2 {
		select {
		case <-hits:
		case <-timeout.C:
			t.Fatal("expected two reserved requests to reach the upstream")
		}
	}
	for range concurrent - 2 {
		select {
		case rec := <-results:
			if rec.Code != http.StatusPaymentRequired || !strings.Contains(rec.Body.String(), "daily_limit_exceeded") {
				t.Fatalf("expected daily limit rejection before forwarding: %d %s", rec.Code, rec.Body)
			}
		case <-timeout.C:
			t.Fatal("additional requests were not rejected while the two reservations were pending")
		}
	}
	open()
	for range 2 {
		select {
		case rec := <-results:
			if rec.Code != http.StatusOK {
				t.Fatalf("admitted request failed: %d %s", rec.Code, rec.Body)
			}
		case <-timeout.C:
			t.Fatal("admitted requests did not finish")
		}
	}
	wallet, err := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if err != nil || wallet.BalanceNanoUSD != 10*billing.NanoUSDPerUSD-dailyLimitNanoUSD || wallet.ReservedNanoUSD != 0 {
		t.Fatalf("expected capped debits without outstanding funds: %+v, %v", wallet, err)
	}
	var debitCount int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM ledger_entries WHERE wallet_id = $1 AND entry_type = 'settle'`, env.walletID).Scan(&debitCount); err != nil || debitCount != 2 {
		t.Fatalf("expected one debit per admitted request, got %d, %v", debitCount, err)
	}
	if err := env.ledger.ReconcileWallet(ctx, env.walletID); err != nil {
		t.Fatal(err)
	}

	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/tasks", key.Key, nil, map[string]any{"budget_nano_usd": 1})
	if rec.Code != http.StatusPaymentRequired || !strings.Contains(rec.Body.String(), "daily_limit_exceeded") {
		t.Fatalf("task bypassed the key's daily limit: %d %s", rec.Code, rec.Body)
	}
	// A task already reserved by another key cannot bypass the limited key's daily cap.
	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/tasks", env.apiKey, nil, map[string]any{"budget_nano_usd": dailyLimitNanoUSD})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create task with another key: %d %s", rec.Code, rec.Body)
	}
	var task struct {
		ID uuid.UUID `json:"task_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}
	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", key.Key,
		map[string]string{"X-SoloAPI-Task-Id": task.ID.String()}, map[string]any{
			"model": "budget-model", "messages": []map[string]string{{"role": "user", "content": "hello"}},
		})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_task") {
		t.Fatalf("foreign-key task bypassed daily enforcement: %d %s", rec.Code, rec.Body)
	}
	if _, err := env.ledger.ReleaseHold(ctx, task.ID); err != nil {
		t.Fatal(err)
	}

	rec = reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"model": "budget-model", "messages": []map[string]string{{"role": "user", "content": "hello"}},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("another key in the same wallet was incorrectly blocked: %d %s", rec.Code, rec.Body)
	}
	if len(hits) != 1 {
		t.Fatalf("expected only the separate key to reach upstream after the cap was hit, got %d calls", len(hits))
	}

	logCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	env.logger.Close(logCtx)
	var logTotal int64
	if err := env.pool.QueryRow(ctx, `SELECT COALESCE(sum(charge_nano_usd),0) FROM request_logs WHERE api_key_id = $1`, key.ID).Scan(&logTotal); err != nil || logTotal != dailyLimitNanoUSD {
		t.Fatalf("request logs disagreed with the cap: %d, %v", logTotal, err)
	}
}

func TestRenameProviderKeepsExistingModelRoute(t *testing.T) {
	env := setupGatewayEnv(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer supplier-test-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"hi"}}]}`)
	}))
	defer upstream.Close()
	id := createProvider(t, env, "supplier-original", "openai", upstream.URL, "supplier-test-key")
	createProvider(t, env, "supplier-taken", "openai", upstream.URL, "")
	capID := createCapability(t, env, map[string]any{"kind": "model", "slug": "routed-model", "name": "Routed Model"})
	createRoute(t, env, capID, id, "upstream-model", "/v1/chat/completions", 10)

	checkChat := func(wantSlug string) {
		t.Helper()
		rec := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
			"model":    "routed-model",
			"messages": []map[string]string{{"role": "user", "content": "hello"}},
		})
		if rec.Code != http.StatusOK || rec.Header().Get("X-SoloAPI-Provider") != wantSlug {
			t.Fatalf("expected supplier %q through the existing route, got %d %q", wantSlug, rec.Code, rec.Header().Get("X-SoloAPI-Provider"))
		}
	}
	checkChat("supplier-original")

	patch := func(slug string) *httptest.ResponseRecorder {
		return reqJSON(t, env.handler, http.MethodPatch, "/api/v1/providers/"+id, env.sessToken, nil, map[string]string{"slug": slug})
	}
	if rec := patch(" "); rec.Code != http.StatusBadRequest {
		t.Fatalf("blank slug should return 400, got %d", rec.Code)
	}
	if rec := patch("supplier-taken"); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "provider_slug_conflict") {
		t.Fatalf("duplicate slug should return 409, got %d %s", rec.Code, rec.Body)
	}
	checkChat("supplier-original")

	rec := patch(" Supplier-Renamed ")
	var renamed struct {
		ID   string `json:"id"`
		Slug string `json:"slug"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &renamed); err != nil || rec.Code != http.StatusOK ||
		renamed.ID != id || renamed.Slug != "supplier-renamed" {
		t.Fatalf("rename did not update the existing provider: %d %s %v", rec.Code, rec.Body, err)
	}
	checkChat("supplier-renamed")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	env.logger.Close(ctx)
}

func TestCalcTokenAmountNanoUSD_FixedExamples(t *testing.T) {
	// Rates: $3 / 1M input, $15 / 1M output, $0.30 / 1M cache read, $3.75 / 1M cache write
	const (
		inRate         int64 = 3_000_000_000
		outRate        int64 = 15_000_000_000
		cacheReadRate  int64 = 300_000_000
		cacheWriteRate int64 = 3_750_000_000
	)
	cases := []struct {
		name                     string
		usage                    protocol.Usage
		inR, outR, readR, writeR int64
		want                     int64
	}{
		{
			name:  "plain input and output tokens",
			usage: protocol.Usage{InputTokens: 1000, OutputTokens: 500},
			inR:   inRate, outR: outRate, readR: cacheReadRate, writeR: cacheWriteRate,
			want: 3_000_000 + 7_500_000, // 10_500_000
		},
		{
			name:  "cache read subset subtracted from input tokens",
			usage: protocol.Usage{InputTokens: 1000, OutputTokens: 100, CacheReadTokens: 800},
			inR:   inRate, outR: outRate, readR: cacheReadRate, writeR: cacheWriteRate,
			// 200*3e9 + 800*3e8 + 100*15e9 = 600_000 + 240_000 + 1_500_000
			want: 2_340_000,
		},
		{
			name:  "cache read plus cache write subset subtraction",
			usage: protocol.Usage{InputTokens: 1000, OutputTokens: 200, CacheReadTokens: 500, CacheCreationTokens: 300},
			inR:   inRate, outR: outRate, readR: cacheReadRate, writeR: cacheWriteRate,
			// 200*3e9 + 500*3e8 + 300*3.75e9 + 200*15e9 = 600_000 + 150_000 + 1_125_000 + 3_000_000
			want: 4_875_000,
		},
		{
			name:  "cache tokens exceeding input tokens clamp cleanly",
			usage: protocol.Usage{InputTokens: 500, OutputTokens: 0, CacheReadTokens: 900, CacheCreationTokens: 200},
			inR:   inRate, outR: outRate, readR: cacheReadRate, writeR: cacheWriteRate,
			// 500*3e8 / 1e6
			want: 150_000,
		},
		{
			name:  "integer truncating division floors fractional nano-USD",
			usage: protocol.Usage{InputTokens: 1, OutputTokens: 0},
			inR:   1_999_999, outR: 0, readR: 0, writeR: 0,
			want: 1,
		},
		{
			name:  "sub-nano-USD product truncates to 0",
			usage: protocol.Usage{InputTokens: 1, OutputTokens: 0},
			inR:   999_999, outR: 0, readR: 0, writeR: 0,
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := gateway.CalcTokenAmountNanoUSD(tc.usage, tc.inR, tc.outR, tc.readR, tc.writeR)
			if got != tc.want {
				t.Fatalf("got %d nano-USD, want %d", got, tc.want)
			}
		})
	}
}

func TestAdmissionPricingPinnedAcrossMidFlightUpdate(t *testing.T) {
	env := setupGatewayEnv(t)
	ctx := context.Background()

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var callNum atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := callNum.Add(1)
		if n == 1 {
			entered <- struct{}{}
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-pin","object":"chat.completion","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1000,"completion_tokens":500}}`)
	}))
	defer upstream.Close()

	provID := createProvider(t, env, "pin-prov", "openai", upstream.URL, "sk-pin")
	capID := createCapability(t, env, map[string]any{
		"kind":                  "model",
		"slug":                  "pin-model",
		"name":                  "Pinned Model",
		"input_price_nano_usd":  1_000_000_000,
		"output_price_nano_usd": 2_000_000_000,
	})
	createRoute(t, env, capID, provID, "pin-up", "/v1/chat/completions", 10)

	var (
		wg   sync.WaitGroup
		rec1 *httptest.ResponseRecorder
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		rec1 = reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, map[string]string{
			"Idempotency-Key": "midflight-k1",
		}, map[string]any{
			"model":    "pin-model",
			"messages": []map[string]string{{"role": "user", "content": "slow"}},
		})
	}()

	<-entered
	// Update capability pricing 10x while Request 1 is mid-flight!
	patchRec := reqJSON(t, env.handler, http.MethodPatch, "/api/v1/capabilities/"+capID, env.sessToken, nil, map[string]any{
		"input_price_nano_usd":  10_000_000_000,
		"output_price_nano_usd": 20_000_000_000,
	})
	if patchRec.Code != http.StatusOK {
		close(release)
		wg.Wait()
		t.Fatalf("patch capability failed: %d %s", patchRec.Code, patchRec.Body.String())
	}
	close(release)
	wg.Wait()

	if rec1 == nil || rec1.Code != http.StatusOK {
		t.Fatalf("request 1 failed: %v", rec1)
	}

	// Request 1 should settle at original admission pricing: 1000*1e9/1e6 + 500*2e9/1e6 = 2_000_000
	w1, err := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if err != nil {
		t.Fatal(err)
	}
	spent1 := 10*billing.NanoUSDPerUSD - w1.BalanceNanoUSD
	if spent1 != 2_000_000 {
		t.Fatalf("expected request 1 to settle at pinned admission price 2_000_000, got %d", spent1)
	}

	// Request 2 should pick up new 10x pricing: 20_000_000
	rec2 := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, map[string]any{
		"model":    "pin-model",
		"messages": []map[string]string{{"role": "user", "content": "fast"}},
	})
	if rec2.Code != http.StatusOK {
		t.Fatalf("request 2 failed: %d %s", rec2.Code, rec2.Body.String())
	}
	w2, err := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if err != nil {
		t.Fatal(err)
	}
	spent2 := w1.BalanceNanoUSD - w2.BalanceNanoUSD
	if spent2 != 20_000_000 {
		t.Fatalf("expected request 2 to settle at new price 20_000_000, got %d", spent2)
	}

	logCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	env.logger.Close(logCtx)
}

func TestGatewayUndercollectionExplicitlyRecorded(t *testing.T) {
	env := setupGatewayEnv(t)
	ctx := context.Background()

	// Create a second user with exact $0.002 balance (2_000_000 nano-USD)
	authSvc := auth.NewService(env.pool)
	u2, tok2, err := authSvc.Register(ctx, env.wsID, env.appID, "lowbal@test.dev", "LowBalPass123!", "LowBal")
	if err != nil {
		t.Fatal(err)
	}
	keyRec := reqJSON(t, env.handler, http.MethodPost, "/api/v1/api-keys", tok2, nil, map[string]any{"name": "lowbal-key"})
	if keyRec.Code != http.StatusCreated {
		t.Fatalf("create key2: %d %s", keyRec.Code, keyRec.Body.String())
	}
	var key2 struct {
		Key string `json:"key"`
	}
	_ = json.Unmarshal(keyRec.Body.Bytes(), &key2)

	wallet2, err := env.ledger.Credit(ctx, billing.CreditInput{
		WorkspaceID: env.wsID, AppID: env.appID, UserID: u2.UserID,
		AmountNanoUSD: 2_000_000, IdempotencyKey: "lowbal-seed",
	})
	if err != nil {
		t.Fatal(err)
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Usage = 1000*3e9/1e6 + 200*10e9/1e6 = 3_000_000 + 2_000_000 = 5_000_000 nano-USD ($0.005)
		_, _ = io.WriteString(w, `{"id":"chatcmpl-uc","object":"chat.completion","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1000,"completion_tokens":200}}`)
	}))
	defer upstream.Close()

	provID := createProvider(t, env, "uc-prov", "openai", upstream.URL, "sk-uc")
	capID := createCapability(t, env, map[string]any{
		"kind":                  "model",
		"slug":                  "uc-model",
		"name":                  "Undercollection Model",
		"unit_price_nano_usd":   1_000_000,
		"input_price_nano_usd":  3_000_000_000,
		"output_price_nano_usd": 10_000_000_000,
	})
	createRoute(t, env, capID, provID, "uc-up", "/v1/chat/completions", 10)

	rec := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", key2.Key, nil, map[string]any{
		"model":    "uc-model",
		"messages": []map[string]string{{"role": "user", "content": "overage"}},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on capped overage, got %d %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-SoloAPI-Charge-Nano-USD"); got != "2000000" {
		t.Fatalf("X-SoloAPI-Charge-Nano-USD = %q, want 2000000", got)
	}
	if got := rec.Header().Get("X-SoloAPI-Undercollected-Nano-USD"); got != "3000000" {
		t.Fatalf("X-SoloAPI-Undercollected-Nano-USD = %q, want 3000000", got)
	}

	gotW, err := env.ledger.GetWallet(ctx, env.wsID, env.appID, u2.UserID)
	if err != nil || gotW.BalanceNanoUSD != 0 || gotW.ReservedNanoUSD != 0 {
		t.Fatalf("expected 0 balance/reserved, got %+v err=%v", gotW, err)
	}
	if err := env.ledger.ReconcileWallet(ctx, wallet2.ID); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	var intended, actual, undercollected int64
	if err := env.pool.QueryRow(ctx, `
		SELECT intended_charge_nano_usd, actual_nano_usd, undercollected_nano_usd
		FROM wallet_holds WHERE wallet_id = $1
	`, wallet2.ID).Scan(&intended, &actual, &undercollected); err != nil {
		t.Fatalf("query hold undercollection: %v", err)
	}
	if intended != 5_000_000 || actual != 2_000_000 || undercollected != 3_000_000 {
		t.Fatalf("unexpected wallet_hold undercollection: intended=%d actual=%d undercollected=%d", intended, actual, undercollected)
	}

	logCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	env.logger.Close(logCtx)

	var logCharge, logUnder int64
	if err := env.pool.QueryRow(ctx, `
		SELECT charge_nano_usd, undercollected_nano_usd
		FROM request_logs WHERE user_id = $1
	`, u2.UserID).Scan(&logCharge, &logUnder); err != nil {
		t.Fatalf("query request_logs undercollection: %v", err)
	}
	if logCharge != 2_000_000 || logUnder != 3_000_000 {
		t.Fatalf("unexpected request_logs undercollection: charge=%d undercollected=%d", logCharge, logUnder)
	}
}

func TestGatewayCostKnownTracksProcurementPricing(t *testing.T) {
	env := setupGatewayEnv(t)
	ctx := context.Background()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-ck","object":"chat.completion","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1000,"completion_tokens":500}}`)
	}))
	defer upstream.Close()

	provID := createProvider(t, env, "ck-prov", "openai", upstream.URL, "sk-ck")

	unpriced := createCapability(t, env, map[string]any{
		"kind": "model", "slug": "ck-unpriced", "name": "Unpriced",
		"input_price_nano_usd": 2_000_000_000, "output_price_nano_usd": 4_000_000_000,
	})
	createRoute(t, env, unpriced, provID, "up", "/v1/chat/completions", 10)

	priced := createCapability(t, env, map[string]any{
		"kind": "model", "slug": "ck-priced", "name": "Priced",
		"input_price_nano_usd": 2_000_000_000, "output_price_nano_usd": 4_000_000_000,
	})
	createRouteWithPricing(t, env, priced, provID, "up", "/v1/chat/completions", "openai_chat", 1_000_000_000, 2_000_000_000, 10, 100)

	for _, tc := range []struct{ slug, reqID string }{
		{"ck-unpriced", "ck-req-unpriced"},
		{"ck-priced", "ck-req-priced"},
	} {
		rec := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, map[string]string{"X-Request-Id": tc.reqID}, map[string]any{
			"model": tc.slug, "messages": []map[string]string{{"role": "user", "content": "hi"}},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.slug, rec.Code, rec.Body.String())
		}
	}

	logCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	env.logger.Close(logCtx)

	var unpricedKnown, pricedKnown bool
	var unpricedCost, pricedCost int64
	if err := env.pool.QueryRow(ctx, `SELECT cost_known, cost_nano_usd FROM request_logs WHERE request_id = $1`, "ck-req-unpriced").Scan(&unpricedKnown, &unpricedCost); err != nil {
		t.Fatalf("query unpriced log: %v", err)
	}
	if err := env.pool.QueryRow(ctx, `SELECT cost_known, cost_nano_usd FROM request_logs WHERE request_id = $1`, "ck-req-priced").Scan(&pricedKnown, &pricedCost); err != nil {
		t.Fatalf("query priced log: %v", err)
	}
	if unpricedKnown || unpricedCost != 0 {
		t.Fatalf("expected unpriced capability to log an unknown cost, got known=%v cost=%d", unpricedKnown, unpricedCost)
	}
	if !pricedKnown || pricedCost != 2_000_000 {
		t.Fatalf("expected priced route to log a known cost of 2000000, got known=%v cost=%d", pricedKnown, pricedCost)
	}
}
