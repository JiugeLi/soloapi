package capability_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JiugeLi/soloapi/internal/account"
	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/capability"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/migrations"
)

var capTestMasterKey = []byte("0123456789abcdef0123456789abcdef")

func testDSN() string {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable"
	}
	return dsn
}

func doCapJSON(t *testing.T, h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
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
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func setupCapabilityTestEnv(t *testing.T) (*pgxpool.Pool, *capability.Store, *auth.Service, chi.Router, auth.SetupInitResult) {
	t.Helper()
	ctx := context.Background()
	pool, err := db.Connect(ctx, testDSN())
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
	accHandler := account.NewHandler(pool)
	store := capability.NewStore(pool, capTestMasterKey)

	r := chi.NewRouter()
	r.Use(authSvc.WorkspaceMiddleware)
	authSvc.RegisterRoutes(r)
	accHandler.RegisterRoutes(r, authSvc)
	store.RegisterRoutes(r, authSvc)

	initRes, err := authSvc.SetupInit(ctx, auth.SetupInitInput{
		WorkspaceName: "Cap Test WS",
		WorkspaceSlug: "cap-test-ws",
		Email:         "owner@captest.dev",
		Password:      "StrongPass123!",
	})
	if err != nil {
		t.Fatalf("setup init: %v", err)
	}
	return pool, store, authSvc, r, initRes
}

func TestMigration0010UpgradeFrom0009(t *testing.T) {
	ctx := context.Background()
	pool, err := db.Connect(ctx, testDSN())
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
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") && e.Name() < "0010" {
			pre = append(pre, e.Name())
		}
	}
	sort.Strings(pre)
	if len(pre) == 0 {
		t.Fatalf("expected pre-0010 migrations")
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
	keyID := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO workspaces (id, slug, name, is_default) VALUES ($1, 'pre10', 'Pre 0010', true)`, wsID); err != nil {
		t.Fatalf("insert ws: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO apps (id, workspace_id, slug, name, kind, is_default) VALUES ($1, $2, 'solomux', 'SoloMux', 'solomux', true)`, appID, wsID); err != nil {
		t.Fatalf("insert app: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, workspace_id, app_id, email, password_hash, display_name) VALUES ($1, $2, $3, 'u@pre10.test', 'hash', 'U')`, userID, wsID, appID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO api_keys (id, workspace_id, app_id, user_id, name, key_prefix, key_hash) VALUES ($1, $2, $3, $4, 'pre10-key', 'sk-solo-pre...', 'hash-pre10')`, keyID, wsID, appID, userID); err != nil {
		t.Fatalf("insert api_key: %v", err)
	}

	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("apply incremental migration 0010+: %v", err)
	}

	var expiresAt *time.Time
	var allowedModels []string
	if err := pool.QueryRow(ctx, `SELECT expires_at, allowed_models FROM api_keys WHERE id = $1`, keyID).Scan(&expiresAt, &allowedModels); err != nil {
		t.Fatalf("query upgraded api_key: %v", err)
	}
	if expiresAt != nil {
		t.Fatalf("expected NULL expires_at on upgraded row, got %v", *expiresAt)
	}
	if len(allowedModels) != 0 {
		t.Fatalf("expected empty allowed_models on upgraded row, got %v", allowedModels)
	}
}

