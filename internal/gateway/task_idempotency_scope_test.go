package gateway_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/billing"
)

// POST /v1/tasks keeps its idempotent retry, but the key belongs to the caller:
// repeating it inside one Workspace/App/user returns that caller's task. Another
// App on the same installation using the same idempotency_key must get its own
// task budget instead of colliding with the first App's hold, and must not be
// able to complete the first App's task.
func TestTaskIdempotencyKeyIsScopedToCallerAcrossApps(t *testing.T) {
	env := setupGatewayEnv(t)
	ctx := context.Background()

	// Second App in the same Workspace, with the same email as the first App's owner.
	appRec := reqJSON(t, env.handler, http.MethodPost, "/api/v1/workspaces/"+env.wsID.String()+"/apps", env.sessToken, nil, map[string]any{
		"slug": "second-app",
		"name": "Second App",
	})
	if appRec.Code != http.StatusCreated {
		t.Fatalf("create second app: %d %s", appRec.Code, appRec.Body.String())
	}
	var app struct {
		ID uuid.UUID `json:"id"`
	}
	if err := json.Unmarshal(appRec.Body.Bytes(), &app); err != nil || app.ID == uuid.Nil {
		t.Fatalf("decode second app: %v %s", err, appRec.Body.String())
	}

	regRec := reqJSON(t, env.handler, http.MethodPost, "/api/v1/auth/register", "", nil, map[string]any{
		"app_id":       app.ID.String(),
		"email":        "owner@soloapi.dev",
		"password":     "SecondPass123!",
		"display_name": "Second App Owner",
	})
	if regRec.Code != http.StatusCreated {
		t.Fatalf("register second app user: %d %s", regRec.Code, regRec.Body.String())
	}
	var reg struct {
		Token string `json:"token"`
		User  struct {
			ID uuid.UUID `json:"user_id"`
		} `json:"user"`
	}
	if err := json.Unmarshal(regRec.Body.Bytes(), &reg); err != nil || reg.Token == "" || reg.User.ID == uuid.Nil {
		t.Fatalf("decode second app user: %v %s", err, regRec.Body.String())
	}

	keyRec := reqJSON(t, env.handler, http.MethodPost, "/api/v1/api-keys", reg.Token, nil, map[string]any{
		"name": "second-app-key",
	})
	if keyRec.Code != http.StatusCreated {
		t.Fatalf("create second app key: %d %s", keyRec.Code, keyRec.Body.String())
	}
	var key struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(keyRec.Body.Bytes(), &key); err != nil || key.Key == "" {
		t.Fatalf("decode second app key: %v %s", err, keyRec.Body.String())
	}

	if _, err := env.ledger.Credit(ctx, billing.CreditInput{
		WorkspaceID:    env.wsID,
		AppID:          app.ID,
		UserID:         reg.User.ID,
		AmountNanoUSD:  10 * billing.NanoUSDPerUSD,
		EntryType:      "admin_credit",
		IdempotencyKey: "seed-second-app-10-usd",
	}); err != nil {
		t.Fatalf("credit second app wallet: %v", err)
	}

	const budget int64 = 5_000_000
	taskBody := map[string]any{"budget_nano_usd": budget, "idempotency_key": "nightly-job"}

	createTask := func(token, label string) (int, string) {
		t.Helper()
		rec := reqJSON(t, env.handler, http.MethodPost, "/v1/tasks", token, nil, taskBody)
		var res struct {
			TaskID string `json:"task_id"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &res)
		if rec.Code != http.StatusCreated {
			return rec.Code, ""
		}
		if res.TaskID == "" {
			t.Fatalf("%s: created task has empty task_id: %s", label, rec.Body.String())
		}
		return rec.Code, res.TaskID
	}

	code1, task1 := createTask(env.apiKey, "app1 first")
	if code1 != http.StatusCreated {
		t.Fatalf("app1 task: got %d", code1)
	}
	code1Retry, task1Retry := createTask(env.apiKey, "app1 retry")
	if code1Retry != http.StatusCreated || task1Retry != task1 {
		t.Fatalf("app1 retry: got %d task=%q, want 201 task=%q", code1Retry, task1Retry, task1)
	}

	code2, task2 := createTask(key.Key, "app2")
	if code2 != http.StatusCreated {
		t.Fatalf("app2 task with the same idempotency_key: got %d, want 201", code2)
	}
	if task2 == task1 {
		t.Fatalf("app2 reused app1 task %q", task1)
	}
	code2Retry, task2Retry := createTask(key.Key, "app2 retry")
	if code2Retry != http.StatusCreated || task2Retry != task2 {
		t.Fatalf("app2 retry: got %d task=%q, want 201 task=%q", code2Retry, task2Retry, task2)
	}

	w1, err := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if err != nil {
		t.Fatalf("get app1 wallet: %v", err)
	}
	if w1.ReservedNanoUSD != budget {
		t.Fatalf("app1 reserved = %d, want %d", w1.ReservedNanoUSD, budget)
	}
	w2, err := env.ledger.GetWallet(ctx, env.wsID, app.ID, reg.User.ID)
	if err != nil {
		t.Fatalf("get app2 wallet: %v", err)
	}
	if w2.ReservedNanoUSD != budget {
		t.Fatalf("app2 reserved = %d, want %d", w2.ReservedNanoUSD, budget)
	}

	// App 2 cannot settle App 1's task, and each owner can settle its own task.
	cross := reqJSON(t, env.handler, http.MethodPost, "/v1/tasks/"+task1+"/complete", key.Key, nil, nil)
	if cross.Code != http.StatusNotFound {
		t.Fatalf("app2 completing app1 task: got %d %s, want 404", cross.Code, cross.Body.String())
	}
	for _, tc := range []struct {
		label string
		token string
		task  string
	}{
		{"app1", env.apiKey, task1},
		{"app2", key.Key, task2},
	} {
		rec := reqJSON(t, env.handler, http.MethodPost, "/v1/tasks/"+tc.task+"/complete", tc.token, nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s complete own task: %d %s", tc.label, rec.Code, rec.Body.String())
		}
	}

	w1, err = env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if err != nil {
		t.Fatalf("reload app1 wallet: %v", err)
	}
	w2, err = env.ledger.GetWallet(ctx, env.wsID, app.ID, reg.User.ID)
	if err != nil {
		t.Fatalf("reload app2 wallet: %v", err)
	}
	for label, w := range map[string]billing.Wallet{"app1": w1, "app2": w2} {
		if w.ReservedNanoUSD != 0 {
			t.Fatalf("%s reserved after complete = %d, want 0", label, w.ReservedNanoUSD)
		}
		if err := env.ledger.ReconcileWallet(ctx, w.ID); err != nil {
			t.Fatalf("%s reconcile: %v", label, err)
		}
	}
}

// Tasks created before key scoping stored the raw caller key. A retry by the
// same caller still returns that task, and a different budget under the same
// key still conflicts.
func TestLegacyRawTaskKeyStaysScopedToOriginalCaller(t *testing.T) {
	env := setupGatewayEnv(t)
	ctx := context.Background()

	legacyID := uuid.New()
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO wallet_holds (
			id, wallet_id, workspace_id, app_id, user_id, hold_type,
			idempotency_key, reserved_nano_usd, status, expires_at
		) VALUES ($1,$2,$3,$4,$5,'task','legacy-raw-key',5000000,'active', NOW() + interval '30 minutes')
	`, legacyID, env.walletID, env.wsID, env.appID, env.userID); err != nil {
		t.Fatalf("insert legacy task hold: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE wallets SET reserved_nano_usd = reserved_nano_usd + 5000000 WHERE id = $1`, env.walletID); err != nil {
		t.Fatalf("reserve legacy budget: %v", err)
	}

	retry := reqJSON(t, env.handler, http.MethodPost, "/v1/tasks", env.apiKey, nil, map[string]any{
		"budget_nano_usd": 5_000_000, "idempotency_key": "legacy-raw-key",
	})
	if retry.Code != http.StatusCreated {
		t.Fatalf("legacy retry: got %d %s, want 201", retry.Code, retry.Body.String())
	}
	var got struct {
		TaskID string `json:"task_id"`
	}
	if err := json.Unmarshal(retry.Body.Bytes(), &got); err != nil || got.TaskID != legacyID.String() {
		t.Fatalf("legacy retry returned task %q, want %s (%v)", got.TaskID, legacyID, err)
	}

	conflict := reqJSON(t, env.handler, http.MethodPost, "/v1/tasks", env.apiKey, nil, map[string]any{
		"budget_nano_usd": 6_000_000, "idempotency_key": "legacy-raw-key",
	})
	if conflict.Code != http.StatusConflict || !strings.Contains(conflict.Body.String(), "idempotency_key_conflict") {
		t.Fatalf("legacy different budget: got %d %s, want 409 idempotency_key_conflict", conflict.Code, conflict.Body.String())
	}
}
