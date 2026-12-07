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
