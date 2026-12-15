package analytics_test

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/account"
	"github.com/JiugeLi/soloapi/internal/analytics"
	"github.com/JiugeLi/soloapi/internal/auth"
)

func TestIndexedRequestLogsFilterPaginationAndScopedExport(t *testing.T) {
	pool := setupAnalyticsDB(t)
	ctx := context.Background()

	authSvc := auth.NewService(pool)
	acctHandler := account.NewHandler(pool)
	writer := analytics.NewWriter(pool)
	defer writer.Close(ctx)

	r := chi.NewRouter()
	r.Use(authSvc.WorkspaceMiddleware)
	authSvc.RegisterRoutes(r)
	acctHandler.RegisterRoutes(r, authSvc)
	writer.RegisterRoutes(r, authSvc)

	initRec := doAnalyticsJSON(t, r, http.MethodPost, "/api/v1/setup/init", "", map[string]any{
		"email":          "obs2-owner@soloapi.test",
		"password":       "ObsPass123!",
		"display_name":   "OBS2 Owner",
		"workspace_slug": "obs2-ws1",
		"workspace_name": "OBS2 WS1",
	})
	if initRec.Code != http.StatusCreated {
		t.Fatalf("setup init: %d %s", initRec.Code, initRec.Body.String())
	}
	var initRes auth.SetupInitResult
	_ = json.Unmarshal(initRec.Body.Bytes(), &initRes)

	ws1 := initRes.WorkspaceID
	app1 := initRes.AppID
	owner1 := initRes.UserID

	// Register a second non-admin portal user in ws1.
	regMem := doAnalyticsJSON(t, r, http.MethodPost, "/api/v1/auth/register", "", map[string]any{
		"email":        "obs2-member@soloapi.test",
		"password":     "MemPass123!",
		"display_name": "Member User",
	})
	if regMem.Code != http.StatusCreated {
		t.Fatalf("register member: %d %s", regMem.Code, regMem.Body.String())
	}
	var memRes struct {
		Token string `json:"token"`
		User  struct {
			UserID uuid.UUID `json:"user_id"`
		} `json:"user"`
	}
	_ = json.Unmarshal(regMem.Body.Bytes(), &memRes)
	mem1 := memRes.User.UserID

	// Create custom appB inside ws1 and a second workspace ws2.
	appBRec := doAnalyticsJSON(t, r, http.MethodPost, "/api/v1/workspaces/"+ws1.String()+"/apps", initRes.Token, map[string]any{
		"slug": "app-b",
		"name": "App B",
	})
	if appBRec.Code != http.StatusCreated {
		t.Fatalf("create appB: %d %s", appBRec.Code, appBRec.Body.String())
	}
	var appB struct {
		ID uuid.UUID `json:"id"`
	}
	_ = json.Unmarshal(appBRec.Body.Bytes(), &appB)

	ws2Rec := doAnalyticsJSON(t, r, http.MethodPost, "/api/v1/workspaces", initRes.Token, map[string]any{
		"slug": "obs2-ws2",
		"name": "OBS2 WS2",
	})
	if ws2Rec.Code != http.StatusCreated {
		t.Fatalf("create ws2: %d %s", ws2Rec.Code, ws2Rec.Body.String())
	}
	var ws2Res struct {
		ID           uuid.UUID `json:"id"`
		SoloMuxAppID uuid.UUID `json:"solomux_app_id"`
	}
	_ = json.Unmarshal(ws2Rec.Body.Bytes(), &ws2Res)

	// Insert 250 logs in ws1 (oldest target row is > 200 requests back) + 3 logs in ws2.
	baseTime := time.Now().UTC().Add(-10 * time.Hour)
	for i := 0; i < 250; i++ {
		uid := owner1
		aid := app1
		prov := "openai"
		model := "gpt-4o"
		status := 200
		taskID := ""
		errMsg := ""
		if i%5 == 0 {
			uid = mem1
		}
		if i == 35 { // older than latest 200 rows (since newest are index 249 down to 50)
			uid = owner1
			aid = appB.ID
			prov = "anthropic"
			model = "claude-sonnet-4"
			status = 502
			taskID = "task-needle-99"
			errMsg = "upstream failed using Authorization: Bearer sk-secret-leak-123456"
		}
		reqID := fmt.Sprintf("req-hist-%03d", i)
		if i == 35 {
			reqID = "req-old-target-215"
		}
		writer.Enqueue(analytics.RequestLog{
			RequestID:       reqID,
			WorkspaceID:     ws1,
			AppID:           aid,
			UserID:          &uid,
			TaskID:          taskID,
			CapabilityKind:  "model",
			CapabilitySlug:  model,
			ProviderSlug:    prov,
			Protocol:        "openai_chat",
			StatusCode:      status,
			LatencyMS:       40 + (i % 10),
			TTFBMS:          12,
			InputTokens:     100,
			OutputTokens:    50,
			CacheReadTokens: 20,
			ChargeNanoUSD:   1_000_000,
			CostNanoUSD:     400_000,
			ErrorMessage:    errMsg,
			CreatedAt:       baseTime.Add(time.Duration(i) * time.Minute),
		})
	}
	for i := 0; i < 3; i++ {
		writer.Enqueue(analytics.RequestLog{
			RequestID:      fmt.Sprintf("req-ws2-%d", i),
			WorkspaceID:    ws2Res.ID,
			AppID:          ws2Res.SoloMuxAppID,
			UserID:         &owner1,
			CapabilityKind: "model",
			CapabilitySlug: "gpt-4o",
			ProviderSlug:   "openai",
			StatusCode:     200,
			ChargeNanoUSD:  500_000,
			CostNanoUSD:    200_000,
			CreatedAt:      baseTime.Add(time.Duration(i) * time.Minute),
		})
	}
	if err := writer.Flush(ctx); err != nil {
		t.Fatalf("flush: %v", err)
	}

	// 1. Offset pagination beyond row 200 finds older entries accurately.
	pageRec := doAnalyticsJSON(t, r, http.MethodGet, "/api/v1/request-logs?workspace_id="+ws1.String()+"&limit=50&offset=200", initRes.Token, nil)
	if pageRec.Code != http.StatusOK {
		t.Fatalf("list offset=200: %d %s", pageRec.Code, pageRec.Body.String())
	}
	var pageRes struct {
		Logs    []analytics.RequestLog `json:"logs"`
		Total   int64                  `json:"total"`
		HasMore bool                   `json:"has_more"`
	}
	_ = json.Unmarshal(pageRec.Body.Bytes(), &pageRes)
	if pageRes.Total != 250 || len(pageRes.Logs) != 50 || pageRes.HasMore {
		t.Fatalf("unexpected page=200 result: total=%d len=%d has_more=%v", pageRes.Total, len(pageRes.Logs), pageRes.HasMore)
	}

	// 2. Indexed server-side filter across time range, task_id, provider, model, app_id, status finds >200 old target!
	targetTime := baseTime.Add(35 * time.Minute)
	filterPath := fmt.Sprintf(
		"/api/v1/request-logs?workspace_id=%s&app_id=%s&task_id=task-needle-99&provider=anthropic&model=claude-sonnet-4&status=error&from=%s&to=%s",
		ws1.String(),
		appB.ID.String(),
		targetTime.Add(-1*time.Minute).Format(time.RFC3339),
		targetTime.Add(1*time.Minute).Format(time.RFC3339),
	)
	fRec := doAnalyticsJSON(t, r, http.MethodGet, filterPath, initRes.Token, nil)
	if fRec.Code != http.StatusOK {
		t.Fatalf("filtered query: %d %s", fRec.Code, fRec.Body.String())
	}
	var fRes struct {
		Logs  []analytics.RequestLog `json:"logs"`
		Total int64                  `json:"total"`
	}
	_ = json.Unmarshal(fRec.Body.Bytes(), &fRes)
	if fRes.Total != 1 || len(fRes.Logs) != 1 || fRes.Logs[0].RequestID != "req-old-target-215" {
		t.Fatalf("expected req-old-target-215 via server-side filter, got total=%d logs=%+v", fRes.Total, fRes.Logs)
	}

	// 3. Non-admin member cannot see owner's logs or cross-workspace logs.
	memRec := doAnalyticsJSON(t, r, http.MethodGet, "/api/v1/request-logs?request_id=req-old-target-215", memRes.Token, nil)
	if memRec.Code != http.StatusOK {
		t.Fatalf("member query: %d %s", memRec.Code, memRec.Body.String())
	}
	var memLogs struct {
		Total int64 `json:"total"`
	}
	_ = json.Unmarshal(memRec.Body.Bytes(), &memLogs)
	if memLogs.Total != 0 {
		t.Fatalf("non-admin member must not see owner request log, got total=%d", memLogs.Total)
	}
	crossDetail := doAnalyticsJSON(t, r, http.MethodGet, "/api/v1/request-logs/req-old-target-215", memRes.Token, nil)
	if crossDetail.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for member viewing owner request detail, got %d", crossDetail.Code)
	}
	crossWs := doAnalyticsJSON(t, r, http.MethodGet, "/api/v1/request-logs?workspace_id="+ws2Res.ID.String(), memRes.Token, nil)
	if crossWs.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for member querying other workspace logs, got %d", crossWs.Code)
	}

	// 4. Scoped CSV and JSONL export mask secret tokens in error_message and respect tenant scope.
	csvRec := doAnalyticsJSON(t, r, http.MethodGet, "/api/v1/request-logs/export?format=csv&workspace_id="+ws1.String()+"&request_id=req-old-target-215", initRes.Token, nil)
	if csvRec.Code != http.StatusOK {
		t.Fatalf("csv export: %d %s", csvRec.Code, csvRec.Body.String())
	}
	if strings.Contains(csvRec.Body.String(), "sk-secret-leak-123456") {
		t.Fatalf("CSV export leaked raw secret token: %s", csvRec.Body.String())
	}
	records, err := csv.NewReader(strings.NewReader(csvRec.Body.String())).ReadAll()
	if err != nil || len(records) != 2 {
		t.Fatalf("expected CSV header + 1 row, got err=%v rows=%d", err, len(records))
	}

	jsonlRec := doAnalyticsJSON(t, r, http.MethodGet, "/api/v1/request-logs/export?format=jsonl&workspace_id="+ws1.String()+"&status=error", initRes.Token, nil)
	if jsonlRec.Code != http.StatusOK {
		t.Fatalf("jsonl export: %d %s", jsonlRec.Code, jsonlRec.Body.String())
	}
	if strings.Contains(jsonlRec.Body.String(), "sk-secret-leak-123456") || !strings.Contains(jsonlRec.Body.String(), "req-old-target-215") {
		t.Fatalf("unexpected JSONL export output: %s", jsonlRec.Body.String())
	}
}

