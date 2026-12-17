package account_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/account"
	"github.com/JiugeLi/soloapi/internal/analytics"
	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/capability"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/internal/gateway"
	"github.com/JiugeLi/soloapi/migrations"
)

func TestSampleAppEndToEndRuntimeAndGatewayAttribution(t *testing.T) {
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

	key := []byte("0123456789abcdef0123456789abcdef")
	authSvc := auth.NewService(pool)
	ledger := billing.NewLedger(pool)
	acc := account.NewHandler(pool)
	rt := account.NewRuntimeHandler(pool, authSvc, ledger)
	capStore := capability.NewStore(pool, key)
	writer := analytics.NewWriter(pool)
	gw := gateway.NewHandler(pool, capStore, ledger, writer, key)

	r := chi.NewRouter()
	r.Use(authSvc.WorkspaceMiddleware)
	authSvc.RegisterRoutes(r)
	ledger.RegisterRoutes(r, authSvc)
	acc.RegisterRoutes(r, authSvc)
	rt.RegisterRoutes(r)
	capStore.RegisterRoutes(r, authSvc)
	writer.RegisterRoutes(r, authSvc)
	gw.RegisterRoutes(r, authSvc)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-sample","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"sample response"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":500,"total_tokens":1500}}`)
	}))
	defer upstream.Close()

	// 1. Setup workspace + owner, provider, capability, route
	initRec := doJSON(t, r, http.MethodPost, "/api/v1/setup/init", "default.local", "", map[string]any{
		"workspace_name": "Sample WS",
		"workspace_slug": "sample-ws",
		"email":          "owner@sample.test",
		"password":       "StrongPass123!",
		"display_name":   "Owner",
	})
	if initRec.Code != http.StatusCreated {
		t.Fatalf("setup init: %d %s", initRec.Code, initRec.Body.String())
	}
	var initRes auth.SetupInitResult
	_ = json.Unmarshal(initRec.Body.Bytes(), &initRes)

	provRec := doJSON(t, r, http.MethodPost, "/api/v1/providers", "default.local", initRes.Token, map[string]any{
		"slug":     "sample-prov",
		"name":     "Sample Provider",
		"protocol": "openai",
		"base_url": upstream.URL,
		"api_key":  "sk-sample-upstream",
	})
	if provRec.Code != http.StatusCreated {
		t.Fatalf("create provider: %d %s", provRec.Code, provRec.Body.String())
	}
	var prov capability.Provider
	_ = json.Unmarshal(provRec.Body.Bytes(), &prov)

	capRec := doJSON(t, r, http.MethodPost, "/api/v1/capabilities", "default.local", initRes.Token, map[string]any{
		"kind":                  "model",
		"slug":                  "sample-model",
		"name":                  "Sample Model",
		"input_price_nano_usd":  1_000_000_000, // 1000 tokens -> 1_000_000 nano-USD
		"output_price_nano_usd": 2_000_000_000, // 500 tokens -> 1_000_000 nano-USD
	})
	if capRec.Code != http.StatusCreated {
		t.Fatalf("create capability: %d %s", capRec.Code, capRec.Body.String())
	}
	var capItem capability.Capability
	_ = json.Unmarshal(capRec.Body.Bytes(), &capItem)

	routeRec := doJSON(t, r, http.MethodPost, "/api/v1/capabilities/"+capItem.ID.String()+"/routes", "default.local", initRes.Token, map[string]any{
		"provider_id":    prov.ID.String(),
		"upstream_model": "up-sample-model",
		"upstream_path":  "/v1/chat/completions",
		"priority":       10,
	})
	if routeRec.Code != http.StatusCreated {
		t.Fatalf("create route: %d %s", routeRec.Code, routeRec.Body.String())
	}

	// 2. Create sample SaaS app & rotate runtime token
	createAppRec := doJSON(t, r, http.MethodPost, "/api/v1/workspaces/"+initRes.WorkspaceID.String()+"/apps", "default.local", initRes.Token, map[string]any{
		"slug": "sample-saas",
		"name": "Sample SaaS App",
	})
	if createAppRec.Code != http.StatusCreated {
		t.Fatalf("create app: %d %s", createAppRec.Code, createAppRec.Body.String())
	}
	var appCreated struct {
		ID           uuid.UUID `json:"id"`
		RuntimeToken string    `json:"runtime_token"`
	}
	_ = json.Unmarshal(createAppRec.Body.Bytes(), &appCreated)
	if !strings.HasPrefix(appCreated.RuntimeToken, "rt-solo-") {
		t.Fatalf("expected initial rt-solo- token, got %q", appCreated.RuntimeToken)
	}

	rotRec := doJSON(t, r, http.MethodPost, "/api/v1/workspaces/"+initRes.WorkspaceID.String()+"/apps/"+appCreated.ID.String()+"/rotate-runtime-token", "default.local", initRes.Token, nil)
	if rotRec.Code != http.StatusOK {
		t.Fatalf("rotate runtime token: %d %s", rotRec.Code, rotRec.Body.String())
	}
	var rotRes struct {
		RuntimeToken string `json:"runtime_token"`
	}
	_ = json.Unmarshal(rotRec.Body.Bytes(), &rotRes)
	if rotRes.RuntimeToken == "" || rotRes.RuntimeToken == appCreated.RuntimeToken {
		t.Fatalf("expected new rotated runtime token, got %q", rotRes.RuntimeToken)
	}

	// Old runtime token is rejected (401); new runtime token works (200)
	rtHeadersOld := map[string]string{"X-SoloAPI-App-Id": appCreated.ID.String()}
	oldCfg := doJSONWithHeaders(t, r, http.MethodGet, "/api/v1/app-runtime/config", "default.local", appCreated.RuntimeToken, rtHeadersOld, nil)
	if oldCfg.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for rotated-out runtime token, got %d", oldCfg.Code)
	}
	newCfg := doJSONWithHeaders(t, r, http.MethodGet, "/api/v1/app-runtime/config", "default.local", rotRes.RuntimeToken, rtHeadersOld, nil)
	if newCfg.Code != http.StatusOK || !strings.Contains(newCfg.Body.String(), "sample-model") {
		t.Fatalf("expected 200 runtime config with sample-model, got %d %s", newCfg.Code, newCfg.Body.String())
	}

	// 3. Register & login end-user via app runtime API
	rtReg := doJSONWithHeaders(t, r, http.MethodPost, "/api/v1/app-runtime/auth/register", "default.local", rotRes.RuntimeToken, rtHeadersOld, map[string]any{
		"email":        "enduser@samplesaas.test",
		"password":     "AppUserPass123!",
		"display_name": "App EndUser",
	})
	if rtReg.Code != http.StatusCreated {
		t.Fatalf("runtime register: %d %s", rtReg.Code, rtReg.Body.String())
	}
	var rtRegOut struct {
		User  auth.Principal `json:"user"`
		Token string         `json:"token"`
	}
	_ = json.Unmarshal(rtReg.Body.Bytes(), &rtRegOut)
	if rtRegOut.User.AppID != appCreated.ID {
		t.Fatalf("expected user bound to sample app %s, got %s", appCreated.ID, rtRegOut.User.AppID)
	}

	rtLogin := doJSONWithHeaders(t, r, http.MethodPost, "/api/v1/app-runtime/auth/login", "default.local", rotRes.RuntimeToken, rtHeadersOld, map[string]any{
		"email":    "enduser@samplesaas.test",
		"password": "AppUserPass123!",
	})
	if rtLogin.Code != http.StatusOK {
		t.Fatalf("runtime login: %d %s", rtLogin.Code, rtLogin.Body.String())
	}

	// Both entry points share a normalized counter, isolated from the default App.
	bad := map[string]any{"app_id": appCreated.ID.String(), "email": " ENDUSER@samplesaas.test ", "password": "wrong"}
	for i := 0; i < 5; i++ {
		if got := doJSON(t, r, http.MethodPost, "/api/v1/auth/login", "default.local", "", bad); got.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d", i, got.Code)
		}
	}
	if got := doJSON(t, r, http.MethodPost, "/api/v1/auth/login", "default.local", "", bad); got.Code != http.StatusTooManyRequests {
		t.Fatalf("public limit: %d", got.Code)
	}
	good := map[string]any{"email": "enduser@samplesaas.test", "password": "AppUserPass123!"}
	runtimeLogin := func() int {
		return doJSONWithHeaders(t, r, http.MethodPost, "/api/v1/app-runtime/auth/login", "default.local", rotRes.RuntimeToken, rtHeadersOld, good).Code
	}
	if runtimeLogin() != http.StatusTooManyRequests {
		t.Fatal("runtime bypassed public limit")
	}
	delete(bad, "app_id")
	if got := doJSON(t, r, http.MethodPost, "/api/v1/auth/login", "default.local", "", bad); got.Code != http.StatusUnauthorized {
		t.Fatalf("other app affected: %d", got.Code)
	}
	if _, err := pool.Exec(ctx, `UPDATE login_attempts SET expires_at=now() WHERE app_id=$1`, appCreated.ID); err != nil {
		t.Fatal(err)
	}
	if runtimeLogin() != http.StatusOK {
		t.Fatal("expired limit blocked login")
	}

	// A fresh counter permits exactly five concurrent checks, even for unknown users.
	results := make(chan error, 10)
	for range 10 {
		go func() {
			_, _, err := authSvc.Login(ctx, rtRegOut.User.WorkspaceID, appCreated.ID, "unknown@samplesaas.test", "wrong")
			results <- err
		}()
	}
	counts := map[error]int{}
	for range 10 {
		counts[<-results]++
	}
	if counts[auth.ErrInvalidCredentials] != 5 || counts[auth.ErrLoginLimited] != 5 {
		t.Fatal("concurrent requests did not share the five-attempt limit")
	}

	// 4. Credit $5 to the app end-user wallet & exercise runtime reserve/settle and reserve/release
	creditRec := doJSON(t, r, http.MethodPost, "/api/v1/billing/credit", "default.local", initRes.Token, map[string]any{
		"app_id":          appCreated.ID.String(),
		"user_id":         rtRegOut.User.UserID.String(),
		"amount_nano_usd": 5 * billing.NanoUSDPerUSD,
		"note":            "sample app seed credit",
	})
	if creditRec.Code != http.StatusOK {
		t.Fatalf("credit app user: %d %s", creditRec.Code, creditRec.Body.String())
	}

	resv1 := doJSONWithHeaders(t, r, http.MethodPost, "/api/v1/app-runtime/credits/reserve", "default.local", rotRes.RuntimeToken, rtHeadersOld, map[string]any{
		"user_id":         rtRegOut.User.UserID.String(),
		"amount_nano_usd": 500_000,
		"idempotency_key": "rt-resv-1",
	})
	if resv1.Code != http.StatusCreated {
		t.Fatalf("runtime reserve 1: %d %s", resv1.Code, resv1.Body.String())
	}
	var hold1 billing.WalletHold
	_ = json.Unmarshal(resv1.Body.Bytes(), &hold1)
	settle1 := doJSONWithHeaders(t, r, http.MethodPost, "/api/v1/app-runtime/credits/settle", "default.local", rotRes.RuntimeToken, rtHeadersOld, map[string]any{
		"hold_id":         hold1.ID.String(),
		"actual_nano_usd": 250_000,
		"idempotency_key": "rt-settle-1",
	})
	if settle1.Code != http.StatusOK {
		t.Fatalf("runtime settle 1: %d %s", settle1.Code, settle1.Body.String())
	}

	resv2 := doJSONWithHeaders(t, r, http.MethodPost, "/api/v1/app-runtime/credits/reserve", "default.local", rotRes.RuntimeToken, rtHeadersOld, map[string]any{
		"user_id":         rtRegOut.User.UserID.String(),
		"amount_nano_usd": 500_000,
		"idempotency_key": "rt-resv-2",
	})
	var hold2 billing.WalletHold
	_ = json.Unmarshal(resv2.Body.Bytes(), &hold2)
	rel2 := doJSONWithHeaders(t, r, http.MethodPost, "/api/v1/app-runtime/credits/release", "default.local", rotRes.RuntimeToken, rtHeadersOld, map[string]any{
		"hold_id": hold2.ID.String(),
	})
	if rel2.Code != http.StatusOK {
		t.Fatalf("runtime release 2: %d %s", rel2.Code, rel2.Body.String())
	}

	// 5. Issue API key for app user & invoke gateway /v1/chat/completions -> verify attribution
	keyRec := doJSON(t, r, http.MethodPost, "/api/v1/api-keys", "default.local", rtRegOut.Token, map[string]any{"name": "app-user-key"})
	if keyRec.Code != http.StatusCreated {
		t.Fatalf("create app user api key: %d %s", keyRec.Code, keyRec.Body.String())
	}
	var keyOut struct {
		Key string `json:"key"`
	}
	_ = json.Unmarshal(keyRec.Body.Bytes(), &keyOut)

	chatRec := doJSON(t, r, http.MethodPost, "/v1/chat/completions", "default.local", keyOut.Key, map[string]any{
		"model":    "sample-model",
		"messages": []map[string]any{{"role": "user", "content": "hi from sample app"}},
	})
	if chatRec.Code != http.StatusOK {
		t.Fatalf("gateway chat call: %d %s", chatRec.Code, chatRec.Body.String())
	}

	// Flush async analytics logs before querying
	flushCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	writer.Close(flushCtx)

	wAfter, err := ledger.GetWallet(ctx, initRes.WorkspaceID, appCreated.ID, rtRegOut.User.UserID)
	if err != nil {
		t.Fatalf("get app user wallet: %v", err)
	}
	// $5 seeded - 250_000 runtime settle - (1_000_000 in + 1_000_000 out gateway settle)
	expectedBal := 5*billing.NanoUSDPerUSD - 250_000 - 2_000_000
	if wAfter.BalanceNanoUSD != expectedBal {
		t.Fatalf("expected wallet balance %d, got %d", expectedBal, wAfter.BalanceNanoUSD)
	}

	var logCount int
	var loggedCharge int64
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*), COALESCE(SUM(charge_nano_usd), 0)
		FROM request_logs
		WHERE workspace_id = $1 AND app_id = $2 AND user_id = $3 AND capability_slug = 'sample-model'
	`, initRes.WorkspaceID, appCreated.ID, rtRegOut.User.UserID).Scan(&logCount, &loggedCharge); err != nil {
		t.Fatalf("query request_logs attribution: %v", err)
	}
	if logCount != 1 || loggedCharge != 2_000_000 {
		t.Fatalf("expected 1 attributed request_log with 2_000_000 charge, got count=%d charge=%d", logCount, loggedCharge)
	}

	var ledgerSettleCount int
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM ledger_entries
		WHERE workspace_id = $1 AND app_id = $2 AND user_id = $3 AND entry_type = 'settle'
	`, initRes.WorkspaceID, appCreated.ID, rtRegOut.User.UserID).Scan(&ledgerSettleCount); err != nil || ledgerSettleCount != 2 {
		t.Fatalf("expected 2 settle ledger_entries attributed to sample app, got count=%d err=%v", ledgerSettleCount, err)
	}

	// 6. Disable sample app -> blocks both runtime endpoints & gateway calls
	disRec := doJSON(t, r, http.MethodPatch, "/api/v1/workspaces/"+initRes.WorkspaceID.String()+"/apps/"+appCreated.ID.String(), "default.local", initRes.Token, map[string]any{
		"status": "disabled",
	})
	if disRec.Code != http.StatusOK {
		t.Fatalf("disable sample app: %d %s", disRec.Code, disRec.Body.String())
	}
	cfgDisabled := doJSONWithHeaders(t, r, http.MethodGet, "/api/v1/app-runtime/config", "default.local", rotRes.RuntimeToken, rtHeadersOld, nil)
	if cfgDisabled.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on runtime config for disabled app, got %d", cfgDisabled.Code)
	}
	gwDisabled := doJSON(t, r, http.MethodPost, "/v1/chat/completions", "default.local", keyOut.Key, map[string]any{
		"model":    "sample-model",
		"messages": []map[string]any{{"role": "user", "content": "should fail"}},
	})
	if gwDisabled.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on gateway call for disabled app, got %d", gwDisabled.Code)
	}
}
