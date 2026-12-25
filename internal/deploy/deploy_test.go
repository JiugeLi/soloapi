package deploy_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JiugeLi/soloapi/internal/account"
	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/internal/deploy"
	"github.com/JiugeLi/soloapi/migrations"
)

var testMasterKey = []byte("0123456789abcdef0123456789abcdef")

type mockCFState struct {
	mu              sync.Mutex
	verSeq          int
	depSeq          int
	versions        map[string]mockCFVersion
	activeByWorker  map[string]string // workerName -> active versionID
	lastDeployByWkr map[string]string // workerName -> deploymentID
	uploadedMeta    map[string]string // versionID -> metadata JSON
	boundHostname   string
	boundWorker     string
	failUploadCode  atomic.Int32
	failActivate    atomic.Int32
	failVerify      atomic.Int32
	verifyFailOnce  atomic.Int32
	activateGate    chan struct{}
	activateHit     chan struct{}
}

type mockCFVersion struct {
	VersionID string
	Script    string
	Metadata  string
}

func newMockCloudflareServer(t *testing.T, expectedToken string) (*httptest.Server, *mockCFState) {
	t.Helper()
	st := &mockCFState{
		versions:        make(map[string]mockCFVersion),
		activeByWorker:  make(map[string]string),
		lastDeployByWkr: make(map[string]string),
		uploadedMeta:    make(map[string]string),
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/live/") {
			worker := strings.TrimPrefix(r.URL.Path, "/live/")
			st.mu.Lock()
			verID := st.activeByWorker[worker]
			ver := st.versions[verID]
			st.mu.Unlock()
			if verID == "" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"worker":     worker,
				"version_id": ver.VersionID,
				"script":     ver.Script,
			})
			return
		}

		if r.Header.Get("Authorization") != "Bearer "+expectedToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/accounts/") && !strings.Contains(r.URL.Path, "/workers/"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"success":true}`))

		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/versions"):
			if code := int(st.failUploadCode.Load()); code >= 400 {
				w.WriteHeader(code)
				_, _ = w.Write([]byte(`{"success":false,"errors":[{"message":"injected upload failure"}]}`))
				return
			}
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var scriptStr string
			if fh, _, err := r.FormFile("worker.js"); err == nil {
				raw, _ := io.ReadAll(fh)
				fh.Close()
				scriptStr = string(raw)
			}
			metaStr := r.FormValue("metadata")

			st.mu.Lock()
			st.verSeq++
			verID := fmt.Sprintf("ver_%d", st.verSeq)
			st.versions[verID] = mockCFVersion{
				VersionID: verID,
				Script:    scriptStr,
				Metadata:  metaStr,
			}
			st.uploadedMeta[verID] = metaStr
			st.mu.Unlock()

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"result":  map[string]any{"id": verID},
			})

		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/deployments"):
			// Path: /accounts/{id}/workers/scripts/{workerName}/deployments
			parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
			if len(parts) < 6 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			workerName := parts[4]

			st.mu.Lock()
			gate := st.activateGate
			hit := st.activateHit
			st.mu.Unlock()
			if hit != nil {
				select {
				case hit <- struct{}{}:
				default:
				}
			}
			if gate != nil {
				<-gate
			}

			if code := int(st.failActivate.Load()); code >= 400 {
				w.WriteHeader(code)
				_, _ = w.Write([]byte(`{"success":false,"errors":[{"message":"injected activation failure"}]}`))
				return
			}

			var body struct {
				Versions []struct {
					VersionID  string  `json:"version_id"`
					Percentage float64 `json:"percentage"`
				} `json:"versions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Versions) == 0 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			verID := body.Versions[0].VersionID

			st.mu.Lock()
			if _, exists := st.versions[verID]; !exists {
				st.mu.Unlock()
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"success":false,"errors":[{"message":"unknown version_id"}]}`))
				return
			}
			st.depSeq++
			depID := fmt.Sprintf("dep_%d", st.depSeq)
			st.activeByWorker[workerName] = verID
			st.lastDeployByWkr[workerName] = depID
			st.mu.Unlock()

			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"result": map[string]any{
					"id": depID,
					"versions": []map[string]any{
						{"version_id": verID, "percentage": 100},
					},
				},
			})

		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/deployments"):
			if st.verifyFailOnce.Swap(0) > 0 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"success":false,"errors":[{"message":"injected transient verify failure"}]}`))
				return
			}
			if code := int(st.failVerify.Load()); code >= 400 {
				w.WriteHeader(code)
				_, _ = w.Write([]byte(`{"success":false,"errors":[{"message":"injected verify failure"}]}`))
				return
			}
			parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
			if len(parts) < 6 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			workerName := parts[4]
			st.mu.Lock()
			verID := st.activeByWorker[workerName]
			depID := st.lastDeployByWkr[workerName]
			st.mu.Unlock()
			if verID == "" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"result": map[string]any{
					"deployments": []map[string]any{
						{
							"id": depID,
							"versions": []map[string]any{
								{"version_id": verID, "percentage": 100},
							},
						},
					},
				},
			})

		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/workers/domains"):
			raw, _ := io.ReadAll(r.Body)
			var body struct {
				Hostname string `json:"hostname"`
				Service  string `json:"service"`
			}
			_ = json.Unmarshal(raw, &body)
			st.mu.Lock()
			st.boundHostname = body.Hostname
			st.boundWorker = body.Service
			st.mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"success":true}`))

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, st
}

func setupDeployRouter(t *testing.T, cfURL string) (http.Handler, *pgxpool.Pool, *auth.Service, *billing.Ledger) {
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
	runtimeHandler := account.NewRuntimeHandler(pool, authSvc, ledger)
	deploySvc := deploy.NewService(pool, testMasterKey, "https://soloapi.example.com", deploy.NewHTTPCloudflareClient(cfURL))

	r := chi.NewRouter()
	r.Use(authSvc.WorkspaceMiddleware)
	authSvc.RegisterRoutes(r)
	ledger.RegisterRoutes(r, authSvc)
	accHandler.RegisterRoutes(r, authSvc)
	runtimeHandler.RegisterRoutes(r)
	deploySvc.RegisterRoutes(r, authSvc)
	return r, pool, authSvc, ledger
}

func TestMigration0007UpgradeFrom0006(t *testing.T) {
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

	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	if _, err := pool.Exec(ctx, `CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW())`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}

	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	var preMigrations []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") && e.Name() < "0007" {
			preMigrations = append(preMigrations, e.Name())
		}
	}
	sort.Strings(preMigrations)
	for _, fname := range preMigrations {
		raw, err := migrations.FS.ReadFile(fname)
		if err != nil {
			t.Fatalf("read %s: %v", fname, err)
		}
		if _, err := pool.Exec(ctx, string(raw)); err != nil {
			t.Fatalf("apply %s: %v", fname, err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, fname); err != nil {
			t.Fatalf("record %s: %v", fname, err)
		}
	}

	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("upgrade to 0007: %v", err)
	}

	var colCount int
	err = pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM information_schema.columns
		WHERE table_name = 'app_deployments'
		  AND column_name IN ('worker_version_id', 'script_sha256', 'script_content', 'rollback_from_id', 'verified_at')
	`).Scan(&colCount)
	if err != nil || colCount != 5 {
		t.Fatalf("expected all 5 0007 columns on app_deployments, got %d (err=%v)", colCount, err)
	}
	var hasIdx bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('app_deployments_one_inflight_per_app_idx') IS NOT NULL`).Scan(&hasIdx); err != nil || !hasIdx {
		t.Fatalf("expected app_deployments_one_inflight_per_app_idx index, ok=%v err=%v", hasIdx, err)
	}
}