func TestProviderProbeCooldownResetAndSecretMasking(t *testing.T) {
	ctx := context.Background()
	pool, store, authSvc, r, initRes := setupCapabilityTestEnv(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.URL.Path == "/v1/models" {
			_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"gpt-probe-1"},{"id":"gpt-probe-2"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"error":{"message":"missing model"}}`)
	}))
	defer upstream.Close()

	rawSecret := "sk-super-secret-value-999-never-leak"

	// 1. Create provider via HTTP and ensure raw secret never leaks
	createRec := doCapJSON(t, r, http.MethodPost, "/api/v1/providers", initRes.Token, map[string]any{
		"slug":     "probe-prov",
		"name":     "Probe Provider",
		"protocol": "openai",
		"base_url": upstream.URL,
		"api_key":  rawSecret,
	})
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create provider: %d %s", createRec.Code, createRec.Body.String())
	}
	if strings.Contains(createRec.Body.String(), rawSecret) {
		t.Fatalf("create provider leaked raw secret in response body")
	}
	var created capability.Provider
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created provider: %v", err)
	}
	if !created.HasSecret || len(created.Credentials) != 1 {
		t.Fatalf("expected has_secret=true and 1 credential metadata entry, got %+v", created)
	}

	// List & Patch must also mask secrets
	listRec := doCapJSON(t, r, http.MethodGet, "/api/v1/providers", initRes.Token, nil)
	if listRec.Code != http.StatusOK || strings.Contains(listRec.Body.String(), rawSecret) {
		t.Fatalf("list providers failed or leaked secret: %d %s", listRec.Code, listRec.Body.String())
	}
	patchRec := doCapJSON(t, r, http.MethodPatch, "/api/v1/providers/"+created.ID.String(), initRes.Token, map[string]any{
		"name": "Probe Provider Renamed",
	})
	if patchRec.Code != http.StatusOK || strings.Contains(patchRec.Body.String(), rawSecret) {
		t.Fatalf("patch provider failed or leaked secret: %d %s", patchRec.Code, patchRec.Body.String())
	}

	// Bind a model + route so ResolveRoutes inspects cooldown state
	capItem, err := store.CreateCapability(ctx, capability.CreateCapabilityInput{
		WorkspaceID:        initRes.WorkspaceID,
		Kind:               "model",
		Slug:               "probe-model",
		Name:               "Probe Model",
		InputPriceNanoUSD:  1_000_000_000,
		OutputPriceNanoUSD: 2_000_000_000,
	})
	if err != nil {
		t.Fatalf("create capability: %v", err)
	}
	if _, err := store.CreateRoute(ctx, capItem.ID, created.ID, "gpt-probe-1", "/v1/chat/completions", 10, 100); err != nil {
		t.Fatalf("create route: %v", err)
	}

	// 2. Mark cooldown -> verify cooldown -> manual reset-cooldown -> healthy
	store.MarkProviderCooldown(ctx, created.ID, 5*time.Minute)
	target, err := store.ResolveRoutes(ctx, initRes.WorkspaceID, initRes.AppID, "model", "probe-model")
	if err != nil || len(target.Candidates) != 1 || !target.Candidates[0].IsCooldown {
		t.Fatalf("expected candidate in cooldown, err=%v candidates=%+v", err, target.Candidates)
	}

	resetRec := doCapJSON(t, r, http.MethodPost, "/api/v1/providers/"+created.ID.String()+"/reset-cooldown", initRes.Token, nil)
	if resetRec.Code != http.StatusOK {
		t.Fatalf("reset cooldown: %d %s", resetRec.Code, resetRec.Body.String())
	}
	var healthStatus string
	var cooldownUntil *time.Time
	if err := pool.QueryRow(ctx, `SELECT health_status, cooldown_until FROM providers WHERE id = $1`, created.ID).Scan(&healthStatus, &cooldownUntil); err != nil {
		t.Fatalf("query provider after reset: %v", err)
	}
	if healthStatus != "healthy" || cooldownUntil != nil {
		t.Fatalf("expected healthy & nil cooldown_until after reset, got status=%q until=%v", healthStatus, cooldownUntil)
	}
	target, err = store.ResolveRoutes(ctx, initRes.WorkspaceID, initRes.AppID, "model", "probe-model")
	if err != nil || target.Candidates[0].IsCooldown {
		t.Fatalf("expected healthy route immediately after reset-cooldown, err=%v cand=%+v", err, target.Candidates[0])
	}

	// 3. Mark cooldown again -> probe restores healthy & discovers models
	store.MarkProviderCooldown(ctx, created.ID, 5*time.Minute)
	probeRec := doCapJSON(t, r, http.MethodPost, "/api/v1/providers/"+created.ID.String()+"/test", initRes.Token, nil)
	if probeRec.Code != http.StatusOK {
		t.Fatalf("test provider: %d %s", probeRec.Code, probeRec.Body.String())
	}
	var probeRes capability.ProviderTestResult
	if err := json.Unmarshal(probeRec.Body.Bytes(), &probeRes); err != nil {
		t.Fatalf("decode probe result: %v", err)
	}
	if !probeRes.OK || len(probeRes.Models) != 2 {
		t.Fatalf("expected probe ok with 2 models, got %+v", probeRes)
	}
	if err := pool.QueryRow(ctx, `SELECT health_status, cooldown_until FROM providers WHERE id = $1`, created.ID).Scan(&healthStatus, &cooldownUntil); err != nil {
		t.Fatalf("query provider after probe: %v", err)
	}
	if healthStatus != "healthy" || cooldownUntil != nil {
		t.Fatalf("expected healthy after probe, got status=%q until=%v", healthStatus, cooldownUntil)
	}

	// 4. Cross-workspace admin must get 403 calling reset-cooldown
	ws2Rec := doCapJSON(t, r, http.MethodPost, "/api/v1/workspaces", initRes.Token, map[string]any{
		"slug": "ws2-cap",
		"name": "WS2",
	})
	if ws2Rec.Code != http.StatusCreated {
		t.Fatalf("create ws2: %d %s", ws2Rec.Code, ws2Rec.Body.String())
	}
	var ws2 struct {
		ID           uuid.UUID `json:"id"`
		SoloMuxAppID uuid.UUID `json:"solomux_app_id"`
	}
	_ = json.Unmarshal(ws2Rec.Body.Bytes(), &ws2)
	ws2Admin, ws2Token, err := authSvc.Register(ctx, ws2.ID, ws2.SoloMuxAppID, "admin2@ws2.dev", "StrongPass123!", "WS2 Admin")
	if err != nil {
		t.Fatalf("register ws2 admin: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role, permissions) VALUES ($1, $2, 'admin', ARRAY['providers:manage']::text[])`, ws2.ID, ws2Admin.UserID); err != nil {
		t.Fatalf("insert ws2 member: %v", err)
	}
	crossRec := doCapJSON(t, r, http.MethodPost, "/api/v1/providers/"+created.ID.String()+"/reset-cooldown", ws2Token, nil)
	if crossRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-workspace reset-cooldown, got %d %s", crossRec.Code, crossRec.Body.String())
	}
}