func TestOptInSessionCaptureRedactionPermissionsAndRetention(t *testing.T) {
	pool := setupAnalyticsDB(t)
	ctx := context.Background()

	authSvc := auth.NewService(pool)
	acctHandler := account.NewHandler(pool)
	writer := analytics.NewWriter(pool)
	defer writer.Close(ctx)

	r := chi.NewRouter()
	r.Use(authSvc.WorkspaceMiddleware)
	authSvc.RegisterRoutes(r)
	acctHandler.RegisterRoutes(r, authSvc)
	writer.RegisterRoutes(r, authSvc)

	initRec := doAnalyticsJSON(t, r, http.MethodPost, "/api/v1/setup/init", "", map[string]any{
		"email":          "cap-owner@soloapi.test",
		"password":       "CapPass123!",
		"display_name":   "Cap Owner",
		"workspace_slug": "cap-ws1",
		"workspace_name": "Cap WS1",
	})
	var initRes auth.SetupInitResult
	_ = json.Unmarshal(initRec.Body.Bytes(), &initRes)

	regMem := doAnalyticsJSON(t, r, http.MethodPost, "/api/v1/auth/register", "", map[string]any{
		"email":        "cap-mem@soloapi.test",
		"password":     "CapMem123!",
		"display_name": "Cap Member",
	})
	var memRes struct {
		Token string `json:"token"`
		User  struct {
			UserID uuid.UUID `json:"user_id"`
		} `json:"user"`
	}
	_ = json.Unmarshal(regMem.Body.Bytes(), &memRes)

	// Default workspace session capture policy is OFF by default.
	enabled, _, err := writer.WorkspaceCapturePolicy(ctx, initRes.WorkspaceID)
	if err != nil {
		t.Fatalf("default policy: %v", err)
	}
	if enabled {
		t.Fatalf("session capture must be disabled by default")
	}

	// Enabling session capture on workspace config persists policy cleanly.
	patchRec := doAnalyticsJSON(t, r, http.MethodPatch, "/api/v1/workspaces/"+initRes.WorkspaceID.String(), initRes.Token, map[string]any{
		"solomux_config": map[string]any{
			"session_capture_enabled":         true,
			"session_capture_retention_hours": 12,
		},
	})
	if patchRec.Code != http.StatusOK {
		t.Fatalf("patch workspace config: %d %s", patchRec.Code, patchRec.Body.String())
	}
	enabled, dur, err := writer.WorkspaceCapturePolicy(ctx, initRes.WorkspaceID)
	if err != nil || !enabled || dur != 12*time.Hour {
		t.Fatalf("expected enabled 12h capture policy, got enabled=%v dur=%v err=%v", enabled, dur, err)
	}

	reqHeaders := http.Header{}
	reqHeaders.Set("Authorization", "Bearer sk-solo-live-secret-987654")
	reqHeaders.Set("X-Api-Key", "sk-upstream-000111")
	reqHeaders.Set("X-SoloAPI-Runtime-Token", "rt-solo-secret-555555")
	reqHeaders.Set("Content-Type", "application/json")

	liveUID := memRes.User.UserID
	if err := writer.SaveSessionCapture(ctx, analytics.SessionCapture{
		RequestID:       "req-cap-live",
		WorkspaceID:     initRes.WorkspaceID,
		AppID:           initRes.AppID,
		UserID:          &liveUID,
		Protocol:        "openai_chat",
		RequestHeaders:  analytics.RedactHeaders(reqHeaders),
		RequestBody:     `{"api_key":"sk-body-secret-111","prompt":"hello Bearer sk-inline-222"}`,
		ResponseHeaders: map[string]string{"Set-Cookie": "session=secret", "Content-Type": "application/json"},
		ResponseBody:    `{"ok":true,"token":"secret-resp-token"}`,
		ExpiresAt:       time.Now().UTC().Add(1 * time.Hour),
	}); err != nil {
		t.Fatalf("save live capture: %v", err)
	}

	if err := writer.SaveSessionCapture(ctx, analytics.SessionCapture{
		RequestID:   "req-cap-expired",
		WorkspaceID: initRes.WorkspaceID,
		AppID:       initRes.AppID,
		Protocol:    "openai_chat",
		RequestBody: "expired",
		ExpiresAt:   time.Now().UTC().Add(-1 * time.Hour),
	}); err != nil {
		t.Fatalf("save expired capture: %v", err)
	}

	// Owner with analytics:read sees redacted capture; secrets are masked.
	capRec := doAnalyticsJSON(t, r, http.MethodGet, "/api/v1/request-logs/req-cap-live/capture", initRes.Token, nil)
	if capRec.Code != http.StatusOK {
		t.Fatalf("owner get capture: %d %s", capRec.Code, capRec.Body.String())
	}
	bodyStr := capRec.Body.String()
	for _, secret := range []string{"sk-solo-live-secret-987654", "sk-upstream-000111", "rt-solo-secret-555555", "sk-body-secret-111", "sk-inline-222", "secret-resp-token", "session=secret"} {
		if strings.Contains(bodyStr, secret) {
			t.Fatalf("captured session leaked unredacted secret %q in %s", secret, bodyStr)
		}
	}

	// Non-admin member lacks analytics:read -> 403 Forbidden even on own request capture.
	memCapRec := doAnalyticsJSON(t, r, http.MethodGet, "/api/v1/request-logs/req-cap-live/capture", memRes.Token, nil)
	if memCapRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for member fetching capture, got %d", memCapRec.Code)
	}

	// Expired capture returns 404 before purge, and PurgeExpiredSessionCaptures deletes it cleanly.
	expRec := doAnalyticsJSON(t, r, http.MethodGet, "/api/v1/request-logs/req-cap-expired/capture", initRes.Token, nil)
	if expRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for expired capture, got %d", expRec.Code)
	}
	purged, err := writer.PurgeExpiredSessionCaptures(ctx)
	if err != nil || purged != 1 {
		t.Fatalf("expected 1 purged capture, got purged=%d err=%v", purged, err)
	}
	var rem int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM request_session_captures WHERE workspace_id = $1`, initRes.WorkspaceID).Scan(&rem); err != nil {
		t.Fatalf("count captures: %v", err)
	}
	if rem != 1 {
		t.Fatalf("expected 1 live capture remaining after purge, got %d", rem)
	}
}
