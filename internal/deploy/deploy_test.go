package deploy_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/account"
	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/internal/deploy"
	"github.com/JiugeLi/soloapi/migrations"
)

var testMasterKey = []byte("0123456789abcdef0123456789abcdef")

func TestCloudflareAppDeployAndRuntimeFlow(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable"
	}
	ctx := context.Background()
	pool, err := db.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect test db: %v", err)
	}
	defer pool.Close()

	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("migrate test db: %v", err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE workspaces CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	// Mock Cloudflare v4 API
	var (
		mu             sync.Mutex
		uploadedMeta   string
		boundHostname  string
		boundWorker    string
	)
	cfMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer cf-secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/accounts/cf_acct_123":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"success":true}`))
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/accounts/cf_acct_123/workers/scripts/"):
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			uploadedMeta = r.FormValue("metadata")
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"success":true}`))
		case r.Method == http.MethodPut && r.URL.Path == "/accounts/cf_acct_123/workers/domains":
			raw, _ := io.ReadAll(r.Body)
			var body struct {
				Hostname string `json:"hostname"`
				Service  string `json:"service"`
			}
			_ = json.Unmarshal(raw, &body)
			mu.Lock()
			boundHostname = body.Hostname
			boundWorker = body.Service
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"success":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer cfMock.Close()

	authSvc := auth.NewService(pool)
	ledger := billing.NewLedger(pool)
	accHandler := account.NewHandler(pool)
	runtimeHandler := account.NewRuntimeHandler(pool, authSvc, ledger)
	deploySvc := deploy.NewService(pool, testMasterKey, "https://soloapi.example.com", deploy.NewHTTPCloudflareClient(cfMock.URL))

	r := chi.NewRouter()
	r.Use(authSvc.WorkspaceMiddleware)
	authSvc.RegisterRoutes(r)
	ledger.RegisterRoutes(r, authSvc)
	accHandler.RegisterRoutes(r, authSvc)
	runtimeHandler.RegisterRoutes(r)
	deploySvc.RegisterRoutes(r, authSvc)

	initRes, err := authSvc.SetupInit(ctx, auth.SetupInitInput{
		WorkspaceName: "Deploy WS",
		WorkspaceSlug: "deploy-ws",
		Email:         "owner@soloapi.dev",
		Password:      "StrongPass123!",
	})
	if err != nil {
		t.Fatalf("setup init: %v", err)
	}

	// Create custom App
	appRec := reqJSON(t, r, http.MethodPost, "/api/v1/workspaces/"+initRes.WorkspaceID.String()+"/apps", initRes.Token, nil, map[string]any{
		"slug": "chatapp",
		"name": "ChatApp",
	})
	if appRec.Code != http.StatusCreated {
		t.Fatalf("create app: %d %s", appRec.Code, appRec.Body.String())
	}
	var app struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(appRec.Body.Bytes(), &app)

	// Add Cloudflare integration
	intRec := reqJSON(t, r, http.MethodPost, "/api/v1/deploy/integrations", initRes.Token, nil, map[string]any{
		"account_id": "cf_acct_123",
		"api_token":  "cf-secret-token",
	})
	if intRec.Code != http.StatusCreated {
		t.Fatalf("create integration: %d %s", intRec.Code, intRec.Body.String())
	}
	var integ struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(intRec.Body.Bytes(), &integ)

	// Deploy App to Cloudflare Workers with custom domain
	depRec := reqJSON(t, r, http.MethodPost, "/api/v1/apps/"+app.ID+"/deployments", initRes.Token, nil, map[string]any{
		"integration_id": integ.ID,
		"worker_name":    "chatapp-prod",
		"custom_domain":  "chat.example.com",
		"version_tag":    "v1.0.0",
	})
	if depRec.Code != http.StatusCreated {
		t.Fatalf("deploy app: %d %s", depRec.Code, depRec.Body.String())
	}
	var dep deploy.AppDeployment
	_ = json.Unmarshal(depRec.Body.Bytes(), &dep)
	if dep.Status != "active" || dep.DeployedURL != "https://chat.example.com" || len(dep.StepsLog) != 4 || dep.RuntimeToken == "" {
		t.Fatalf("unexpected deployment result: %+v", dep)
	}

	mu.Lock()
	meta := uploadedMeta
	host := boundHostname
	svc := boundWorker
	mu.Unlock()
	if !strings.Contains(meta, "SOLOAPI_BASE_URL") || !strings.Contains(meta, "SOLOAPI_APP_ID") || !strings.Contains(meta, dep.RuntimeToken) {
		t.Fatalf("expected runtime bindings injected in worker metadata, got: %s", meta)
	}
	if host != "chat.example.com" || svc != "chatapp-prod" {
		t.Fatalf("unexpected custom domain binding: host=%s svc=%s", host, svc)
	}

	// Verify deployed App uses its SOLOAPI_RUNTIME_TOKEN against /api/v1/app-runtime/*
	rtHeaders := map[string]string{"X-SoloAPI-App-Id": app.ID}
	cfgRec := reqJSON(t, r, http.MethodGet, "/api/v1/app-runtime/config", dep.RuntimeToken, rtHeaders, nil)
	if cfgRec.Code != http.StatusOK || !strings.Contains(cfgRec.Body.String(), `"chatapp"`) {
		t.Fatalf("app-runtime config failed: %d %s", cfgRec.Code, cfgRec.Body.String())
	}

	// Register end-user inside deployed App via runtime API
	regRec := reqJSON(t, r, http.MethodPost, "/api/v1/app-runtime/auth/register", dep.RuntimeToken, rtHeaders, map[string]any{
		"email":    "enduser@chat.example.com",
		"password": "EndUserPass123!",
	})
	if regRec.Code != http.StatusCreated {
		t.Fatalf("app-runtime register failed: %d %s", regRec.Code, regRec.Body.String())
	}
	var regRes struct {
		User struct {
			UserID string `json:"user_id"`
		} `json:"user"`
	}
	_ = json.Unmarshal(regRec.Body.Bytes(), &regRes)

	// Credit end-user $5 and reserve/settle $1.25 via runtime API
	appUUID := dep.AppID
	endUserID := uuid.MustParse(regRes.User.UserID)
	w, err := ledger.Credit(ctx, billing.CreditInput{
		WorkspaceID:    initRes.WorkspaceID,
		AppID:          appUUID,
		UserID:         endUserID,
		AmountNanoUSD:  5 * billing.NanoUSDPerUSD,
		EntryType:      "admin_credit",
		IdempotencyKey: "seed-app-user",
	})
	if err != nil {
		t.Fatalf("credit app user: %v", err)
	}

	resRec := reqJSON(t, r, http.MethodPost, "/api/v1/app-runtime/credits/reserve", dep.RuntimeToken, rtHeaders, map[string]any{
		"user_id":         regRes.User.UserID,
		"amount_nano_usd": 2_000_000_000,
		"idempotency_key": "rt-res-1",
	})
	if resRec.Code != http.StatusCreated {
		t.Fatalf("runtime reserve failed: %d %s", resRec.Code, resRec.Body.String())
	}
	var hold billing.WalletHold
	_ = json.Unmarshal(resRec.Body.Bytes(), &hold)

	setRec := reqJSON(t, r, http.MethodPost, "/api/v1/app-runtime/credits/settle", dep.RuntimeToken, rtHeaders, map[string]any{
		"hold_id":         hold.ID.String(),
		"actual_nano_usd": 1_250_000_000,
		"idempotency_key": "rt-settle-1",
	})
	if setRec.Code != http.StatusOK {
		t.Fatalf("runtime settle failed: %d %s", setRec.Code, setRec.Body.String())
	}

	finalWallet, err := ledger.GetWallet(ctx, initRes.WorkspaceID, appUUID, endUserID)
	if err != nil {
		t.Fatalf("get wallet: %v", err)
	}
	if finalWallet.BalanceNanoUSD != 3_750_000_000 || finalWallet.ReservedNanoUSD != 0 {
		t.Fatalf("unexpected wallet balance: %+v", finalWallet)
	}
	if err := ledger.ReconcileWallet(ctx, w.ID); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
}

func reqJSON(t *testing.T, h http.Handler, method, path, token string, headers map[string]string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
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