func TestPricingEditsAndAppBindingsImmediateEffect(t *testing.T) {
	ctx := context.Background()
	_, store, _, r, initRes := setupCapabilityTestEnv(t)

	// Create a second app in the same workspace
	appBRec := doCapJSON(t, r, http.MethodPost, "/api/v1/workspaces/"+initRes.WorkspaceID.String()+"/apps", initRes.Token, map[string]any{
		"slug": "app-b",
		"name": "App B",
	})
	if appBRec.Code != http.StatusCreated {
		t.Fatalf("create app-b: %d %s", appBRec.Code, appBRec.Body.String())
	}
	var appB struct {
		ID uuid.UUID `json:"id"`
	}
	_ = json.Unmarshal(appBRec.Body.Bytes(), &appB)

	prov, err := store.CreateProvider(ctx, capability.CreateProviderInput{
		WorkspaceID: initRes.WorkspaceID,
		Slug:        "price-prov",
		Name:        "Price Provider",
		Protocol:    "openai",
		BaseURL:     "https://example.invalid",
		APIKey:      "sk-price-key",
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	capItem, err := store.CreateCapability(ctx, capability.CreateCapabilityInput{
		WorkspaceID:            initRes.WorkspaceID,
		Kind:                   "model",
		Slug:                   "priced-model",
		Name:                   "Priced Model",
		InputPriceNanoUSD:      1_000_000_000,
		OutputPriceNanoUSD:     2_000_000_000,
		CacheReadPriceNanoUSD:  100_000_000,
		CacheWritePriceNanoUSD: 200_000_000,
	})
	if err != nil {
		t.Fatalf("create capability: %v", err)
	}
	if _, err := store.CreateRoute(ctx, capItem.ID, prov.ID, "up-model", "/v1/chat/completions", 10, 100); err != nil {
		t.Fatalf("create route: %v", err)
	}

	// Warm L1 route cache for both apps
	tA, err := store.ResolveRoutes(ctx, initRes.WorkspaceID, initRes.AppID, "model", "priced-model")
	if err != nil || tA.Capability.InputPriceNanoUSD != 1_000_000_000 {
		t.Fatalf("initial resolve appA: err=%v cap=%+v", err, tA.Capability)
	}
	tB, err := store.ResolveRoutes(ctx, initRes.WorkspaceID, appB.ID, "model", "priced-model")
	if err != nil || tB.Capability.InputPriceNanoUSD != 1_000_000_000 {
		t.Fatalf("initial resolve appB: err=%v cap=%+v", err, tB.Capability)
	}

	// 1. Update capability pricing -> immediately reflected despite cache
	patchCap := doCapJSON(t, r, http.MethodPatch, "/api/v1/capabilities/"+capItem.ID.String(), initRes.Token, map[string]any{
		"input_price_nano_usd":      3_000_000_000,
		"output_price_nano_usd":     4_000_000_000,
		"cache_read_price_nano_usd": 300_000_000,
	})
	if patchCap.Code != http.StatusOK {
		t.Fatalf("patch capability: %d %s", patchCap.Code, patchCap.Body.String())
	}
	tA, err = store.ResolveRoutes(ctx, initRes.WorkspaceID, initRes.AppID, "model", "priced-model")
	if err != nil || tA.Capability.InputPriceNanoUSD != 3_000_000_000 || tA.Capability.OutputPriceNanoUSD != 4_000_000_000 || tA.Capability.CacheReadPriceNanoUSD != 300_000_000 {
		t.Fatalf("expected updated prices immediately, err=%v cap=%+v", err, tA.Capability)
	}

	// 2. Set app price_override on appA -> appA sees override, appB keeps base price
	overrideRec := doCapJSON(t, r, http.MethodPut, "/api/v1/apps/"+initRes.AppID.String()+"/capabilities/"+capItem.ID.String(), initRes.Token, map[string]any{
		"is_allowed": true,
		"price_override": map[string]any{
			"input_price_nano_usd":  500_000_000,
			"output_price_nano_usd": 900_000_000,
		},
	})
	if overrideRec.Code != http.StatusOK {
		t.Fatalf("set app override: %d %s", overrideRec.Code, overrideRec.Body.String())
	}
	tA, err = store.ResolveRoutes(ctx, initRes.WorkspaceID, initRes.AppID, "model", "priced-model")
	if err != nil || tA.Capability.InputPriceNanoUSD != 500_000_000 || tA.Capability.OutputPriceNanoUSD != 900_000_000 || tA.Capability.CacheReadPriceNanoUSD != 300_000_000 {
		t.Fatalf("expected appA price_override applied, err=%v cap=%+v", err, tA.Capability)
	}
	tB, err = store.ResolveRoutes(ctx, initRes.WorkspaceID, appB.ID, "model", "priced-model")
	if err != nil || tB.Capability.InputPriceNanoUSD != 3_000_000_000 || tB.Capability.OutputPriceNanoUSD != 4_000_000_000 {
		t.Fatalf("expected appB unaffected by appA override, err=%v cap=%+v", err, tB.Capability)
	}

	// List app bindings reflects price_override
	listBind := doCapJSON(t, r, http.MethodGet, "/api/v1/apps/"+initRes.AppID.String()+"/capabilities", initRes.Token, nil)
	if listBind.Code != http.StatusOK || !strings.Contains(listBind.Body.String(), "500000000") {
		t.Fatalf("expected binding list with override, got %d %s", listBind.Code, listBind.Body.String())
	}

	// Portal capabilities reflects appA overridden price
	portalRec := doCapJSON(t, r, http.MethodGet, "/api/v1/portal/capabilities", initRes.Token, nil)
	if portalRec.Code != http.StatusOK || !strings.Contains(portalRec.Body.String(), "500000000") {
		t.Fatalf("expected portal capabilities with app override, got %d %s", portalRec.Code, portalRec.Body.String())
	}

	// 3. Deny appA access -> immediate ErrAccessDenied while appB still resolves
	denyRec := doCapJSON(t, r, http.MethodPut, "/api/v1/apps/"+initRes.AppID.String()+"/capabilities/"+capItem.ID.String(), initRes.Token, map[string]any{
		"is_allowed": false,
	})
	if denyRec.Code != http.StatusOK {
		t.Fatalf("deny appA binding: %d %s", denyRec.Code, denyRec.Body.String())
	}
	if _, err := store.ResolveRoutes(ctx, initRes.WorkspaceID, initRes.AppID, "model", "priced-model"); err != capability.ErrAccessDenied {
		t.Fatalf("expected ErrAccessDenied for denied appA, got %v", err)
	}
	if _, err := store.ResolveRoutes(ctx, initRes.WorkspaceID, appB.ID, "model", "priced-model"); err != nil {
		t.Fatalf("expected appB still allowed, got %v", err)
	}
}

func TestProviderConnectionProbes(t *testing.T) {
	_, store, _, _, init := setupCapabilityTestEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1beta/openai/models":
			io.WriteString(w, `{"data":[{"id":"gemini-test"}]}`)
		case "/v1beta/openai/chat/completions":
			w.WriteHeader(400)
		case "/v1beta/openai/responses":
			w.WriteHeader(404)
		case "/mcp", "/events", "/bad":
			if r.Method == "DELETE" {
				if r.URL.Path != "/mcp" || r.Header.Get("Mcp-Session-Id") != "probe-fixture" || r.Header.Get("MCP-Protocol-Version") != "2025-11-25" {
					t.Error("invalid session termination")
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if r.URL.Path == "/mcp" {
				w.Header().Set("Mcp-Session-Id", "probe-fixture")
			}
			if r.Method != "POST" || !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
				t.Error("invalid MCP probe")
			}
			var rpc struct{ Method string }
			if json.NewDecoder(r.Body).Decode(&rpc) != nil || rpc.Method != "initialize" {
				t.Error("expected initialize")
			}
			result := `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25"}}`
			if r.URL.Path == "/events" {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "data: {}\n\ndata: "+result+"\n\n")
				return
			}
			if r.URL.Path == "/bad" {
				io.WriteString(w, `{"jsonrpc":"2.0","id":1,"error":{"code":-32601}}`)
				return
			}
			io.WriteString(w, result)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	for _, path := range []string{"mcp", "events", "bad", "v1beta/openai"} {
		protocol := "mcp"
		if path == "v1beta/openai" {
			protocol = "openai"
		}
		p, err := store.CreateProvider(ctx, capability.CreateProviderInput{WorkspaceID: init.WorkspaceID, Slug: strings.ReplaceAll(path, "/", "-"), Name: path, BaseURL: srv.URL + "/" + path, Protocol: protocol, APIKey: uuid.NewString()})
		if err != nil {
			t.Fatal(err)
		}
		result, err := store.TestProvider(ctx, init.WorkspaceID, p.ID)
		if err != nil || result.OK != (path != "bad") {
			t.Fatalf("probe %s: %v %v", path, result.OK, err)
		}
		if protocol == "openai" && (len(result.Models) != 1 || result.Models[0] != "gemini-test" || strings.Join(result.DetectedProtocols, ",") != "openai_chat") {
			t.Fatal("wrong Gemini catalog or protocol")
		}
	}
}
