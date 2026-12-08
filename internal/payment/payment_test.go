package payment_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/internal/payment"
	"github.com/JiugeLi/soloapi/migrations"
)

var testMasterKey = []byte("0123456789abcdef0123456789abcdef")

func TestStripeWebhookIdempotencyAndRefund(t *testing.T) {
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

	authSvc := auth.NewService(pool)
	ledger := billing.NewLedger(pool)
	paySvc := payment.NewService(pool, ledger, testMasterKey)

	r := chi.NewRouter()
	r.Use(authSvc.WorkspaceMiddleware)
	authSvc.RegisterRoutes(r)
	ledger.RegisterRoutes(r, authSvc)
	paySvc.RegisterRoutes(r, authSvc)

	initRes, err := authSvc.SetupInit(ctx, auth.SetupInitInput{
		WorkspaceName: "Commerce WS",
		WorkspaceSlug: "commerce-ws",
		Email:         "owner@soloapi.dev",
		Password:      "StrongPass123!",
	})
	if err != nil {
		t.Fatalf("setup init: %v", err)
	}

	// Register regular product user
	user, userToken, err := authSvc.Register(ctx, initRes.WorkspaceID, initRes.AppID, "buyer@example.com", "BuyerPass123!", "Buyer")
	if err != nil {
		t.Fatalf("register buyer: %v", err)
	}

	// Admin creates Stripe payment account + $10 credit package
	webhookSecret := "whsec_test_123456"
	acctRec := callJSON(t, r, http.MethodPost, "/api/v1/payment/accounts", initRes.Token, map[string]any{
		"provider": "stripe",
		"name":     "ws-stripe",
		"config":   map[string]any{"webhook_secret": webhookSecret},
	})
	if acctRec.Code != http.StatusCreated {
		t.Fatalf("create payment account: %d %s", acctRec.Code, acctRec.Body.String())
	}
	var acct struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(acctRec.Body.Bytes(), &acct)

	pkgRec := callJSON(t, r, http.MethodPost, "/api/v1/payment/packages", initRes.Token, map[string]any{
		"name":            "Starter $10",
		"credit_nano_usd": 10 * billing.NanoUSDPerUSD,
		"price_minor":     1000,
		"currency":        "USD",
	})
	if pkgRec.Code != http.StatusCreated {
		t.Fatalf("create package: %d %s", pkgRec.Code, pkgRec.Body.String())
	}
	var pkg struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(pkgRec.Body.Bytes(), &pkg)

	// Buyer creates order
	ordRec := callJSON(t, r, http.MethodPost, "/api/v1/payment/orders", userToken, map[string]any{
		"package_id":         pkg.ID,
		"payment_account_id": acct.ID,
		"provider":           "stripe",
	})
	if ordRec.Code != http.StatusCreated {
		t.Fatalf("create order: %d %s", ordRec.Code, ordRec.Body.String())
	}
	var order struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(ordRec.Body.Bytes(), &order)

	eventPayload, _ := json.Marshal(map[string]any{
		"id":   "evt_stripe_001",
		"type": "checkout.session.completed",
		"data": map[string]any{
			"object": map[string]any{
				"metadata": map[string]string{
					"order_id": order.ID,
				},
			},
		},
	})

	// Invalid signature must fail with 401
	reqBad := httptest.NewRequest(http.MethodPost, "/api/v1/payment/webhooks/stripe/"+acct.ID, bytes.NewReader(eventPayload))
	reqBad.Header.Set("Stripe-Signature", "t=1700000000,v1=deadbeef")
	recBad := httptest.NewRecorder()
	r.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad signature, got %d", recBad.Code)
	}

	// Send valid signed Stripe webhook TWICE to verify idempotency
	for i := range 2 {
		ts := fmt.Sprintf("%d", time.Now().Unix())
		mac := hmac.New(sha256.New, []byte(webhookSecret))
		mac.Write([]byte(ts + "."))
		mac.Write(eventPayload)
		sig := fmt.Sprintf("t=%s,v1=%s", ts, hex.EncodeToString(mac.Sum(nil)))

		req := httptest.NewRequest(http.MethodPost, "/api/v1/payment/webhooks/stripe/"+acct.ID, bytes.NewReader(eventPayload))
		req.Header.Set("Stripe-Signature", sig)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("webhook delivery %d failed: %d %s", i, rec.Code, rec.Body.String())
		}
	}

	w, err := ledger.GetWallet(ctx, initRes.WorkspaceID, initRes.AppID, user.UserID)
	if err != nil {
		t.Fatalf("get wallet: %v", err)
	}
	if w.BalanceNanoUSD != 10*billing.NanoUSDPerUSD {
		t.Fatalf("expected 10 USD credited exactly once, got %d", w.BalanceNanoUSD)
	}

	// Spend $2 before refunding so refund leaves -$2.00 negative balance
	hold, err := ledger.Reserve(ctx, billing.ReserveInput{
		WorkspaceID:    initRes.WorkspaceID,
		AppID:          initRes.AppID,
		UserID:         user.UserID,
		HoldType:       billing.HoldRequest,
		AmountNanoUSD:  2 * billing.NanoUSDPerUSD,
		IdempotencyKey: "spend-2",
	})
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if _, err := ledger.SettleHold(ctx, hold.ID, 2*billing.NanoUSDPerUSD, "settle-2"); err != nil {
		t.Fatalf("settle: %v", err)
	}

	// Refund order
	refRec := callJSON(t, r, http.MethodPost, "/api/v1/payment/orders/"+order.ID+"/refund", initRes.Token, nil)
	if refRec.Code != http.StatusOK {
		t.Fatalf("refund failed: %d %s", refRec.Code, refRec.Body.String())
	}

	wAfter, err := ledger.GetWallet(ctx, initRes.WorkspaceID, initRes.AppID, user.UserID)
	if err != nil {
		t.Fatalf("get wallet after refund: %v", err)
	}
	if wAfter.BalanceNanoUSD != -2*billing.NanoUSDPerUSD {
		t.Fatalf("expected -2 USD after refund, got %d", wAfter.BalanceNanoUSD)
	}
	if err := ledger.ReconcileWallet(ctx, wAfter.ID); err != nil {
		t.Fatalf("reconcile after refund: %v", err)
	}
	_ = uuid.Nil
}

func callJSON(t *testing.T, h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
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
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}
