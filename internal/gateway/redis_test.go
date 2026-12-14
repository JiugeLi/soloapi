package gateway_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/JiugeLi/soloapi/internal/account"
	"github.com/JiugeLi/soloapi/internal/analytics"
	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/capability"
	"github.com/JiugeLi/soloapi/internal/gateway"
	"github.com/JiugeLi/soloapi/internal/redisx"
)

func TestRedisSharedLimitsCacheCooldownRevocationAndOutageFallback(t *testing.T) {
	env, _ := setupMediaGatewayEnv(t)
	ctx := context.Background()

	var primaryHits atomic.Int32
	var primaryFail atomic.Bool
	var secondaryHits atomic.Int32

	primaryUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryHits.Add(1)
		if primaryFail.Load() {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"error":"primary down"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-p","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"primary-ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":1000,"total_tokens":2000}}`)
	}))
	defer primaryUpstream.Close()

	secondaryUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondaryHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-s","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"secondary-ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":1000,"total_tokens":2000}}`)
	}))
	defer secondaryUpstream.Close()

	primID := createProvider(t, env, "redis-prim", "openai", primaryUpstream.URL, "sk-prim")
	secID := createProvider(t, env, "redis-sec", "openai", secondaryUpstream.URL, "sk-sec")
	capID := createCapability(t, env, map[string]any{
		"kind":                  "model",
		"slug":                  "redis-model",
		"name":                  "Redis Model",
		"input_price_nano_usd":  1_000_000_000, // 1000 tok = 1_000_000 nano-USD
		"output_price_nano_usd": 1_000_000_000, // 1000 tok = 1_000_000 nano-USD (total 2_000_000)
		"routing_strategy":      "priority",
	})
	createRoute(t, env, capID, primID, "up-prim", "/v1/chat/completions", 1)
	createRoute(t, env, capID, secID, "up-sec", "/v1/chat/completions", 10)

	redisURL := os.Getenv("TEST_REDIS_URL")
	var testRedis *redisx.TestServer
	if redisURL == "" {
		testRedis = redisx.StartTestServer(t)
		redisURL = testRedis.URL()
	}

	buildRedisInstance := func(enableRedis bool) (*httptest.Server, *capability.Store) {
		aSvc := auth.NewService(env.pool)
		lgr := billing.NewLedger(env.pool)
		acc := account.NewHandler(env.pool)
		st := capability.NewStore(env.pool, testMasterKey)
		wr := analytics.NewWriter(env.pool)
		t.Cleanup(func() { wr.Close(context.Background()) })
		gw := gateway.NewHandler(env.pool, st, lgr, wr, testMasterKey)

		if enableRedis {
			rc, err := redisx.DialURL(ctx, redisURL)
			if err != nil {
				t.Fatalf("dial redis: %v", err)
			}
			t.Cleanup(func() { _ = rc.Close() })
			st.SetRedis(rc)
			gw.SetRedis(rc)
		}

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
		return srv, st
	}

	httpDo := func(baseURL, method, path, bearer string, body any) (int, []byte) {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req, err := http.NewRequest(method, baseURL+path, &buf)
		if err != nil {
			t.Fatalf("new req: %v", err)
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
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw
	}

	// 1. Single-instance mode without Redis works cleanly.
	singleSrv, _ := buildRedisInstance(false)
	code, _ := httpDo(singleSrv.URL, http.MethodPost, "/v1/chat/completions", env.apiKey, map[string]any{
		"model":    "redis-model",
		"messages": []map[string]string{{"role": "user", "content": "single"}},
	})
	if code != http.StatusOK {
		t.Fatalf("single-instance mode expected 200, got %d", code)
	}

	// 2. Two instances sharing Redis enforce atomic RPM limit across instances.
	instA, _ := buildRedisInstance(true)
	instB, _ := buildRedisInstance(true)

	code, kRaw := httpDo(instA.URL, http.MethodPost, "/api/v1/api-keys", env.sessToken, map[string]any{
		"name":      "rpm-shared-key",
		"rpm_limit": 4,
	})
	if code != http.StatusCreated {
		t.Fatalf("create rpm key: %d %s", code, string(kRaw))
	}
	var kRes struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	_ = json.Unmarshal(kRaw, &kRes)

	for i := 0; i < 4; i++ {
		srv := instA.URL
		if i%2 == 1 {
			srv = instB.URL
		}
		c, b := httpDo(srv, http.MethodPost, "/v1/chat/completions", kRes.Key, map[string]any{
			"model":    "redis-model",
			"messages": []map[string]string{{"role": "user", "content": "hi"}},
		})
		if c != http.StatusOK {
			t.Fatalf("shared rpm request %d expected 200, got %d %s", i, c, string(b))
		}
	}
	code, b := httpDo(instA.URL, http.MethodPost, "/v1/chat/completions", kRes.Key, map[string]any{
		"model":    "redis-model",
		"messages": []map[string]string{{"role": "user", "content": "over-limit"}},
	})
	if code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 5th shared call across A+B, got %d %s", code, string(b))
	}

	// 3. Shared cache invalidation: warm Instance B, update pricing on Instance A -> B uses new price immediately.
	_, _ = httpDo(instB.URL, http.MethodPost, "/v1/chat/completions", env.apiKey, map[string]any{
		"model":    "redis-model",
		"messages": []map[string]string{{"role": "user", "content": "warm-cache"}},
	})
	code, pRaw := httpDo(instA.URL, http.MethodPatch, "/api/v1/capabilities/"+capID, env.sessToken, map[string]any{
		"input_price_nano_usd":  5_000_000_000, // 5x price -> 1000 tok = 5_000_000
		"output_price_nano_usd": 5_000_000_000, // 5x price -> 1000 tok = 5_000_000 (total 10_000_000)
	})
	if code != http.StatusOK {
		t.Fatalf("patch capability: %d %s", code, string(pRaw))
	}

	var beforeBal int64
	_ = env.pool.QueryRow(ctx, `SELECT balance_nano_usd FROM wallets WHERE workspace_id = $1`, env.wsID).Scan(&beforeBal)
	code, _ = httpDo(instB.URL, http.MethodPost, "/v1/chat/completions", env.apiKey, map[string]any{
		"model":    "redis-model",
		"messages": []map[string]string{{"role": "user", "content": "new-price"}},
	})
	if code != http.StatusOK {
		t.Fatalf("call B after price update: %d", code)
	}
	var afterBal int64
	_ = env.pool.QueryRow(ctx, `SELECT balance_nano_usd FROM wallets WHERE workspace_id = $1`, env.wsID).Scan(&afterBal)
	if beforeBal-afterBal != 10_000_000 {
		t.Fatalf("expected Instance B to charge updated 10_000_000 nano-USD immediately via Redis epoch invalidation, charged %d", beforeBal-afterBal)
	}

	// 4. Shared provider cooldown sync & manual reset across instances.
	primaryFail.Store(true)
	secBefore := secondaryHits.Load()
	code, _ = httpDo(instA.URL, http.MethodPost, "/v1/chat/completions", env.apiKey, map[string]any{
		"model":    "redis-model",
		"messages": []map[string]string{{"role": "user", "content": "trigger-cooldown"}},
	})
	if code != http.StatusOK || secondaryHits.Load() != secBefore+1 {
		t.Fatalf("expected failover to secondary on A, code=%d sec=%d", code, secondaryHits.Load())
	}
	primBeforeB := primaryHits.Load()
	primaryFail.Store(false)
	code, _ = httpDo(instB.URL, http.MethodPost, "/v1/chat/completions", env.apiKey, map[string]any{
		"model":    "redis-model",
		"messages": []map[string]string{{"role": "user", "content": "b-sees-cooldown"}},
	})
	if code != http.StatusOK || primaryHits.Load() != primBeforeB {
		t.Fatalf("expected Instance B to skip cooling primary via shared Redis cooldown, code=%d primHits=%d->%d", code, primBeforeB, primaryHits.Load())
	}
	// Reset cooldown on A -> B immediately routes back to healthy primary.
	code, _ = httpDo(instA.URL, http.MethodPost, "/api/v1/providers/"+primID+"/reset-cooldown", env.sessToken, nil)
	if code != http.StatusOK {
		t.Fatalf("reset cooldown: %d", code)
	}
	code, _ = httpDo(instB.URL, http.MethodPost, "/v1/chat/completions", env.apiKey, map[string]any{
		"model":    "redis-model",
		"messages": []map[string]string{{"role": "user", "content": "b-after-reset"}},
	})
	if code != http.StatusOK || primaryHits.Load() != primBeforeB+1 {
		t.Fatalf("expected Instance B to route to primary after cooldown reset, code=%d primHits=%d->%d", code, primBeforeB, primaryHits.Load())
	}

	// 5. Auth revocation remains strictly PostgreSQL-authoritative even with Redis enabled.
	code, _ = httpDo(instA.URL, http.MethodDelete, "/api/v1/api-keys/"+kRes.ID, env.sessToken, nil)
	if code != http.StatusOK {
		t.Fatalf("revoke key: %d", code)
	}
	code, _ = httpDo(instB.URL, http.MethodPost, "/v1/chat/completions", kRes.Key, map[string]any{
		"model":    "redis-model",
		"messages": []map[string]string{{"role": "user", "content": "revoked"}},
	})
	if code != http.StatusUnauthorized {
		t.Fatalf("expected immediate 401 on Instance B for revoked key, got %d", code)
	}

	// 6. Redis outage falls back cleanly without bypassing PostgreSQL hard daily spend limits, then recovers on restart.
	if testRedis != nil {
		// Price is currently 10_000_000 per call; give key daily limit = 10_000_000.
		code, limRaw := httpDo(instA.URL, http.MethodPost, "/api/v1/api-keys", env.sessToken, map[string]any{
			"name":                  "outage-spend-cap",
			"daily_limit_nano_usd":  10_000_000,
			"rpm_limit":             50,
		})
		if code != http.StatusCreated {
			t.Fatalf("create spend-cap key: %d %s", code, string(limRaw))
		}
		var limKey struct {
			Key string `json:"key"`
		}
		_ = json.Unmarshal(limRaw, &limKey)

		testRedis.Stop()

		// First call succeeds during Redis outage using local fallback & single PG ledger.
		code, b = httpDo(instA.URL, http.MethodPost, "/v1/chat/completions", limKey.Key, map[string]any{
			"model":    "redis-model",
			"messages": []map[string]string{{"role": "user", "content": "outage-1"}},
		})
		if code != http.StatusOK {
			t.Fatalf("expected graceful fallback 200 during Redis outage, got %d %s", code, string(b))
		}
		// Second call MUST still hit 402 daily_limit_exceeded enforced by PostgreSQL!
		code, b = httpDo(instB.URL, http.MethodPost, "/v1/chat/completions", limKey.Key, map[string]any{
			"model":    "redis-model",
			"messages": []map[string]string{{"role": "user", "content": "outage-2"}},
		})
		if code != http.StatusPaymentRequired {
			t.Fatalf("expected strict PG daily_limit_exceeded (402) during Redis outage, got %d %s", code, string(b))
		}

		// Restart Redis -> shared atomic RPM limits resume across A & B.
		if err := testRedis.Restart(); err != nil {
			t.Fatalf("restart test redis: %v", err)
		}
		code, recKeyRaw := httpDo(instA.URL, http.MethodPost, "/api/v1/api-keys", env.sessToken, map[string]any{
			"name":      "recovered-rpm-key",
			"rpm_limit": 2,
		})
		if code != http.StatusCreated {
			t.Fatalf("create recovered key: %d %s", code, string(recKeyRaw))
		}
		var recKey struct {
			Key string `json:"key"`
		}
		_ = json.Unmarshal(recKeyRaw, &recKey)

		for i, srv := range []string{instA.URL, instB.URL} {
			c, respBody := httpDo(srv, http.MethodPost, "/v1/chat/completions", recKey.Key, map[string]any{
				"model":    "redis-model",
				"messages": []map[string]string{{"role": "user", "content": "recover"}},
			})
			if c != http.StatusOK {
				t.Fatalf("post-recovery call %d expected 200, got %d %s", i, c, string(respBody))
			}
		}
		c, _ := httpDo(instA.URL, http.MethodPost, "/v1/chat/completions", recKey.Key, map[string]any{
			"model":    "redis-model",
			"messages": []map[string]string{{"role": "user", "content": "recover-429"}},
		})
		if c != http.StatusTooManyRequests {
			t.Fatalf("expected 429 after Redis recovery across A+B, got %d", c)
		}
	}
}
