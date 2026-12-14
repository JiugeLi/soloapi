package gateway_test

import (
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/migrations"
)

func TestMigration0012UpgradeFrom0011(t *testing.T) {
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

	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`); err != nil {
		t.Fatalf("reset schema: %v", err)
	}

	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatalf("readdir migrations: %v", err)
	}
	var pre []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") && e.Name() < "0012" {
			pre = append(pre, e.Name())
		}
	}
	sort.Strings(pre)
	if len(pre) == 0 {
		t.Fatalf("expected pre-0012 migrations")
	}

	if _, err := pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW())`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	for _, fname := range pre {
		sqlBytes, err := fs.ReadFile(migrations.FS, fname)
		if err != nil {
			t.Fatalf("read %s: %v", fname, err)
		}
		if _, err := pool.Exec(ctx, string(sqlBytes)); err != nil {
			t.Fatalf("exec %s: %v", fname, err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1) ON CONFLICT DO NOTHING`, fname); err != nil {
			t.Fatalf("record %s: %v", fname, err)
		}
	}

	wsID := uuid.New()
	appID := uuid.New()
	userID := uuid.New()
	grantID := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO workspaces (id, slug, name, is_default) VALUES ($1, 'pre12', 'Pre 0012', true)`, wsID); err != nil {
		t.Fatalf("insert ws: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO apps (id, workspace_id, slug, name, kind, is_default) VALUES ($1, $2, 'solomux', 'SoloMux', 'solomux', true)`, appID, wsID); err != nil {
		t.Fatalf("insert app: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, workspace_id, app_id, email, password_hash, display_name) VALUES ($1, $2, $3, 'u@pre12.test', 'hash', 'U')`, userID, wsID, appID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO quota_grants (id, workspace_id, app_id, user_id, name, limit_count) VALUES ($1, $2, $3, $4, 'Pre12 Grant', 5)`, grantID, wsID, appID, userID); err != nil {
		t.Fatalf("insert quota_grant: %v", err)
	}

	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("apply incremental migration 0012+: %v", err)
	}

	var reserved int
	var allowedModels []string
	var isActive bool
	if err := pool.QueryRow(ctx, `SELECT reserved_count, allowed_models, is_active FROM quota_grants WHERE id = $1`, grantID).Scan(&reserved, &allowedModels, &isActive); err != nil {
		t.Fatalf("query upgraded quota_grant: %v", err)
	}
	if reserved != 0 || len(allowedModels) != 0 || !isActive {
		t.Fatalf("unexpected upgraded quota_grant defaults: reserved=%d models=%v active=%v", reserved, allowedModels, isActive)
	}
}

func TestQuotaGrantReserveSettleAndReleaseInGateway(t *testing.T) {
	env, _ := setupMediaGatewayEnv(t)
	ctx := context.Background()

	var failNext atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failNext.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":{"message":"upstream down"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-quota","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":50,"total_tokens":150}}`)
	}))
	defer upstream.Close()

	provID := createProvider(t, env, "quota-prov", "openai", upstream.URL, "sk-quota")
	capID := createCapability(t, env, map[string]any{
		"kind":                  "model",
		"slug":                  "quota-model",
		"name":                  "Quota Model",
		"input_price_nano_usd":  1_000_000_000,
		"output_price_nano_usd": 1_000_000_000,
	})
	createRoute(t, env, capID, provID, "up-quota", "/v1/chat/completions", 10)

	// Drain user's seeded $10 wallet down to $0 so gateway relies purely on quota grant
	if _, err := env.pool.Exec(ctx, `UPDATE wallets SET balance_nano_usd = 0 WHERE id = $1`, env.walletID); err != nil {
		t.Fatalf("zero wallet: %v", err)
	}

	// Grant 2 requests via HTTP
	grantRec := reqJSON(t, env.handler, http.MethodPost, "/api/v1/billing/quota-grants", env.sessToken, nil, map[string]any{
		"name":        "Starter 2 Calls",
		"limit_count": 2,
	})
	if grantRec.Code != http.StatusCreated {
		t.Fatalf("create quota grant: %d %s", grantRec.Code, grantRec.Body.String())
	}

	callBody := map[string]any{
		"model":    "quota-model",
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	}

	// 1. First call succeeds via quota grant
	res1 := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, callBody)
	if res1.Code != http.StatusOK || res1.Header().Get("X-SoloAPI-Billing-Source") != "quota" {
		t.Fatalf("expected 200 with X-SoloAPI-Billing-Source=quota, got %d hdr=%q body=%s", res1.Code, res1.Header().Get("X-SoloAPI-Billing-Source"), res1.Body.String())
	}

	// 2. Second call encounters upstream 500 -> quota hold is released (used stays 1, reserved=0)
	failNext.Store(true)
	res2 := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, callBody)
	if res2.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on upstream failure, got %d %s", res2.Code, res2.Body.String())
	}
	failNext.Store(false)

	listRec1 := reqJSON(t, env.handler, http.MethodGet, "/api/v1/billing/quota-grants", env.sessToken, nil, nil)
	var list1 struct {
		QuotaGrants []billing.QuotaGrant `json:"quota_grants"`
	}
	_ = json.Unmarshal(listRec1.Body.Bytes(), &list1)
	if len(list1.QuotaGrants) != 1 || list1.QuotaGrants[0].UsedCount != 1 || list1.QuotaGrants[0].ReservedCount != 0 {
		t.Fatalf("expected used=1 reserved=0 after failed call release, got %+v", list1.QuotaGrants)
	}

	// 3. Third call consumes remaining 2nd unit of quota grant
	res3 := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, callBody)
	if res3.Code != http.StatusOK || res3.Header().Get("X-SoloAPI-Billing-Source") != "quota" {
		t.Fatalf("expected 200 on second usable quota call, got %d %s", res3.Code, res3.Body.String())
	}

	// 4. Fourth call has 0 quota left and $0 wallet -> rejected 402
	res4 := reqJSON(t, env.handler, http.MethodPost, "/v1/chat/completions", env.apiKey, nil, callBody)
	if res4.Code != http.StatusPaymentRequired {
		t.Fatalf("expected 402 once quota exhausted and $0 balance, got %d %s", res4.Code, res4.Body.String())
	}
}
