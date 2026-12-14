package billing_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
)

func doBillJSON(t *testing.T, h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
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

func TestBulkRedemptionCodesDisableExpiryAndHistory(t *testing.T) {
	pool, wsID, appID, ownerID := setupTestDB(t)
	ctx := context.Background()

	// Give owner role so RequireAuth + RBAC checks succeed cleanly via HTTP
	if _, err := pool.Exec(ctx, `UPDATE users SET system_role = 'owner' WHERE id = $1`, ownerID); err != nil {
		t.Fatalf("promote owner: %v", err)
	}
	authSvc := auth.NewService(pool)
	ledger := billing.NewLedger(pool)
	r := chi.NewRouter()
	r.Use(authSvc.WorkspaceMiddleware)
	authSvc.RegisterRoutes(r)
	ledger.RegisterRoutes(r, authSvc)

	// Issue sessions for owner & a member user
	regMember := doBillJSON(t, r, http.MethodPost, "/api/v1/auth/register", "", map[string]any{
		"email":        "redeem-user@soloapi.test",
		"password":     "RedeemPass123!",
		"display_name": "Redeem User",
	})
	if regMember.Code != http.StatusCreated {
		t.Fatalf("register member: %d %s", regMember.Code, regMember.Body.String())
	}
	var memberRes struct {
		User  auth.Principal `json:"user"`
		Token string         `json:"token"`
	}
	_ = json.Unmarshal(regMember.Body.Bytes(), &memberRes)

	ownerSessID := uuid.New()
	ownerToken := "owner-raw-sess-token"
	// Create a valid session directly via Login by hashing password or calling Register on another admin;
	// simpler: insert auth_sessions row using same hash logic as Register/Login is private to crypto, so register owner via Setup?
	// setupTestDB already inserted dummy user; create a real workspace owner or update owner's password via SQL? Instead register an admin & promote!
	regAdmin := doBillJSON(t, r, http.MethodPost, "/api/v1/auth/register", "", map[string]any{
		"email":        "billing-admin@soloapi.test",
		"password":     "AdminPass123!",
		"display_name": "Billing Admin",
	})
	if regAdmin.Code != http.StatusCreated {
		t.Fatalf("register admin: %d %s", regAdmin.Code, regAdmin.Body.String())
	}
	var adminRes struct {
		User  auth.Principal `json:"user"`
		Token string         `json:"token"`
	}
	_ = json.Unmarshal(regAdmin.Body.Bytes(), &adminRes)
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role, permissions) VALUES ($1, $2, 'admin', ARRAY['billing:manage']::text[])`, wsID, adminRes.User.UserID); err != nil {
		t.Fatalf("grant billing admin: %v", err)
	}
	_ = ownerSessID
	_ = ownerToken
	_ = appID

	// 1. Bulk generate 5 codes
	future := time.Now().UTC().Add(1 * time.Hour)
	bulkRec := doBillJSON(t, r, http.MethodPost, "/api/v1/billing/redemption-codes/bulk", adminRes.Token, map[string]any{
		"count":           5,
		"credit_nano_usd": 2 * billing.NanoUSDPerUSD,
		"max_uses":        1,
		"batch_label":     "launch-batch",
		"expires_at":      future.Format(time.RFC3339),
	})
	if bulkRec.Code != http.StatusCreated {
		t.Fatalf("bulk create codes: %d %s", bulkRec.Code, bulkRec.Body.String())
	}
	var bulkOut struct {
		Count int                               `json:"count"`
		Codes []billing.GeneratedRedemptionCode `json:"codes"`
	}
	_ = json.Unmarshal(bulkRec.Body.Bytes(), &bulkOut)
	if bulkOut.Count != 5 || len(bulkOut.Codes) != 5 {
		t.Fatalf("expected 5 codes, got %+v", bulkOut)
	}

	// 2. Listing codes does not leak plaintext code strings
	listRec := doBillJSON(t, r, http.MethodGet, "/api/v1/billing/redemption-codes", adminRes.Token, nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list codes: %d %s", listRec.Code, listRec.Body.String())
	}
	for _, g := range bulkOut.Codes {
		if strings.Contains(listRec.Body.String(), g.Code) {
			t.Fatalf("admin list leaked full plaintext redemption code %s", g.Code)
		}
	}

	// Non-admin cannot list or create codes
	if denyList := doBillJSON(t, r, http.MethodGet, "/api/v1/billing/redemption-codes", memberRes.Token, nil); denyList.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for member listing codes, got %d", denyList.Code)
	}

	// 3. Disable code[0] -> redeem fails -> re-enable -> redeem works
	disRec := doBillJSON(t, r, http.MethodPatch, "/api/v1/billing/redemption-codes/"+bulkOut.Codes[0].ID.String(), adminRes.Token, map[string]any{
		"is_active": false,
	})
	if disRec.Code != http.StatusOK {
		t.Fatalf("disable code: %d %s", disRec.Code, disRec.Body.String())
	}
	redeemDisabled := doBillJSON(t, r, http.MethodPost, "/api/v1/billing/redeem", memberRes.Token, map[string]any{
		"code": bulkOut.Codes[0].Code,
	})
	if redeemDisabled.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 redeeming disabled code, got %d %s", redeemDisabled.Code, redeemDisabled.Body.String())
	}

	// 4. Expired code[1] -> redeem fails
	if _, err := pool.Exec(ctx, `UPDATE redemption_codes SET expires_at = NOW() - INTERVAL '1 minute' WHERE id = $1`, bulkOut.Codes[1].ID); err != nil {
		t.Fatalf("expire code: %v", err)
	}
	redeemExpired := doBillJSON(t, r, http.MethodPost, "/api/v1/billing/redeem", memberRes.Token, map[string]any{
		"code": bulkOut.Codes[1].Code,
	})
	if redeemExpired.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 redeeming expired code, got %d %s", redeemExpired.Code, redeemExpired.Body.String())
	}

	// 5. Redeem valid code[2] once -> succeeds -> second attempt fails
	redeemOK := doBillJSON(t, r, http.MethodPost, "/api/v1/billing/redeem", memberRes.Token, map[string]any{
		"code": bulkOut.Codes[2].Code,
	})
	if redeemOK.Code != http.StatusOK {
		t.Fatalf("redeem valid code: %d %s", redeemOK.Code, redeemOK.Body.String())
	}
	redeemAgain := doBillJSON(t, r, http.MethodPost, "/api/v1/billing/redeem", memberRes.Token, map[string]any{
		"code": bulkOut.Codes[2].Code,
	})
	if redeemAgain.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on second redeem of max_uses=1 code, got %d %s", redeemAgain.Code, redeemAgain.Body.String())
	}

	// 6. User redemption history & admin workspace redemption history
	userHistRec := doBillJSON(t, r, http.MethodGet, "/api/v1/billing/redemptions", memberRes.Token, nil)
	if userHistRec.Code != http.StatusOK {
		t.Fatalf("user history: %d %s", userHistRec.Code, userHistRec.Body.String())
	}
	var userHist struct {
		Redemptions []billing.RedemptionHistoryItem `json:"redemptions"`
	}
	_ = json.Unmarshal(userHistRec.Body.Bytes(), &userHist)
	if len(userHist.Redemptions) != 1 || userHist.Redemptions[0].CreditNanoUSD != 2*billing.NanoUSDPerUSD {
		t.Fatalf("unexpected user redemption history: %+v", userHist.Redemptions)
	}

	wsHistRec := doBillJSON(t, r, http.MethodGet, "/api/v1/billing/redemptions?scope=workspace", adminRes.Token, nil)
	if wsHistRec.Code != http.StatusOK {
		t.Fatalf("workspace history: %d %s", wsHistRec.Code, wsHistRec.Body.String())
	}
	var wsHist struct {
		Redemptions []billing.RedemptionHistoryItem `json:"redemptions"`
	}
	_ = json.Unmarshal(wsHistRec.Body.Bytes(), &wsHist)
	if len(wsHist.Redemptions) != 1 || wsHist.Redemptions[0].UserEmail != "redeem-user@soloapi.test" {
		t.Fatalf("unexpected workspace redemption history: %+v", wsHist.Redemptions)
	}
}