func TestCloudflareAppDeployAndRuntimeFlow(t *testing.T) {
	cfSrv, cfState := newMockCloudflareServer(t, "cf-secret-token")
	r, _, authSvc, ledger := setupDeployRouter(t, cfSrv.URL)
	ctx := context.Background()

	initRes, err := authSvc.SetupInit(ctx, auth.SetupInitInput{
		WorkspaceName: "Deploy WS",
		WorkspaceSlug: "deploy-ws",
		Email:         "owner@soloapi.dev",
		Password:      "StrongPass123!",
	})
	if err != nil {
		t.Fatalf("setup init: %v", err)
	}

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
	if dep.Status != "active" || dep.DeployedURL != "https://chat.example.com" ||
		dep.WorkerVersionID == "" || dep.ScriptSHA256 == "" || dep.VerifiedAt == nil ||
		len(dep.StepsLog) != 5 || dep.RuntimeToken == "" {
		t.Fatalf("unexpected deployment result: %+v", dep)
	}

	cfState.mu.Lock()
	meta := cfState.uploadedMeta[dep.WorkerVersionID]
	host := cfState.boundHostname
	svc := cfState.boundWorker
	cfState.mu.Unlock()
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

func TestCloudflareRollbackCycleFailureAndConcurrency(t *testing.T) {
	cfSrv, cfState := newMockCloudflareServer(t, "cf-secret-token")
	r, _, authSvc, _ := setupDeployRouter(t, cfSrv.URL)
	ctx := context.Background()

	initRes, err := authSvc.SetupInit(ctx, auth.SetupInitInput{
		WorkspaceName: "Rollback WS",
		WorkspaceSlug: "rollback-ws",
		Email:         "owner@soloapi.dev",
		Password:      "StrongPass123!",
	})
	if err != nil {
		t.Fatalf("setup init: %v", err)
	}

	// Second isolated workspace + admin user to verify cross-workspace rollback rejection
	ws2Rec := reqJSON(t, r, http.MethodPost, "/api/v1/workspaces", initRes.Token, nil, map[string]any{
		"slug":          "other-ws",
		"name":          "Other WS",
		"custom_domain": "other-rb.soloapi.test",
	})
	if ws2Rec.Code != http.StatusCreated {
		t.Fatalf("create ws2: %d", ws2Rec.Code)
	}
	var ws2 struct {
		ID           string `json:"id"`
		SoloMuxAppID string `json:"solomux_app_id"`
	}
	_ = json.Unmarshal(ws2Rec.Body.Bytes(), &ws2)
	_, ws2Tok, err := authSvc.Register(ctx, uuid.MustParse(ws2.ID), uuid.MustParse(ws2.SoloMuxAppID), "ws2@test.dev", "UserPass123!", "WS2")
	if err != nil {
		t.Fatalf("register ws2 user: %v", err)
	}
	// Make ws2 user owner of WS2 via workspace_members? First let system owner invite & accept or just verify another workspace owner cannot roll back WS1 deployment.
	ws2OwnerID, _, err := authSvc.Register(ctx, uuid.MustParse(ws2.ID), uuid.MustParse(ws2.SoloMuxAppID), "ws2owner@test.dev", "UserPass123!", "WS2 Owner")
	if err != nil {
		t.Fatalf("register ws2 owner: %v", err)
	}
	invRec := reqJSON(t, r, http.MethodPost, "/api/v1/workspaces/"+ws2.ID+"/invitations", initRes.Token, nil, map[string]any{
		"email": "ws2owner@test.dev",
		"role":  "admin",
	})
	if invRec.Code != http.StatusCreated {
		t.Fatalf("invite ws2 owner: %d %s", invRec.Code, invRec.Body.String())
	}
	var invOut struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(invRec.Body.Bytes(), &invOut)
	_, ws2AdminTok, err := authSvc.Login(ctx, uuid.MustParse(ws2.ID), uuid.MustParse(ws2.SoloMuxAppID), "ws2owner@test.dev", "UserPass123!")
	if err != nil {
		t.Fatalf("login ws2 admin: %v", err)
	}
	_ = ws2OwnerID
	_ = ws2Tok
	if accRec := reqJSON(t, r, http.MethodPost, "/api/v1/workspace-invitations/accept", ws2AdminTok, nil, map[string]any{"token": invOut.Token}); accRec.Code != http.StatusOK {
		t.Fatalf("accept ws2 invite: %d %s", accRec.Code, accRec.Body.String())
	}

	appRec := reqJSON(t, r, http.MethodPost, "/api/v1/workspaces/"+initRes.WorkspaceID.String()+"/apps", initRes.Token, nil, map[string]any{
		"slug": "workerapp",
		"name": "Worker App",
	})
	if appRec.Code != http.StatusCreated {
		t.Fatalf("create app: %d %s", appRec.Code, appRec.Body.String())
	}
	var app struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(appRec.Body.Bytes(), &app)

	intRec := reqJSON(t, r, http.MethodPost, "/api/v1/deploy/integrations", initRes.Token, nil, map[string]any{
		"account_id": "cf_acct_rb",
		"api_token":  "cf-secret-token",
	})
	if intRec.Code != http.StatusCreated {
		t.Fatalf("create integration: %d %s", intRec.Code, intRec.Body.String())
	}
	var integ struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(intRec.Body.Bytes(), &integ)

	fetchLive := func(worker string) (string, string) {
		resp, err := http.Get(cfSrv.URL + "/live/" + worker)
		if err != nil {
			t.Fatalf("get live: %v", err)
		}
		defer resp.Body.Close()
		var out struct {
			VersionID string `json:"version_id"`
			Script    string `json:"script"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out.VersionID, out.Script
	}

	// Deploy A -> live version is ver_1
	recA := reqJSON(t, r, http.MethodPost, "/api/v1/apps/"+app.ID+"/deployments", initRes.Token, nil, map[string]any{
		"integration_id": integ.ID,
		"worker_name":    "myworker",
		"version_tag":    "v1.0.0",
		"worker_script":  `export default { fetch: () => new Response("A") }`,
	})
	if recA.Code != http.StatusCreated {
		t.Fatalf("deploy A: %d %s", recA.Code, recA.Body.String())
	}
	var depA deploy.AppDeployment
	_ = json.Unmarshal(recA.Body.Bytes(), &depA)
	liveVer, liveScript := fetchLive("myworker")
	if liveVer != depA.WorkerVersionID || !strings.Contains(liveScript, `"A"`) {
		t.Fatalf("expected live ver A=%s script A, got ver=%s script=%s", depA.WorkerVersionID, liveVer, liveScript)
	}

	// Deploy B -> live version is ver_2; DB marks A='rolled_back', B='active'
	recB := reqJSON(t, r, http.MethodPost, "/api/v1/apps/"+app.ID+"/deployments", initRes.Token, nil, map[string]any{
		"integration_id": integ.ID,
		"worker_name":    "myworker",
		"version_tag":    "v2.0.0",
		"worker_script":  `export default { fetch: () => new Response("B") }`,
	})
	if recB.Code != http.StatusCreated {
		t.Fatalf("deploy B: %d %s", recB.Code, recB.Body.String())
	}
	var depB deploy.AppDeployment
	_ = json.Unmarshal(recB.Body.Bytes(), &depB)
	liveVer, liveScript = fetchLive("myworker")
	if liveVer != depB.WorkerVersionID || !strings.Contains(liveScript, `"B"`) {
		t.Fatalf("expected live ver B=%s script B, got ver=%s script=%s", depB.WorkerVersionID, liveVer, liveScript)
	}

	// Failed deployment C -> cannot rollback to C (400)
	cfState.failUploadCode.Store(http.StatusServiceUnavailable)
	recC := reqJSON(t, r, http.MethodPost, "/api/v1/apps/"+app.ID+"/deployments", initRes.Token, nil, map[string]any{
		"integration_id": integ.ID,
		"worker_name":    "myworker",
		"version_tag":    "v3.0.0-bad",
	})
	if recC.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on failed deploy C, got %d", recC.Code)
	}
	var failC struct {
		Deployment deploy.AppDeployment `json:"deployment"`
	}
	_ = json.Unmarshal(recC.Body.Bytes(), &failC)
	cfState.failUploadCode.Store(0)

	rbFailedRec := reqJSON(t, r, http.MethodPost, "/api/v1/deployments/"+failC.Deployment.ID.String()+"/rollback", initRes.Token, nil, nil)
	if rbFailedRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting failed deployment rollback, got %d %s", rbFailedRec.Code, rbFailedRec.Body.String())
	}

	// Rolling back to currently active B -> 409 already_active
	rbActiveRec := reqJSON(t, r, http.MethodPost, "/api/v1/deployments/"+depB.ID.String()+"/rollback", initRes.Token, nil, nil)
	if rbActiveRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 rejecting active deployment rollback, got %d %s", rbActiveRec.Code, rbActiveRec.Body.String())
	}

	// Cross-workspace rollback by WS2 admin MUST be rejected (403)
	if crossRec := reqJSON(t, r, http.MethodPost, "/api/v1/deployments/"+depA.ID.String()+"/rollback", ws2AdminTok, nil, nil); crossRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 cross-workspace rollback rejection, got %d %s", crossRec.Code, crossRec.Body.String())
	}

	// Rollback A -> B -> A: remote Cloudflare switches back to A, DB A='active' with rollback_from_id=B
	rbARec := reqJSON(t, r, http.MethodPost, "/api/v1/deployments/"+depA.ID.String()+"/rollback", initRes.Token, nil, nil)
	if rbARec.Code != http.StatusOK {
		t.Fatalf("rollback to A: %d %s", rbARec.Code, rbARec.Body.String())
	}
	var rbA deploy.AppDeployment
	_ = json.Unmarshal(rbARec.Body.Bytes(), &rbA)
	if rbA.Status != "active" || rbA.VerifiedAt == nil || rbA.RollbackFromID == nil || *rbA.RollbackFromID != depB.ID {
		t.Fatalf("unexpected rollback A state: %+v", rbA)
	}
	liveVer, liveScript = fetchLive("myworker")
	if liveVer != depA.WorkerVersionID || !strings.Contains(liveScript, `"A"`) {
		t.Fatalf("expected remote Cloudflare live A after rollback, got ver=%s script=%s", liveVer, liveScript)
	}

	// Provider failure during rollback to B -> returns 502, remote & DB stay A='active', B='rolled_back' with error_message; retry succeeds!
	cfState.failActivate.Store(http.StatusServiceUnavailable)
	rbFailB := reqJSON(t, r, http.MethodPost, "/api/v1/deployments/"+depB.ID.String()+"/rollback", initRes.Token, nil, nil)
	if rbFailB.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on Cloudflare activation failure, got %d %s", rbFailB.Code, rbFailB.Body.String())
	}
	liveVer, _ = fetchLive("myworker")
	if liveVer != depA.WorkerVersionID {
		t.Fatalf("expected remote still on A after failed rollback, got %s", liveVer)
	}

	listRec := reqJSON(t, r, http.MethodGet, "/api/v1/apps/"+app.ID+"/deployments", initRes.Token, nil, nil)
	var listRes struct {
		Deployments []deploy.AppDeployment `json:"deployments"`
	}
	_ = json.Unmarshal(listRec.Body.Bytes(), &listRes)
	for _, item := range listRes.Deployments {
		if item.ID == depA.ID && item.Status != "active" {
			t.Fatalf("expected depA to remain active after failed rollback, got %s", item.Status)
		}
		if item.ID == depB.ID && (item.Status != "rolled_back" || item.ErrorMessage == "") {
			t.Fatalf("expected depB rolled_back with error_message after failure, got %+v", item)
		}
	}

	// Retry rollback to B after Cloudflare recovers -> succeeds!
	cfState.failActivate.Store(0)
	rbBRec := reqJSON(t, r, http.MethodPost, "/api/v1/deployments/"+depB.ID.String()+"/rollback", initRes.Token, nil, nil)
	if rbBRec.Code != http.StatusOK {
		t.Fatalf("retry rollback to B: %d %s", rbBRec.Code, rbBRec.Body.String())
	}
	liveVer, _ = fetchLive("myworker")
	if liveVer != depB.WorkerVersionID {
		t.Fatalf("expected live version B after retry, got %s", liveVer)
	}

	// Concurrent rollback guard: hold first rollback in Cloudflare activate, second gets 409 conflict
	gate := make(chan struct{})
	hit := make(chan struct{}, 1)
	cfState.mu.Lock()
	cfState.activateGate = gate
	cfState.activateHit = hit
	cfState.mu.Unlock()

	var (
		wg       sync.WaitGroup
		firstRes *httptest.ResponseRecorder
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		firstRes = reqJSON(t, r, http.MethodPost, "/api/v1/deployments/"+depA.ID.String()+"/rollback", initRes.Token, nil, nil)
	}()

	<-hit
	secondRes := reqJSON(t, r, http.MethodPost, "/api/v1/deployments/"+depA.ID.String()+"/rollback", initRes.Token, nil, nil)
	if secondRes.Code != http.StatusConflict {
		close(gate)
		wg.Wait()
		t.Fatalf("expected 409 on concurrent rollback, got %d %s", secondRes.Code, secondRes.Body.String())
	}

	close(gate)
	wg.Wait()
	cfState.mu.Lock()
	cfState.activateGate = nil
	cfState.activateHit = nil
	cfState.mu.Unlock()

	if firstRes == nil || firstRes.Code != http.StatusOK {
		t.Fatalf("expected first rollback to succeed (200), got %v", firstRes)
	}
	liveVer, _ = fetchLive("myworker")
	if liveVer != depA.WorkerVersionID {
		t.Fatalf("expected final live version A, got %s", liveVer)
	}
}

func TestDeploymentRuntimeTokenSurvivesFailureAndRestoresOnRollback(t *testing.T) {
	cfSrv, cfState := newMockCloudflareServer(t, "cf-secret-token")
	r, _, authSvc, _ := setupDeployRouter(t, cfSrv.URL)
	ctx := context.Background()

	initRes, err := authSvc.SetupInit(ctx, auth.SetupInitInput{
		WorkspaceName: "Token WS",
		WorkspaceSlug: "token-ws",
		Email:         "owner@soloapi.dev",
		Password:      "StrongPass123!",
	})
	if err != nil {
		t.Fatalf("setup init: %v", err)
	}

	appRec := reqJSON(t, r, http.MethodPost, "/api/v1/workspaces/"+initRes.WorkspaceID.String()+"/apps", initRes.Token, nil, map[string]any{
		"slug": "tokenapp",
		"name": "Token App",
	})
	if appRec.Code != http.StatusCreated {
		t.Fatalf("create app: %d %s", appRec.Code, appRec.Body.String())
	}
	var app struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(appRec.Body.Bytes(), &app)

	intRec := reqJSON(t, r, http.MethodPost, "/api/v1/deploy/integrations", initRes.Token, nil, map[string]any{
		"account_id": "cf_acct_token",
		"api_token":  "cf-secret-token",
	})
	if intRec.Code != http.StatusCreated {
		t.Fatalf("create integration: %d %s", intRec.Code, intRec.Body.String())
	}
	var integ struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(intRec.Body.Bytes(), &integ)

	rtHeaders := map[string]string{"X-SoloAPI-App-Id": app.ID}
	runtimeStatus := func(tok string) int {
		rec := reqJSON(t, r, http.MethodGet, "/api/v1/app-runtime/config", tok, rtHeaders, nil)
		return rec.Code
	}
	deployApp := func(tag string) (int, deploy.AppDeployment) {
		rec := reqJSON(t, r, http.MethodPost, "/api/v1/apps/"+app.ID+"/deployments", initRes.Token, nil, map[string]any{
			"integration_id": integ.ID,
			"worker_name":    "tokenworker",
			"version_tag":    tag,
			"worker_script":  `export default { fetch: () => new Response("` + tag + `") }`,
		})
		var out deploy.AppDeployment
		if rec.Code == http.StatusCreated {
			_ = json.Unmarshal(rec.Body.Bytes(), &out)
		}
		return rec.Code, out
	}

	codeA, depA := deployApp("v1")
	if codeA != http.StatusCreated || depA.RuntimeToken == "" {
		t.Fatalf("deploy A: code=%d token=%q", codeA, depA.RuntimeToken)
	}
	if st := runtimeStatus(depA.RuntimeToken); st != http.StatusOK {
		t.Fatalf("expected live token A to authenticate, got %d", st)
	}

	codeB, depB := deployApp("v2")
	if codeB != http.StatusCreated || depB.RuntimeToken == "" {
		t.Fatalf("deploy B: code=%d token=%q", codeB, depB.RuntimeToken)
	}
	if st := runtimeStatus(depB.RuntimeToken); st != http.StatusOK {
		t.Fatalf("expected live token B to authenticate, got %d", st)
	}
	if st := runtimeStatus(depA.RuntimeToken); st != http.StatusUnauthorized {
		t.Fatalf("expected superseded token A to be rejected after B went live, got %d", st)
	}

	// B stays live while C is in flight: its token must keep working until C is verified,
	// and a concurrent deploy rejected with 409 must not touch the live token either.
	gate := make(chan struct{})
	hit := make(chan struct{}, 1)
	cfState.mu.Lock()
	cfState.activateGate = gate
	cfState.activateHit = hit
	cfState.mu.Unlock()

	var (
		wg    sync.WaitGroup
		codeC int
		depC  deploy.AppDeployment
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		codeC, depC = deployApp("v3")
	}()
	<-hit
	if st := runtimeStatus(depB.RuntimeToken); st != http.StatusOK {
		close(gate)
		wg.Wait()
		cfState.mu.Lock()
		cfState.activateGate = nil
		cfState.activateHit = nil
		cfState.mu.Unlock()
		t.Fatalf("in-flight deploy revoked the live token B: got %d", st)
	}
	if code, _ := deployApp("v3-conflict"); code != http.StatusConflict {
		close(gate)
		wg.Wait()
		cfState.mu.Lock()
		cfState.activateGate = nil
		cfState.activateHit = nil
		cfState.mu.Unlock()
		t.Fatalf("expected 409 for a concurrent deploy, got %d", code)
	}
	if st := runtimeStatus(depB.RuntimeToken); st != http.StatusOK {
		close(gate)
		wg.Wait()
		cfState.mu.Lock()
		cfState.activateGate = nil
		cfState.activateHit = nil
		cfState.mu.Unlock()
		t.Fatalf("rejected concurrent deploy revoked the live token B: got %d", st)
	}
	close(gate)
	wg.Wait()
	cfState.mu.Lock()
	cfState.activateGate = nil
	cfState.activateHit = nil
	cfState.mu.Unlock()
	if codeC != http.StatusCreated || depC.RuntimeToken == "" {
		t.Fatalf("in-flight deploy C: code=%d token=%q", codeC, depC.RuntimeToken)
	}
	if st := runtimeStatus(depC.RuntimeToken); st != http.StatusOK {
		t.Fatalf("expected live token C to authenticate, got %d", st)
	}
	if st := runtimeStatus(depB.RuntimeToken); st != http.StatusUnauthorized {
		t.Fatalf("expected superseded token B to be rejected after C went live, got %d", st)
	}

	// A failed upload must not revoke the live deployment's runtime token.
	cfState.failUploadCode.Store(http.StatusServiceUnavailable)
	if code, _ := deployApp("v4-upload-fail"); code != http.StatusBadGateway {
		t.Fatalf("expected 502 on upload failure, got %d", code)
	}
	cfState.failUploadCode.Store(0)
	if st := runtimeStatus(depC.RuntimeToken); st != http.StatusOK {
		t.Fatalf("failed upload revoked the live token C: got %d", st)
	}

	// A failed activation must not revoke the live deployment's runtime token either.
	cfState.failActivate.Store(http.StatusServiceUnavailable)
	if code, _ := deployApp("v5-activate-fail"); code != http.StatusBadGateway {
		t.Fatalf("expected 502 on activation failure, got %d", code)
	}
	cfState.failActivate.Store(0)
	if st := runtimeStatus(depC.RuntimeToken); st != http.StatusOK {
		t.Fatalf("failed activation revoked the live token C: got %d", st)
	}

	// Rolling back re-activates A's Worker version, whose binding carries token A.
	if rec := reqJSON(t, r, http.MethodPost, "/api/v1/deployments/"+depA.ID.String()+"/rollback", initRes.Token, nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("rollback to A: %d %s", rec.Code, rec.Body.String())
	}
	if st := runtimeStatus(depA.RuntimeToken); st != http.StatusOK {
		t.Fatalf("expected rolled-back token A to authenticate, got %d", st)
	}
	if st := runtimeStatus(depC.RuntimeToken); st != http.StatusUnauthorized {
		t.Fatalf("expected token C to be rejected after rolling back to A, got %d", st)
	}

	// Rolling forward to C again restores token C.
	if rec := reqJSON(t, r, http.MethodPost, "/api/v1/deployments/"+depC.ID.String()+"/rollback", initRes.Token, nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("rollback to C: %d %s", rec.Code, rec.Body.String())
	}
	if st := runtimeStatus(depC.RuntimeToken); st != http.StatusOK {
		t.Fatalf("expected re-activated token C to authenticate, got %d", st)
	}
	if st := runtimeStatus(depA.RuntimeToken); st != http.StatusUnauthorized {
		t.Fatalf("expected token A to be rejected after returning to C, got %d", st)
	}
}

type verifyFixture struct {
	handler http.Handler
	pool    *pgxpool.Pool
	cfState *mockCFState
	appID   string
	intID   string
	owner   string
}

func newVerifyFixture(t *testing.T, cfURL string, cfState *mockCFState, slug string) *verifyFixture {
	t.Helper()
	r, pool, authSvc, _ := setupDeployRouter(t, cfURL)
	initRes, err := authSvc.SetupInit(context.Background(), auth.SetupInitInput{
		WorkspaceName: "Verify " + slug,
		WorkspaceSlug: slug + "-ws",
		Email:         "owner@" + slug + ".dev",
		Password:      "StrongPass123!",
	})
	if err != nil {
		t.Fatalf("setup init: %v", err)
	}

	appRec := reqJSON(t, r, http.MethodPost, "/api/v1/workspaces/"+initRes.WorkspaceID.String()+"/apps", initRes.Token, nil, map[string]any{
		"slug": slug,
		"name": slug,
	})
	if appRec.Code != http.StatusCreated {
		t.Fatalf("create app: %d %s", appRec.Code, appRec.Body.String())
	}
	var app struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(appRec.Body.Bytes(), &app)

	intRec := reqJSON(t, r, http.MethodPost, "/api/v1/deploy/integrations", initRes.Token, nil, map[string]any{
		"account_id": "cf_acct_" + slug,
		"api_token":  "cf-secret-token",
	})
	if intRec.Code != http.StatusCreated {
		t.Fatalf("create integration: %d %s", intRec.Code, intRec.Body.String())
	}
	var integ struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(intRec.Body.Bytes(), &integ)

	return &verifyFixture{handler: r, pool: pool, cfState: cfState, appID: app.ID, intID: integ.ID, owner: initRes.Token}
}

func (f *verifyFixture) deploy(t *testing.T, tag string) (int, deploy.AppDeployment) {
	t.Helper()
	rec := reqJSON(t, f.handler, http.MethodPost, "/api/v1/apps/"+f.appID+"/deployments", f.owner, nil, map[string]any{
		"integration_id": f.intID,
		"worker_name":    "verifyworker",
		"version_tag":    tag,
		"worker_script":  `export default { fetch: () => new Response("` + tag + `") }`,
	})
	var wrapped struct {
		Deployment deploy.AppDeployment `json:"deployment"`
	}
	if rec.Code == http.StatusCreated {
		var out deploy.AppDeployment
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &wrapped)
	return rec.Code, wrapped.Deployment
}

func (f *verifyFixture) rollback(t *testing.T, depID uuid.UUID) (int, deploy.AppDeployment) {
	t.Helper()
	rec := reqJSON(t, f.handler, http.MethodPost, "/api/v1/deployments/"+depID.String()+"/rollback", f.owner, nil, nil)
	if rec.Code == http.StatusOK {
		var out deploy.AppDeployment
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	var wrapped struct {
		Deployment deploy.AppDeployment `json:"deployment"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &wrapped)
	return rec.Code, wrapped.Deployment
}

func (f *verifyFixture) runtimeStatus(t *testing.T, token string) int {
	t.Helper()
	return reqJSON(t, f.handler, http.MethodGet, "/api/v1/app-runtime/config", token, map[string]string{"X-SoloAPI-App-Id": f.appID}, nil).Code
}

func (f *verifyFixture) liveVersion() string {
	f.cfState.mu.Lock()
	defer f.cfState.mu.Unlock()
	return f.cfState.activeByWorker["verifyworker"]
}

func hasStep(steps []deploy.StepLog, name, status string) bool {
	for _, s := range steps {
		if s.Step == name && s.Status == status {
			return true
		}
	}
	return false
}

func TestDeployVerifyFailureRestoresPreviousActiveVersion(t *testing.T) {
	cfSrv, cfState := newMockCloudflareServer(t, "cf-secret-token")
	f := newVerifyFixture(t, cfSrv.URL, cfState, "verifydeploy")

	codeA, depA := f.deploy(t, "v1")
	if codeA != http.StatusCreated || depA.RuntimeToken == "" {
		t.Fatalf("deploy A: code=%d token=%q", codeA, depA.RuntimeToken)
	}
	if v := f.liveVersion(); v != depA.WorkerVersionID {
		t.Fatalf("deploy A live version: got %s want %s", v, depA.WorkerVersionID)
	}

	// Activation succeeds remotely while every verify_active read fails. Core must not leave
	// the remote Worker on the new version while accepting only the previous runtime token.
	cfState.failVerify.Store(http.StatusServiceUnavailable)
	codeB, depB := f.deploy(t, "v2")
	cfState.failVerify.Store(0)
	if codeB != http.StatusBadGateway || depB.Status != "failed" {
		t.Fatalf("deploy B with verify failure: code=%d status=%s", codeB, depB.Status)
	}
	if v := f.liveVersion(); v != depA.WorkerVersionID {
		t.Fatalf("verify failure left remote active version %s, expected restored previous version %s", v, depA.WorkerVersionID)
	}
	if st := f.runtimeStatus(t, depA.RuntimeToken); st != http.StatusOK {
		t.Fatalf("expected live token A to stay accepted after failed verification, got %d", st)
	}
	if st := f.runtimeStatus(t, depB.RuntimeToken); st != http.StatusUnauthorized {
		t.Fatalf("expected unpublished token B to be rejected, got %d", st)
	}
	if !hasStep(depB.StepsLog, "restore_previous_active", "ok") {
		t.Fatalf("expected restore_previous_active ok step, got %+v", depB.StepsLog)
	}
	if !strings.Contains(depB.ErrorMessage, "retry") {
		t.Fatalf("expected actionable retry message, got %q", depB.ErrorMessage)
	}

	// Retrying after reads recover makes the new deployment live and rotates the token.
	codeC, depC := f.deploy(t, "v3")
	if codeC != http.StatusCreated || depC.RuntimeToken == "" {
		t.Fatalf("retry deploy C: code=%d token=%q", codeC, depC.RuntimeToken)
	}
	if v := f.liveVersion(); v != depC.WorkerVersionID {
		t.Fatalf("retry deploy C did not become the live version, got %s", v)
	}
	if st := f.runtimeStatus(t, depC.RuntimeToken); st != http.StatusOK {
		t.Fatalf("expected token C accepted after retry, got %d", st)
	}
	if st := f.runtimeStatus(t, depA.RuntimeToken); st != http.StatusUnauthorized {
		t.Fatalf("expected token A rejected after retry, got %d", st)
	}

	// A single transient verify read failure is retried and does not keep the old version live.
	cfState.verifyFailOnce.Store(1)
	codeD, depD := f.deploy(t, "v4")
	if codeD != http.StatusCreated || depD.RuntimeToken == "" {
		t.Fatalf("deploy D with one transient verify failure: code=%d token=%q", codeD, depD.RuntimeToken)
	}
	if st := f.runtimeStatus(t, depD.RuntimeToken); st != http.StatusOK {
		t.Fatalf("expected token D accepted after transient verify failure, got %d", st)
	}
	if st := f.runtimeStatus(t, depC.RuntimeToken); st != http.StatusUnauthorized {
		t.Fatalf("expected token C rejected after D went live, got %d", st)
	}
	if left := cfState.verifyFailOnce.Load(); left != 0 {
		t.Fatalf("expected injected transient verify failure to be consumed, left=%d", left)
	}
}

func TestRollbackVerifyFailureRestoresActiveVersion(t *testing.T) {
	cfSrv, cfState := newMockCloudflareServer(t, "cf-secret-token")
	f := newVerifyFixture(t, cfSrv.URL, cfState, "verifyrollback")

	_, depA := f.deploy(t, "v1")
	codeB, depB := f.deploy(t, "v2")
	if codeB != http.StatusCreated || depB.RuntimeToken == "" || f.liveVersion() != depB.WorkerVersionID {
		t.Fatalf("setup deploy B failed: code=%d token=%q live=%s", codeB, depB.RuntimeToken, f.liveVersion())
	}

	// Rollback activation succeeds remotely while verify read fails: the currently active
	// deployment B must remain the remote active version with its token accepted by Core.
	cfState.failVerify.Store(http.StatusServiceUnavailable)
	codeRB, depRB := f.rollback(t, depA.ID)
	cfState.failVerify.Store(0)
	if codeRB != http.StatusBadGateway {
		t.Fatalf("expected 502 when rollback verify fails, got %d", codeRB)
	}
	if v := f.liveVersion(); v != depB.WorkerVersionID {
		t.Fatalf("failed rollback left remote active version %s, expected restored %s", v, depB.WorkerVersionID)
	}
	if st := f.runtimeStatus(t, depB.RuntimeToken); st != http.StatusOK {
		t.Fatalf("expected active token B accepted after failed rollback verification, got %d", st)
	}
	if st := f.runtimeStatus(t, depA.RuntimeToken); st != http.StatusUnauthorized {
		t.Fatalf("expected token A rejected while B stays active, got %d", st)
	}
	if !hasStep(depRB.StepsLog, "rollback_restore_previous", "ok") {
		t.Fatalf("expected rollback_restore_previous ok step, got %+v", depRB.StepsLog)
	}

	// Retrying the rollback once verification reads recover succeeds and restores token A.
	codeOK, _ := f.rollback(t, depA.ID)
	if codeOK != http.StatusOK {
		t.Fatalf("retry rollback to A: code=%d", codeOK)
	}
	if v := f.liveVersion(); v != depA.WorkerVersionID {
		t.Fatalf("expected live version A after retry rollback, got %s", v)
	}
	if st := f.runtimeStatus(t, depA.RuntimeToken); st != http.StatusOK {
		t.Fatalf("expected token A accepted after rollback, got %d", st)
	}
	if st := f.runtimeStatus(t, depB.RuntimeToken); st != http.StatusUnauthorized {
		t.Fatalf("expected token B rejected after rollback, got %d", st)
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

func reqJSONWithContext(t *testing.T, ctx context.Context, h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func (f *verifyFixture) deploymentByTag(t *testing.T, tag string) (deploy.AppDeployment, bool) {
	t.Helper()
	rec := reqJSON(t, f.handler, http.MethodGet, "/api/v1/apps/"+f.appID+"/deployments", f.owner, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list deployments: %d %s", rec.Code, rec.Body.String())
	}
	var wrapped struct {
		Deployments []deploy.AppDeployment `json:"deployments"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &wrapped); err != nil {
		t.Fatalf("decode deployments: %v", err)
	}
	for _, d := range wrapped.Deployments {
		if d.VersionTag == tag {
			return d, true
		}
	}
	return deploy.AppDeployment{}, false
}

func (f *verifyFixture) holdActivation() (gate chan struct{}, hit chan struct{}, stop func()) {
	gate = make(chan struct{})
	hit = make(chan struct{}, 1)
	f.cfState.mu.Lock()
	f.cfState.activateGate = gate
	f.cfState.activateHit = hit
	f.cfState.mu.Unlock()
	stop = func() {
		f.cfState.mu.Lock()
		f.cfState.activateGate = nil
		f.cfState.activateHit = nil
		f.cfState.mu.Unlock()
	}
	return gate, hit, stop
}

func TestClientDisconnectDuringDeployFinishesAndReleasesInflightSlot(t *testing.T) {
	cfSrv, cfState := newMockCloudflareServer(t, "cf-secret-token")
	f := newVerifyFixture(t, cfSrv.URL, cfState, "disconnectdeploy")

	codeA, depA := f.deploy(t, "v1")
	if codeA != http.StatusCreated || depA.RuntimeToken == "" {
		t.Fatalf("deploy A: code=%d token=%q", codeA, depA.RuntimeToken)
	}

	gate, hit, stopGate := f.holdActivation()
	defer stopGate()

	reqCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var rec *httptest.ResponseRecorder
	done := make(chan struct{})
	go func() {
		defer close(done)
		rec = reqJSONWithContext(t, reqCtx, f.handler, http.MethodPost, "/api/v1/apps/"+f.appID+"/deployments", f.owner, map[string]any{
			"integration_id": f.intID,
			"worker_name":    "verifyworker",
			"version_tag":    "v2",
			"worker_script":  `export default { fetch: () => new Response("v2") }`,
		})
	}()
	select {
	case <-hit:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the activation request")
	}
	// The client disconnects while the activation request is in flight.
	cancel()
	close(gate)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("deployment did not finish after the client disconnected")
	}
	if rec.Code != http.StatusCreated {
		t.Fatalf("disconnected deployment response: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var created deploy.AppDeployment
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode deployment response: %v", err)
	}
	if created.RuntimeToken == "" {
		t.Fatal("disconnected deployment did not return its runtime token")
	}

	depB, ok := f.deploymentByTag(t, "v2")
	if !ok {
		t.Fatal("deployment v2 was not recorded")
	}
	if depB.Status == "running" {
		t.Fatalf("client disconnect left the deployment row running and blocking later deploys: %+v", depB)
	}
	if depB.Status != "active" {
		t.Fatalf("expected the disconnected deployment to finish as active, got %s (%s)", depB.Status, depB.ErrorMessage)
	}
	if v := f.liveVersion(); v != depB.WorkerVersionID {
		t.Fatalf("remote active version %s does not match recorded deployment %s", v, depB.WorkerVersionID)
	}
	if st := f.runtimeStatus(t, created.RuntimeToken); st != http.StatusOK {
		t.Fatalf("expected the finished deployment token to be accepted, got %d", st)
	}

	codeC, depC := f.deploy(t, "v3")
	if codeC != http.StatusCreated || depC.RuntimeToken == "" {
		t.Fatalf("follow-up deploy after disconnect: code=%d token=%q", codeC, depC.RuntimeToken)
	}
	if v := f.liveVersion(); v != depC.WorkerVersionID {
		t.Fatalf("follow-up deploy did not become the live version, got %s", v)
	}
	if st := f.runtimeStatus(t, depC.RuntimeToken); st != http.StatusOK {
		t.Fatalf("expected follow-up deployment token accepted, got %d", st)
	}
}

func TestClientDisconnectDuringRollbackFinishes(t *testing.T) {
	cfSrv, cfState := newMockCloudflareServer(t, "cf-secret-token")
	f := newVerifyFixture(t, cfSrv.URL, cfState, "disconnectrollback")

	_, depA := f.deploy(t, "v1")
	codeB, depB := f.deploy(t, "v2")
	if codeB != http.StatusCreated || depB.RuntimeToken == "" || f.liveVersion() != depB.WorkerVersionID {
		t.Fatalf("setup deploy B failed: code=%d token=%q live=%s", codeB, depB.RuntimeToken, f.liveVersion())
	}

	gate, hit, stopGate := f.holdActivation()
	defer stopGate()

	reqCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = reqJSONWithContext(t, reqCtx, f.handler, http.MethodPost, "/api/v1/deployments/"+depA.ID.String()+"/rollback", f.owner, nil)
	}()
	select {
	case <-hit:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the rollback activation request")
	}
	cancel()
	close(gate)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("rollback did not finish after the client disconnected")
	}

	got, ok := f.deploymentByTag(t, "v1")
	if !ok {
		t.Fatal("rollback target v1 was not recorded")
	}
	if got.Status == "rolling_back" {
		t.Fatalf("client disconnect left the rollback stuck in rolling_back and blocking later deploys: %+v", got)
	}
	if got.Status != "active" {
		t.Fatalf("expected rollback target to become active, got %s (%s)", got.Status, got.ErrorMessage)
	}
	prev, ok := f.deploymentByTag(t, "v2")
	if !ok || prev.Status != "rolled_back" {
		t.Fatalf("expected previous deployment v2 to be rolled_back, got %+v (found=%v)", prev, ok)
	}
	if v := f.liveVersion(); v != depA.WorkerVersionID {
		t.Fatalf("remote active version %s does not match rollback target %s", v, depA.WorkerVersionID)
	}
	if st := f.runtimeStatus(t, depA.RuntimeToken); st != http.StatusOK {
		t.Fatalf("expected rolled-back token A accepted, got %d", st)
	}
	if st := f.runtimeStatus(t, depB.RuntimeToken); st != http.StatusUnauthorized {
		t.Fatalf("expected superseded token B rejected, got %d", st)
	}
}

// insertStaleInflightRow simulates a deployment row left in an in-flight state by a
// crashed process or a failed terminal status write: the row was committed, never
// reached a terminal state, and its updated_at predates the bounded operation window.
func (f *verifyFixture) insertStaleInflightRow(t *testing.T, status, tag string, age time.Duration) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := f.pool.Exec(context.Background(), `
		INSERT INTO app_deployments (
			id, app_id, workspace_id, integration_id, worker_name, version_tag,
			script_sha256, script_content, status, error_message, runtime_token_hash, updated_at
		)
		SELECT $1, $2, workspace_id, $3, 'verifyworker', $4, 'sha', 'script', $5, '', '', NOW() - $6 * interval '1 second'
		FROM apps WHERE id = $2
	`, id, f.appID, f.intID, tag, status, int(age/time.Second)); err != nil {
		t.Fatalf("insert stale %s deployment row: %v", status, err)
	}
	return id
}

func (f *verifyFixture) deploymentRow(t *testing.T, id uuid.UUID) (status, errMsg string) {
	t.Helper()
	if err := f.pool.QueryRow(context.Background(), `
		SELECT status, error_message FROM app_deployments WHERE id = $1
	`, id).Scan(&status, &errMsg); err != nil {
		t.Fatalf("read deployment row: %v", err)
	}
	return status, errMsg
}

func TestStaleInflightDeployRowRecoversOnNextDeploy(t *testing.T) {
	cfSrv, cfState := newMockCloudflareServer(t, "cf-secret-token")
	f := newVerifyFixture(t, cfSrv.URL, cfState, "staledeploy")

	_, depA := f.deploy(t, "v1")
	if depA.Status != "active" {
		t.Fatalf("setup deploy v1 failed: %+v", depA)
	}

	// A deploy that died mid-flight leaves its running row behind, holding the
	// one-inflight-per-App index that blocks every later deployment.
	staleID := f.insertStaleInflightRow(t, "running", "crashed", 10*time.Minute)

	codeB, depB := f.deploy(t, "v2")
	if codeB != http.StatusCreated || depB.Status != "active" {
		t.Fatalf("deploy after a crashed deployment: code=%d status=%s err=%s", codeB, depB.Status, depB.ErrorMessage)
	}
	staleStatus, staleErr := f.deploymentRow(t, staleID)
	if staleStatus != "failed" || !strings.Contains(staleErr, "retry the deployment") {
		t.Fatalf("expected stale running row to be marked failed with a retry instruction, got status=%s error=%q", staleStatus, staleErr)
	}
	if v := f.liveVersion(); v != depB.WorkerVersionID {
		t.Fatalf("remote active version %s does not match the follow-up deployment %s", v, depB.WorkerVersionID)
	}
	if st := f.runtimeStatus(t, depB.RuntimeToken); st != http.StatusOK {
		t.Fatalf("expected the recovered deployment token to be accepted, got %d", st)
	}
	if st := f.runtimeStatus(t, depA.RuntimeToken); st != http.StatusUnauthorized {
		t.Fatalf("expected superseded token A rejected, got %d", st)
	}

	// Negative case: a fresh in-flight row committed by another operation must still
	// reject a concurrent deployment instead of being reaped.
	freshID := f.insertStaleInflightRow(t, "running", "concurrent", 0)
	if codeC, _ := f.deploy(t, "v3"); codeC != http.StatusConflict {
		t.Fatalf("deploy during a live in-flight deployment: expected 409, got %d", codeC)
	}
	if status, _ := f.deploymentRow(t, freshID); status != "running" {
		t.Fatalf("live in-flight row must not be reaped, got status=%s", status)
	}
}

func TestStaleRollingBackRowRecoversOnNextRollback(t *testing.T) {
	cfSrv, cfState := newMockCloudflareServer(t, "cf-secret-token")
	f := newVerifyFixture(t, cfSrv.URL, cfState, "stalerollback")

	_, depA := f.deploy(t, "v1")
	codeB, depB := f.deploy(t, "v2")
	if codeB != http.StatusCreated || depB.Status != "active" {
		t.Fatalf("setup deploy v2 failed: code=%d %+v", codeB, depB)
	}

	// Simulate a process crash mid-rollback of v1 after the rolling_back claim committed.
	if _, err := f.pool.Exec(context.Background(), `
		UPDATE app_deployments SET status = 'rolling_back', updated_at = NOW() - interval '10 minutes' WHERE id = $1
	`, depA.ID); err != nil {
		t.Fatalf("mark rollback target rolling_back: %v", err)
	}

	code, got := f.rollback(t, depA.ID)
	if code != http.StatusOK || got.Status != "active" {
		t.Fatalf("rollback after a crashed rollback: code=%d status=%s err=%s", code, got.Status, got.ErrorMessage)
	}
	if v := f.liveVersion(); v != depA.WorkerVersionID {
		t.Fatalf("remote active version %s does not match rollback target %s", v, depA.WorkerVersionID)
	}
	if st := f.runtimeStatus(t, depA.RuntimeToken); st != http.StatusOK {
		t.Fatalf("expected rolled-back token A accepted, got %d", st)
	}
	prev, ok := f.deploymentByTag(t, "v2")
	if !ok || prev.Status != "rolled_back" {
		t.Fatalf("expected v2 rolled_back after the recovered rollback, got %+v (found=%v)", prev, ok)
	}

	// Negative case: a fresh rolling_back claim must still block another rollback.
	if _, err := f.pool.Exec(context.Background(), `
		UPDATE app_deployments SET status = 'rolling_back', updated_at = NOW() WHERE id = $1
	`, depB.ID); err != nil {
		t.Fatalf("mark v2 rolling_back: %v", err)
	}
	if code2, _ := f.rollback(t, depB.ID); code2 != http.StatusConflict {
		t.Fatalf("rollback during a live in-flight rollback: expected 409, got %d", code2)
	}
	if status, _ := f.deploymentRow(t, depB.ID); status != "rolling_back" {
		t.Fatalf("live in-flight row must not be reaped, got status=%s", status)
	}
}

func TestRecoverStaleInflightSweepsOrphanedRows(t *testing.T) {
	cfSrv, cfState := newMockCloudflareServer(t, "cf-secret-token")
	f := newVerifyFixture(t, cfSrv.URL, cfState, "sweepstale")

	svc := deploy.NewService(f.pool, testMasterKey, "https://soloapi.example.com", deploy.NewHTTPCloudflareClient(cfSrv.URL))
	ctx := context.Background()

	staleRun := f.insertStaleInflightRow(t, "running", "crashed-deploy", 10*time.Minute)
	n, err := svc.RecoverStaleInflight(ctx)
	if err != nil || n != 1 {
		t.Fatalf("RecoverStaleInflight running sweep: n=%d err=%v", n, err)
	}
	status, msg := f.deploymentRow(t, staleRun)
	if status != "failed" || !strings.Contains(msg, "retry the deployment") {
		t.Fatalf("expected stale running row failed with retry instruction, got status=%s error=%q", status, msg)
	}
	if n, err := svc.RecoverStaleInflight(ctx); err != nil || n != 0 {
		t.Fatalf("repeated sweep must be a no-op: n=%d err=%v", n, err)
	}

	staleRB := f.insertStaleInflightRow(t, "rolling_back", "crashed-rollback", 10*time.Minute)
	n, err = svc.RecoverStaleInflight(ctx)
	if err != nil || n != 1 {
		t.Fatalf("RecoverStaleInflight rollback sweep: n=%d err=%v", n, err)
	}
	status, msg = f.deploymentRow(t, staleRB)
	if status != "rolled_back" || !strings.Contains(msg, "retry the rollback") {
		t.Fatalf("expected stale rolling_back row returned to rolled_back, got status=%s error=%q", status, msg)
	}

	fresh := f.insertStaleInflightRow(t, "running", "concurrent", 0)
	if n, err := svc.RecoverStaleInflight(ctx); err != nil || n != 0 {
		t.Fatalf("sweep must not touch a live in-flight row: n=%d err=%v", n, err)
	}
	if status, _ := f.deploymentRow(t, fresh); status != "running" {
		t.Fatalf("live in-flight row must not be reaped, got status=%s", status)
	}
}

func (f *verifyFixture) appRuntimeTokenHash(t *testing.T) string {
	t.Helper()
	var hash string
	if err := f.pool.QueryRow(context.Background(), `
		SELECT COALESCE(runtime_token_hash, '') FROM apps WHERE id = $1
	`, f.appID).Scan(&hash); err != nil {
		t.Fatalf("read app runtime token hash: %v", err)
	}
	return hash
}

func (f *verifyFixture) insertStaleVersionedRow(t *testing.T, status, workerVersionID string, age time.Duration) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := f.pool.Exec(context.Background(), `
		INSERT INTO app_deployments (
			id, app_id, workspace_id, integration_id, worker_name, version_tag, worker_version_id,
			script_sha256, script_content, status, error_message, runtime_token_hash, updated_at
		)
		SELECT $1, $2, workspace_id, $3, 'verifyworker', 'crashed-versioned', $4, 'sha', 'script', $5, '', '',
		       NOW() - $6 * interval '1 second'
		FROM apps WHERE id = $2
	`, id, f.appID, f.intID, workerVersionID, status, int(age/time.Second)); err != nil {
		t.Fatalf("insert stale versioned %s row: %v", status, err)
	}
	return id
}

// simulateCrashAfterActivation rewinds the persisted record to what a process leaves behind
// when it dies after Cloudflare activated an operation's version but before verify_active
// switched the App's accepted runtime token: the interrupted row is back in its in-flight
// status, the previous deployment is recorded active with its token hash in apps, and the
// remote Worker serves the interrupted operation's version.
func simulateCrashAfterActivation(t *testing.T, f *verifyFixture, prev deploy.AppDeployment, prevTokenHash string, interrupted deploy.AppDeployment, interruptedStatus string, age time.Duration) {
	t.Helper()
	ctx := context.Background()
	secs := int(age / time.Second)
	if _, err := f.pool.Exec(ctx, `
		UPDATE apps SET runtime_token_hash = $2, updated_at = NOW() WHERE id = $1
	`, f.appID, prevTokenHash); err != nil {
		t.Fatalf("restore app token hash: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `
		UPDATE app_deployments
		SET status = 'active', verified_at = NOW() - $2 * interval '1 second', updated_at = NOW() - $2 * interval '1 second'
		WHERE id = $1
	`, prev.ID, secs); err != nil {
		t.Fatalf("restore previous active deployment: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `
		UPDATE app_deployments
		SET status = $3, verified_at = NULL, error_message = '', steps_log = '[]'::jsonb,
			updated_at = NOW() - $2 * interval '1 second'
		WHERE id = $1
	`, interrupted.ID, secs, interruptedStatus); err != nil {
		t.Fatalf("mark interrupted deployment %s: %v", interruptedStatus, err)
	}
	f.cfState.mu.Lock()
	f.cfState.activeByWorker[interrupted.WorkerName] = interrupted.WorkerVersionID
	f.cfState.mu.Unlock()
}

func TestRecoverStaleDeployAfterActivationRestoresPreviousActiveVersion(t *testing.T) {
	cfSrv, cfState := newMockCloudflareServer(t, "cf-secret-token")
	f := newVerifyFixture(t, cfSrv.URL, cfState, "crashdeploy")
	svc := deploy.NewService(f.pool, testMasterKey, "https://soloapi.example.com", deploy.NewHTTPCloudflareClient(cfSrv.URL))
	ctx := context.Background()

	_, depA := f.deploy(t, "v1")
	tokenHashA := f.appRuntimeTokenHash(t)
	codeB, depB := f.deploy(t, "v2")
	if codeB != http.StatusCreated || depB.Status != "active" {
		t.Fatalf("setup deploy v2: code=%d %+v", codeB, depB)
	}

	simulateCrashAfterActivation(t, f, depA, tokenHashA, depB, "running", 10*time.Minute)
	if v := f.liveVersion(); v != depB.WorkerVersionID {
		t.Fatalf("setup: expected remote active version %s, got %s", depB.WorkerVersionID, v)
	}
	if st := f.runtimeStatus(t, depB.RuntimeToken); st != http.StatusUnauthorized {
		t.Fatalf("setup: expected unaccepted v2 token rejected before recovery, got %d", st)
	}

	n, err := svc.RecoverStaleInflight(ctx)
	if err != nil || n != 1 {
		t.Fatalf("RecoverStaleInflight: n=%d err=%v", n, err)
	}
	status, msg := f.deploymentRow(t, depB.ID)
	if status != "failed" || !strings.Contains(msg, "restored previous active version "+depA.WorkerVersionID) || !strings.Contains(msg, "retry the deployment") {
		t.Fatalf("expected stale running row failed with restored previous version, got status=%s error=%q", status, msg)
	}
	if v := f.liveVersion(); v != depA.WorkerVersionID {
		t.Fatalf("recovery left remote active version %s, expected restored %s", v, depA.WorkerVersionID)
	}
	if st := f.runtimeStatus(t, depA.RuntimeToken); st != http.StatusOK {
		t.Fatalf("expected live token A accepted after recovery, got %d", st)
	}
	if st := f.runtimeStatus(t, depB.RuntimeToken); st != http.StatusUnauthorized {
		t.Fatalf("expected unpublished token B rejected after recovery, got %d", st)
	}
}

func TestRecoverStaleRollbackAfterActivationRestoresActiveVersion(t *testing.T) {
	cfSrv, cfState := newMockCloudflareServer(t, "cf-secret-token")
	f := newVerifyFixture(t, cfSrv.URL, cfState, "crashrollback")
	svc := deploy.NewService(f.pool, testMasterKey, "https://soloapi.example.com", deploy.NewHTTPCloudflareClient(cfSrv.URL))
	ctx := context.Background()

	_, depA := f.deploy(t, "v1")
	codeB, depB := f.deploy(t, "v2")
	if codeB != http.StatusCreated || depB.Status != "active" {
		t.Fatalf("setup deploy v2: code=%d %+v", codeB, depB)
	}
	tokenHashB := f.appRuntimeTokenHash(t)

	// Crash mid-rollback to v1 after Cloudflare activated v1 but before the rollback's final
	// transaction switched the App token: the remote serves v1 while Core still accepts token B.
	simulateCrashAfterActivation(t, f, depB, tokenHashB, depA, "rolling_back", 10*time.Minute)
	if v := f.liveVersion(); v != depA.WorkerVersionID {
		t.Fatalf("setup: expected remote active version %s, got %s", depA.WorkerVersionID, v)
	}

	n, err := svc.RecoverStaleInflight(ctx)
	if err != nil || n != 1 {
		t.Fatalf("RecoverStaleInflight: n=%d err=%v", n, err)
	}
	status, msg := f.deploymentRow(t, depA.ID)
	if status != "rolled_back" || !strings.Contains(msg, "restored active version "+depB.WorkerVersionID) || !strings.Contains(msg, "retry the rollback") {
		t.Fatalf("expected stale rolling_back row restored to rolled_back with message, got status=%s error=%q", status, msg)
	}
	if v := f.liveVersion(); v != depB.WorkerVersionID {
		t.Fatalf("rollback recovery left remote active version %s, expected restored %s", v, depB.WorkerVersionID)
	}
	if st := f.runtimeStatus(t, depB.RuntimeToken); st != http.StatusOK {
		t.Fatalf("expected live token B accepted after rollback recovery, got %d", st)
	}
	if st := f.runtimeStatus(t, depA.RuntimeToken); st != http.StatusUnauthorized {
		t.Fatalf("expected rollback target token A rejected after recovery, got %d", st)
	}
}

func TestNextDeployReconcilesInterruptedActivationAndSkipsUnswitchedRemote(t *testing.T) {
	cfSrv, cfState := newMockCloudflareServer(t, "cf-secret-token")
	f := newVerifyFixture(t, cfSrv.URL, cfState, "nextdeploy")
	svc := deploy.NewService(f.pool, testMasterKey, "https://soloapi.example.com", deploy.NewHTTPCloudflareClient(cfSrv.URL))
	ctx := context.Background()

	_, depA := f.deploy(t, "v1")

	// Negative case: the interrupted deployment never reached the remote Worker. Recovery
	// marks the row failed with the generic retry instruction and leaves the live version
	// and accepted token untouched.
	unsent := f.insertStaleVersionedRow(t, "running", "ver_never_activated", 10*time.Minute)
	if n, err := svc.RecoverStaleInflight(ctx); err != nil || n != 1 {
		t.Fatalf("RecoverStaleInflight unswitched: n=%d err=%v", n, err)
	}
	status, msg := f.deploymentRow(t, unsent)
	if status != "failed" || !strings.Contains(msg, "retry the deployment") || strings.Contains(msg, "restored") {
		t.Fatalf("expected generic failed row without restore, got status=%s error=%q", status, msg)
	}
	if v := f.liveVersion(); v != depA.WorkerVersionID {
		t.Fatalf("unswitched recovery changed remote active version to %s, expected %s", v, depA.WorkerVersionID)
	}
	if st := f.runtimeStatus(t, depA.RuntimeToken); st != http.StatusOK {
		t.Fatalf("expected live token A accepted after unswitched recovery, got %d", st)
	}

	codeB, depB := f.deploy(t, "v2")
	if codeB != http.StatusCreated || depB.Status != "active" {
		t.Fatalf("deploy v2 after unswitched recovery: code=%d %+v", codeB, depB)
	}
	tokenHashB := f.appRuntimeTokenHash(t)

	// Crash after activating v3: the next deploy's pre-insert recovery must restore v2 before
	// uploading v4 instead of only clearing the row.
	codeC, depC := f.deploy(t, "v3")
	if codeC != http.StatusCreated || depC.Status != "active" {
		t.Fatalf("setup deploy v3: code=%d %+v", codeC, depC)
	}
	simulateCrashAfterActivation(t, f, depB, tokenHashB, depC, "running", 10*time.Minute)

	codeD, depD := f.deploy(t, "v4")
	if codeD != http.StatusCreated || depD.Status != "active" {
		t.Fatalf("deploy v4 after interrupted v3: code=%d status=%s err=%s", codeD, depD.Status, depD.ErrorMessage)
	}
	status, msg = f.deploymentRow(t, depC.ID)
	if status != "failed" || !strings.Contains(msg, "restored previous active version "+depB.WorkerVersionID) {
		t.Fatalf("expected next-deploy recovery to restore previous active version, got status=%s error=%q", status, msg)
	}
	if v := f.liveVersion(); v != depD.WorkerVersionID {
		t.Fatalf("remote active version %s does not match deployment v4 %s", v, depD.WorkerVersionID)
	}
	if st := f.runtimeStatus(t, depD.RuntimeToken); st != http.StatusOK {
		t.Fatalf("expected v4 token accepted, got %d", st)
	}
	if st := f.runtimeStatus(t, depA.RuntimeToken); st != http.StatusUnauthorized {
		t.Fatalf("expected superseded token A rejected, got %d", st)
	}
}
