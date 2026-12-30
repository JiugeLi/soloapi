package payment_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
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

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/internal/payment"
	"github.com/JiugeLi/soloapi/migrations"
)

var testMasterKey = []byte("0123456789abcdef0123456789abcdef")

type paymentTestEnv struct {
	pool     *pgxpool.Pool
	router   http.Handler
	authSvc  *auth.Service
	ledger   *billing.Ledger
	paySvc   *payment.Service
	wsID     uuid.UUID
	appID    uuid.UUID
	ownerID  uuid.UUID
	ownerTok string
	buyerID  uuid.UUID
	buyerTok string
	pkgID    uuid.UUID
}

func testDSN() string {
	if dsn := os.Getenv("TEST_DATABASE_URL"); dsn != "" {
		return dsn
	}
	return "postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable"
}

func setupPaymentEnv(t *testing.T) *paymentTestEnv {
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
	ledger := billing.NewLedger(pool)
	paySvc := payment.NewService(pool, ledger, testMasterKey)
	paySvc.SetPublicOrigin("https://portal.test.local")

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

	buyer, buyerToken, err := authSvc.Register(ctx, initRes.WorkspaceID, initRes.AppID, "buyer@example.com", "BuyerPass123!", "Buyer")
	if err != nil {
		t.Fatalf("register buyer: %v", err)
	}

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
		ID uuid.UUID `json:"id"`
	}
	_ = json.Unmarshal(pkgRec.Body.Bytes(), &pkg)

	return &paymentTestEnv{
		pool:     pool,
		router:   r,
		authSvc:  authSvc,
		ledger:   ledger,
		paySvc:   paySvc,
		wsID:     initRes.WorkspaceID,
		appID:    initRes.AppID,
		ownerID:  initRes.UserID,
		ownerTok: initRes.Token,
		buyerID:  buyer.UserID,
		buyerTok: buyerToken,
		pkgID:    pkg.ID,
	}
}

func signStripePayload(secret string, ts int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(fmt.Sprintf("%d.", ts)))
	mac.Write(body)
	return fmt.Sprintf("t=%d,v1=%s", ts, hex.EncodeToString(mac.Sum(nil)))
}

func TestStripeWebhookIdempotencyAndRefund(t *testing.T) {
	env := setupPaymentEnv(t)
	ctx := context.Background()

	var refundCalls atomic.Int32
	mockStripe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/account":
			_, _ = io.WriteString(w, `{"id":"acct_test_main"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/refunds":
			refundCalls.Add(1)
			_, _ = io.WriteString(w, `{"id":"re_test_001","status":"succeeded","amount":1000,"currency":"usd","payment_intent":"pi_stripe_001"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockStripe.Close()

	webhookSecret := "whsec_test_123456"
	acctRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/accounts", env.ownerTok, map[string]any{
		"provider": "stripe",
		"name":     "ws-stripe",
		"config": map[string]any{
			"api_base_url":   mockStripe.URL,
			"secret_key":     "sk_test_123",
			"webhook_secret": webhookSecret,
		},
	})
	if acctRec.Code != http.StatusCreated {
		t.Fatalf("create payment account: %d %s", acctRec.Code, acctRec.Body.String())
	}
	var acct struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(acctRec.Body.Bytes(), &acct)

	ordRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/orders", env.buyerTok, map[string]any{
		"package_id":         env.pkgID.String(),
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
				"id":             "cs_test_001",
				"payment_status": "paid",
				"payment_intent": "pi_stripe_001",
				"amount_total":   1000,
				"currency":       "usd",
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
	env.router.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad signature, got %d", recBad.Code)
	}

	// Send valid signed Stripe webhook TWICE to verify idempotency
	for i := range 2 {
		sig := signStripePayload(webhookSecret, time.Now().Unix(), eventPayload)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/payment/webhooks/stripe/"+acct.ID, bytes.NewReader(eventPayload))
		req.Header.Set("Stripe-Signature", sig)
		rec := httptest.NewRecorder()
		env.router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("webhook delivery %d failed: %d %s", i, rec.Code, rec.Body.String())
		}
	}

	w, err := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	if err != nil {
		t.Fatalf("get wallet: %v", err)
	}
	if w.BalanceNanoUSD != 10*billing.NanoUSDPerUSD {
		t.Fatalf("expected 10 USD credited exactly once, got %d", w.BalanceNanoUSD)
	}

	// Spend $2 before refunding so refund leaves -$2.00 negative balance
	hold, err := env.ledger.Reserve(ctx, billing.ReserveInput{
		WorkspaceID:    env.wsID,
		AppID:          env.appID,
		UserID:         env.buyerID,
		HoldType:       billing.HoldRequest,
		AmountNanoUSD:  2 * billing.NanoUSDPerUSD,
		IdempotencyKey: "spend-2",
	})
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if _, err := env.ledger.SettleHold(ctx, hold.ID, 2*billing.NanoUSDPerUSD, "settle-2"); err != nil {
		t.Fatalf("settle: %v", err)
	}

	// Refund order via Stripe provider
	refRec := callJSONWithHeaders(t, env.router, http.MethodPost, "/api/v1/payment/orders/"+order.ID+"/refund", env.ownerTok, map[string]string{
		"Idempotency-Key": "op-refund-initial-1",
	}, map[string]any{"reason": "requested_by_customer"})
	if refRec.Code != http.StatusOK {
		t.Fatalf("refund failed: %d %s", refRec.Code, refRec.Body.String())
	}
	if refundCalls.Load() != 1 {
		t.Fatalf("expected 1 Stripe refund call, got %d", refundCalls.Load())
	}

	wAfter, err := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	if err != nil {
		t.Fatalf("get wallet after refund: %v", err)
	}
	if wAfter.BalanceNanoUSD != -2*billing.NanoUSDPerUSD {
		t.Fatalf("expected -2 USD after refund, got %d", wAfter.BalanceNanoUSD)
	}
	if err := env.ledger.ReconcileWallet(ctx, wAfter.ID); err != nil {
		t.Fatalf("reconcile after refund: %v", err)
	}
}

func TestPaymentMigrationUpgradeFrom0004(t *testing.T) {
	ctx := context.Background()
	pool, err := db.Connect(ctx, testDSN())
	if err != nil {
		t.Fatalf("connect test db: %v", err)
	}
	defer pool.Close()

	// Reset schema cleanly to test upgrading from 0001..0004 to 0005.
	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`)
		_ = db.Migrate(context.Background(), pool, migrations.FS)
	})

	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	var pre0005 []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".sql") && e.Name() < "0005_" {
			pre0005 = append(pre0005, e.Name())
		}
	}
	sort.Strings(pre0005)
	if _, err := pool.Exec(ctx, `CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW())`); err != nil {
		t.Fatal(err)
	}
	for _, name := range pre0005 {
		b, err := fs.ReadFile(migrations.FS, name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(b)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, name); err != nil {
			t.Fatal(err)
		}
	}

	wsID, appID, userID, acctID, paidOrderID, refundedOrderID := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO workspaces (id, slug, name, is_default) VALUES ($1,'upg','Upgrade WS',true)`, wsID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO apps (id, workspace_id, slug, name, kind, is_default) VALUES ($1,$2,'solomux','SoloMux','solomux',true)`, appID, wsID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, workspace_id, app_id, email, password_hash, system_role) VALUES ($1,$2,$3,'u@upg.test','h','owner')`, userID, wsID, appID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO payment_accounts (id, workspace_id, provider, name, encrypted_config, nonce, is_active) VALUES ($1,$2,'stripe','Legacy Stripe','\x01','\x02',false)`, acctID, wsID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO recharge_orders (id, workspace_id, app_id, user_id, payment_account_id, provider, credit_nano_usd, price_minor, currency, status) VALUES ($1,$2,$3,$4,$5,'stripe',1000000000,100,'USD','paid'), ($6,$2,$3,$4,$5,'stripe',2000000000,200,'USD','refunded')`, paidOrderID, wsID, appID, userID, acctID, refundedOrderID); err != nil {
		t.Fatal(err)
	}

	// Now apply full migrations (0005).
	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("upgrade to 0005 failed: %v", err)
	}

	paySvc := payment.NewService(pool, billing.NewLedger(pool), testMasterKey)
	refOrder, err := paySvc.GetOrder(ctx, wsID, refundedOrderID, nil)
	if err != nil {
		t.Fatalf("get legacy refunded order: %v", err)
	}
	if refOrder.OrderNo == "" || refOrder.RefundedMinor != 200 || refOrder.RefundStatus != "confirmed" {
		t.Fatalf("unexpected backfilled refunded order: %+v", refOrder)
	}
	accts, err := paySvc.ListPaymentAccounts(ctx, wsID)
	if err != nil || len(accts) != 1 || accts[0].WebhookAccountID != acctID.String() || accts[0].Status != "disabled" {
		t.Fatalf("unexpected upgraded payment accounts: %+v err=%v", accts, err)
	}
}

func TestStripeCheckoutLifecycleSyncCancelExpiryAndDisabledChannel(t *testing.T) {
	env := setupPaymentEnv(t)
	ctx := context.Background()

	var (
		mu            sync.Mutex
		createCalls   int
		expireCalls   int
		sessPaid      bool
		sessExpired   bool
		lastSessionID = "cs_live_mock_1"
	)

	mockStripe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/account":
			_, _ = io.WriteString(w, `{"id":"acct_ws_01"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/checkout/sessions":
			mu.Lock()
			createCalls++
			sid := fmt.Sprintf("cs_live_mock_%d", createCalls)
			lastSessionID = sid
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             sid,
				"url":            "https://checkout.stripe.test/pay/" + sid,
				"status":         "open",
				"payment_status": "unpaid",
				"amount_total":   1000,
				"currency":       "usd",
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/checkout/sessions/"):
			sid := strings.TrimPrefix(r.URL.Path, "/v1/checkout/sessions/")
			mu.Lock()
			paid := sessPaid
			exp := sessExpired
			mu.Unlock()
			status := "open"
			payStatus := "unpaid"
			if paid {
				status = "complete"
				payStatus = "paid"
			} else if exp {
				status = "expired"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             sid,
				"status":         status,
				"payment_status": payStatus,
				"payment_intent": "pi_sync_" + sid,
				"amount_total":   1000,
				"currency":       "usd",
				"presentment_details": map[string]any{
					"presentment_amount":   7250,
					"presentment_currency": "cny",
				},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/expire"):
			mu.Lock()
			expireCalls++
			paid := sessPaid
			sid := lastSessionID
			mu.Unlock()
			if paid {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":{"code":"checkout_session_expired","message":"cannot expire completed session"}}`)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             sid,
				"status":         "expired",
				"payment_status": "unpaid",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/refunds":
			_, _ = io.WriteString(w, `{"id":"re_hist_01","status":"succeeded","amount":1000,"currency":"usd","payment_intent":"pi_sync_cs_live_mock_1"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockStripe.Close()

	// Before configuring any account, methods list is empty and checkout fails cleanly (no hardcoded manual fallback).
	mRec := callJSON(t, env.router, http.MethodGet, "/api/v1/payment/methods", env.buyerTok, nil)
	if mRec.Code != http.StatusOK || !strings.Contains(mRec.Body.String(), `"methods":[]`) {
		t.Fatalf("expected empty methods before setup, got %d %s", mRec.Code, mRec.Body.String())
	}
	failChk := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/checkout", env.buyerTok, map[string]any{
		"package_id": env.pkgID.String(),
	})
	if failChk.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when no channel configured, got %d %s", failChk.Code, failChk.Body.String())
	}

	// Create Stripe account
	acctRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/accounts", env.ownerTok, map[string]any{
		"provider": "stripe",
		"name":     "Stripe Primary",
		"config": map[string]any{
			"api_base_url":   mockStripe.URL,
			"secret_key":     "sk_test_001",
			"webhook_secret": "whsec_001",
			"currency":       "USD",
		},
	})
	if acctRec.Code != http.StatusCreated {
		t.Fatalf("create account: %d %s", acctRec.Code, acctRec.Body.String())
	}
	var acct struct {
		ID         string `json:"id"`
		MerchantID string `json:"merchant_id"`
	}
	_ = json.Unmarshal(acctRec.Body.Bytes(), &acct)
	if acct.MerchantID != "acct_ws_01" {
		t.Fatalf("expected merchant_id acct_ws_01, got %q", acct.MerchantID)
	}

	// Buyer creates checkout with Idempotency-Key twice -> single Stripe session created
	var chk1, chk2 struct {
		Order struct {
			ID                string `json:"id"`
			Status            string `json:"status"`
			CheckoutSessionID string `json:"checkout_session_id"`
			MerchantID        string `json:"merchant_id"`
		} `json:"order"`
		CheckoutURL string `json:"checkout_url"`
	}
	rec1 := callJSONWithHeaders(t, env.router, http.MethodPost, "/api/v1/payment/checkout", env.buyerTok, map[string]string{
		"Idempotency-Key": "chk-idem-1234",
	}, map[string]any{
		"package_id": env.pkgID.String(),
		"provider":   "stripe",
	})
	if rec1.Code != http.StatusCreated {
		t.Fatalf("checkout 1: %d %s", rec1.Code, rec1.Body.String())
	}
	_ = json.Unmarshal(rec1.Body.Bytes(), &chk1)

	rec2 := callJSONWithHeaders(t, env.router, http.MethodPost, "/api/v1/payment/checkout", env.buyerTok, map[string]string{
		"Idempotency-Key": "chk-idem-1234",
	}, map[string]any{
		"package_id": env.pkgID.String(),
		"provider":   "stripe",
	})
	if rec2.Code != http.StatusCreated {
		t.Fatalf("checkout 2 replay: %d %s", rec2.Code, rec2.Body.String())
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &chk2)
	if chk1.Order.ID != chk2.Order.ID || createCalls != 1 {
		t.Fatalf("expected idempotent checkout reuse (createCalls=%d): %s vs %s", createCalls, chk1.Order.ID, chk2.Order.ID)
	}

	// Browser return sync while unpaid -> must NOT credit wallet
	syncUnpaid := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/orders/"+chk1.Order.ID+"/sync", env.buyerTok, nil)
	if syncUnpaid.Code != http.StatusOK {
		t.Fatalf("sync unpaid: %d %s", syncUnpaid.Code, syncUnpaid.Body.String())
	}
	w, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	if w.BalanceNanoUSD != 0 {
		t.Fatalf("unpaid sync granted credits: %d", w.BalanceNanoUSD)
	}

	// Flip mock Stripe session to paid -> sync credits once; subsequent cancel must return 409
	mu.Lock()
	sessPaid = true
	mu.Unlock()

	cancelPaid := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/orders/"+chk1.Order.ID+"/cancel", env.buyerTok, nil)
	if cancelPaid.Code != http.StatusConflict {
		t.Fatalf("expected 409 canceling paid session, got %d %s", cancelPaid.Code, cancelPaid.Body.String())
	}
	w, _ = env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	if w.BalanceNanoUSD != 10*billing.NanoUSDPerUSD {
		t.Fatalf("expected 10 USD credited after paid sync/cancel-race, got %d", w.BalanceNanoUSD)
	}

	// Create a second unpaid order, test cancel, then test expiry + retry pay
	mu.Lock()
	sessPaid = false
	mu.Unlock()
	ord2Rec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/checkout", env.buyerTok, map[string]any{
		"package_id": env.pkgID.String(),
		"provider":   "stripe",
	})
	var ord2 struct {
		Order struct {
			ID string `json:"id"`
		} `json:"order"`
	}
	_ = json.Unmarshal(ord2Rec.Body.Bytes(), &ord2)

	cancelUnpaid := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/orders/"+ord2.Order.ID+"/cancel", env.buyerTok, nil)
	if cancelUnpaid.Code != http.StatusOK || expireCalls == 0 {
		t.Fatalf("expected 200 cancel with Stripe expire call, got %d expireCalls=%d %s", cancelUnpaid.Code, expireCalls, cancelUnpaid.Body.String())
	}

	// Create a third order, expire it, then retry payment
	ord3Rec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/checkout", env.buyerTok, map[string]any{
		"package_id": env.pkgID.String(),
		"provider":   "stripe",
	})
	var ord3 struct {
		Order struct {
			ID string `json:"id"`
		} `json:"order"`
	}
	_ = json.Unmarshal(ord3Rec.Body.Bytes(), &ord3)
	if _, err := env.pool.Exec(ctx, `UPDATE recharge_orders SET expires_at = NOW() - INTERVAL '1 minute' WHERE id = $1`, ord3.Order.ID); err != nil {
		t.Fatal(err)
	}
	expiredCount, err := env.paySvc.ExpirePendingOrders(ctx, time.Now())
	if err != nil || expiredCount != 1 {
		t.Fatalf("expected 1 expired order, got %d err=%v", expiredCount, err)
	}
	retryRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/orders/"+ord3.Order.ID+"/pay", env.buyerTok, map[string]any{})
	if retryRec.Code != http.StatusOK {
		t.Fatalf("retry pay after expiry failed: %d %s", retryRec.Code, retryRec.Body.String())
	}

	// Disable Stripe channel: new checkout must fail, while historical lookup & refund on order 1 still succeed!
	disRec := callJSON(t, env.router, http.MethodPatch, "/api/v1/payment/accounts/"+acct.ID, env.ownerTok, map[string]any{
		"is_active": false,
	})
	if disRec.Code != http.StatusOK {
		t.Fatalf("disable account: %d %s", disRec.Code, disRec.Body.String())
	}
	blockedNew := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/checkout", env.buyerTok, map[string]any{
		"package_id": env.pkgID.String(),
		"provider":   "stripe",
	})
	if blockedNew.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when channel disabled, got %d", blockedNew.Code)
	}
	histGet := callJSON(t, env.router, http.MethodGet, "/api/v1/payment/orders/"+chk1.Order.ID, env.buyerTok, nil)
	if histGet.Code != http.StatusOK {
		t.Fatalf("historical order lookup when disabled failed: %d %s", histGet.Code, histGet.Body.String())
	}
	histRef := callJSONWithHeaders(t, env.router, http.MethodPost, "/api/v1/payment/orders/"+chk1.Order.ID+"/refund", env.ownerTok, map[string]string{
		"Idempotency-Key": "hist-ref-01",
	}, map[string]any{})
	if histRef.Code != http.StatusOK {
		t.Fatalf("historical refund when disabled failed: %d %s", histRef.Code, histRef.Body.String())
	}
}

func TestWebhookVerificationGuardsDelayedAndMultiEvent(t *testing.T) {
	env := setupPaymentEnv(t)
	ctx := context.Background()

	webhookSecret := "whsec_guards_01"
	acctRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/accounts", env.ownerTok, map[string]any{
		"provider": "stripe",
		"name":     "Stripe Guards",
		"config": map[string]any{
			"merchant_id":    "acct_guard_01",
			"webhook_secret": webhookSecret,
		},
	})
	var acct struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(acctRec.Body.Bytes(), &acct)

	createOrder := func() string {
		r := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/orders", env.buyerTok, map[string]any{
			"package_id":         env.pkgID.String(),
			"payment_account_id": acct.ID,
			"provider":           "stripe",
		})
		var o struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(r.Body.Bytes(), &o)
		return o.ID
	}

	sendWebhook := func(ts int64, payload map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/payment/webhooks/stripe/"+acct.ID, bytes.NewReader(raw))
		req.Header.Set("Stripe-Signature", signStripePayload(webhookSecret, ts, raw))
		rec := httptest.NewRecorder()
		env.router.ServeHTTP(rec, req)
		return rec
	}

	order1 := createOrder()
	now := time.Now().Unix()

	// 1. Stale timestamp (>5 min) -> 401
	if rec := sendWebhook(now-600, map[string]any{"id": "evt_stale", "type": "checkout.session.completed"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for stale signature, got %d", rec.Code)
	}

	// 2. Unpaid checkout.session.completed -> ignored, 0 credits
	rec := sendWebhook(now, map[string]any{
		"id":   "evt_unpaid",
		"type": "checkout.session.completed",
		"data": map[string]any{"object": map[string]any{"id": "cs_u", "payment_status": "unpaid", "amount_total": 1000, "currency": "usd", "metadata": map[string]string{"order_id": order1}}},
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ignored":true`) {
		t.Fatalf("expected ignored unpaid session, got %d %s", rec.Code, rec.Body.String())
	}

	// 3. Mismatched total (999 vs 1000) -> 400
	if rec := sendWebhook(now, map[string]any{
		"id":   "evt_bad_amt",
		"type": "checkout.session.completed",
		"data": map[string]any{"object": map[string]any{"id": "cs_a", "payment_status": "paid", "amount_total": 999, "currency": "usd", "metadata": map[string]string{"order_id": order1}}},
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on amount mismatch, got %d %s", rec.Code, rec.Body.String())
	}

	// 4. Mismatched currency (EUR vs USD) -> 400
	if rec := sendWebhook(now, map[string]any{
		"id":   "evt_bad_cur",
		"type": "checkout.session.completed",
		"data": map[string]any{"object": map[string]any{"id": "cs_c", "payment_status": "paid", "amount_total": 1000, "currency": "eur", "metadata": map[string]string{"order_id": order1}}},
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on currency mismatch, got %d %s", rec.Code, rec.Body.String())
	}

	// 5. Wrong merchant / workspace: create second workspace & order, send webhook to ws1 account -> 400
	ws2ID, app2ID, user2ID := uuid.New(), uuid.New(), uuid.New()
	_, _ = env.pool.Exec(ctx, `INSERT INTO workspaces (id, slug, name, is_default) VALUES ($1,'other-ws','Other WS',false)`, ws2ID)
	_, _ = env.pool.Exec(ctx, `INSERT INTO apps (id, workspace_id, slug, name, kind, is_default) VALUES ($1,$2,'solomux','SoloMux','solomux',true)`, app2ID, ws2ID)
	_, _ = env.pool.Exec(ctx, `INSERT INTO users (id, workspace_id, app_id, email, password_hash, system_role) VALUES ($1,$2,$3,'other@ws.test','h','owner')`, user2ID, ws2ID, app2ID)
	otherOrderID := uuid.New()
	_, _ = env.pool.Exec(ctx, `INSERT INTO recharge_orders (id, order_no, workspace_id, app_id, user_id, provider, credit_nano_usd, price_minor, currency, status) VALUES ($1,'ORD-OTHER',$2,$3,$4,'stripe',1000000000,1000,'USD','pending')`, otherOrderID, ws2ID, app2ID, user2ID)
	if rec := sendWebhook(now, map[string]any{
		"id":   "evt_wrong_ws",
		"type": "checkout.session.completed",
		"data": map[string]any{"object": map[string]any{"id": "cs_w", "payment_status": "paid", "amount_total": 1000, "currency": "usd", "metadata": map[string]string{"order_id": otherOrderID.String()}}},
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on wrong workspace/merchant order, got %d %s", rec.Code, rec.Body.String())
	}

	w, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	if w.BalanceNanoUSD != 0 {
		t.Fatalf("rejected webhooks must not credit wallet: got %d", w.BalanceNanoUSD)
	}

	// 6. Delayed verified payment after order was cancelled/expired + multiple event types delivered concurrently -> credited ONCE!
	_, _ = env.pool.Exec(ctx, `UPDATE recharge_orders SET status = 'expired' WHERE id = $1`, order1)
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			evType := "checkout.session.completed"
			evObj := map[string]any{"id": "cs_late", "payment_status": "paid", "payment_intent": "pi_late", "amount_total": 1000, "currency": "usd", "metadata": map[string]string{"order_id": order1}}
			if idx%2 == 1 {
				evType = "payment_intent.succeeded"
				evObj = map[string]any{"id": "pi_late", "status": "succeeded", "amount_received": 1000, "currency": "usd", "metadata": map[string]string{"order_id": order1}}
			}
			r := sendWebhook(now, map[string]any{
				"id":   fmt.Sprintf("evt_late_%d", idx%3),
				"type": evType,
				"data": map[string]any{"object": evObj},
			})
			if r.Code != http.StatusOK {
				t.Errorf("concurrent delayed webhook %d failed: %d %s", idx, r.Code, r.Body.String())
			}
		}(i)
	}
	wg.Wait()

	wAfter, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	if wAfter.BalanceNanoUSD != 10*billing.NanoUSDPerUSD {
		t.Fatalf("expected 10 USD credited exactly once across delayed + multi-event + concurrent webhooks, got %d", wAfter.BalanceNanoUSD)
	}
	if err := env.ledger.ReconcileWallet(ctx, wAfter.ID); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	evRec := callJSON(t, env.router, http.MethodGet, "/api/v1/payment/events?limit=20", env.ownerTok, nil)
	if evRec.Code != http.StatusOK || !strings.Contains(evRec.Body.String(), "evt_bad_amt") {
		t.Fatalf("expected failed event recorded in /events, got %d %s", evRec.Code, evRec.Body.String())
	}
}

func TestWeChatPayV3CheckoutWebhookAndRefund(t *testing.T) {
	env := setupPaymentEnv(t)
	ctx := context.Background()

	// Generate merchant RSA key and platform RSA key + 32-byte APIv3 key
	merchKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	platKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	merchPKCS8, _ := x509.MarshalPKCS8PrivateKey(merchKey)
	merchPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: merchPKCS8}))
	platSPKI, _ := x509.MarshalPKIXPublicKey(&platKey.PublicKey)
	platPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: platSPKI}))
	apiV3Key := "0123456789abcdef0123456789abcdef"

	var nativeAuthHeader string
	mockWechat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v3/pay/transactions/native":
			nativeAuthHeader = r.Header.Get("Authorization")
			_, _ = io.WriteString(w, `{"code_url":"weixin://wxpay/bizpayurl?pr=mockqr123"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/v3/refund/domestic/refunds":
			var body struct {
				OutTradeNo  string `json:"out_trade_no"`
				OutRefundNo string `json:"out_refund_no"`
			}
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"refund_id":     "5030090001",
				"out_refund_no": body.OutRefundNo,
				"out_trade_no":  body.OutTradeNo,
				"status":        "PROCESSING",
				"amount":        map[string]any{"refund": 700, "total": 700, "currency": "CNY"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockWechat.Close()

	// Create CNY package & WeChat Pay v3 account
	cnyPkgRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/packages", env.ownerTok, map[string]any{
		"name":            "CNY Pack",
		"credit_nano_usd": 1 * billing.NanoUSDPerUSD,
		"price_minor":     700,
		"currency":        "CNY",
	})
	if cnyPkgRec.Code != http.StatusCreated {
		t.Fatalf("create cny pkg: %d %s", cnyPkgRec.Code, cnyPkgRec.Body.String())
	}
	var cnyPkg struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(cnyPkgRec.Body.Bytes(), &cnyPkg)

	acctRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/accounts", env.ownerTok, map[string]any{
		"provider": "wechat",
		"name":     "WeChat Primary",
		"config": map[string]any{
			"api_base_url":            mockWechat.URL,
			"mch_id":                  "1900000109",
			"app_id":                  "wx1234567890",
			"serial_no":               "SERIAL_MERCH_1",
			"private_key_pem":         merchPEM,
			"api_v3_key":              apiV3Key,
			"platform_public_key_id":  "PUB_KEY_ID_1",
			"platform_public_key_pem": platPEM,
		},
	})
	if acctRec.Code != http.StatusCreated {
		t.Fatalf("create wechat acct: %d %s", acctRec.Code, acctRec.Body.String())
	}
	var acct struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(acctRec.Body.Bytes(), &acct)

	chkRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/checkout", env.buyerTok, map[string]any{
		"package_id": cnyPkg.ID,
		"provider":   "wechat",
	})
	if chkRec.Code != http.StatusCreated {
		t.Fatalf("wechat checkout: %d %s", chkRec.Code, chkRec.Body.String())
	}
	if !strings.HasPrefix(nativeAuthHeader, "WECHATPAY2-SHA256-RSA2048 ") {
		t.Fatalf("expected WECHATPAY2-SHA256-RSA2048 auth header, got %q", nativeAuthHeader)
	}
	var chk struct {
		Order struct {
			ID      string `json:"id"`
			OrderNo string `json:"order_no"`
		} `json:"order"`
		QRCodeURL string `json:"qr_code_url"`
	}
	_ = json.Unmarshal(chkRec.Body.Bytes(), &chk)
	if chk.QRCodeURL != "weixin://wxpay/bizpayurl?pr=mockqr123" {
		t.Fatalf("unexpected qr_code_url: %q", chk.QRCodeURL)
	}

	encryptAndSendWechat := func(eventID, eventType string, plainObj any) *httptest.ResponseRecorder {
		plain, _ := json.Marshal(plainObj)
		block, _ := aes.NewCipher([]byte(apiV3Key))
		gcm, _ := cipher.NewGCM(block)
		nonce := "123456789012"
		aad := "transaction"
		ct := gcm.Seal(nil, []byte(nonce), plain, []byte(aad))

		bodyBytes, _ := json.Marshal(map[string]any{
			"id":         eventID,
			"event_type": eventType,
			"resource": map[string]any{
				"algorithm":       "AEAD_AES_256_GCM",
				"ciphertext":      base64.StdEncoding.EncodeToString(ct),
				"associated_data": aad,
				"nonce":           nonce,
			},
		})
		ts := fmt.Sprintf("%d", time.Now().Unix())
		wnonce := "nonce-abc-123"
		msg := ts + "\n" + wnonce + "\n" + string(bodyBytes) + "\n"
		digest := sha256.Sum256([]byte(msg))
		sig, _ := rsa.SignPKCS1v15(rand.Reader, platKey, crypto.SHA256, digest[:])

		req := httptest.NewRequest(http.MethodPost, "/api/v1/payment/webhooks/wechat/"+acct.ID, bytes.NewReader(bodyBytes))
		req.Header.Set("Wechatpay-Serial", "PUB_KEY_ID_1")
		req.Header.Set("Wechatpay-Timestamp", ts)
		req.Header.Set("Wechatpay-Nonce", wnonce)
		req.Header.Set("Wechatpay-Signature", base64.StdEncoding.EncodeToString(sig))
		rec := httptest.NewRecorder()
		env.router.ServeHTTP(rec, req)
		return rec
	}

	// Wrong mchid must be rejected (400)
	if rec := encryptAndSendWechat("ev_wx_bad_mch", "TRANSACTION.SUCCESS", map[string]any{
		"appid": "wx1234567890", "mchid": "999999", "out_trade_no": chk.Order.OrderNo,
		"transaction_id": "4200001", "trade_state": "SUCCESS",
		"amount": map[string]any{"total": 700, "currency": "CNY"},
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on wrong mchid, got %d %s", rec.Code, rec.Body.String())
	}

	// Valid TRANSACTION.SUCCESS delivered twice -> credited once
	for i := range 2 {
		rec := encryptAndSendWechat("ev_wx_paid_1", "TRANSACTION.SUCCESS", map[string]any{
			"appid": "wx1234567890", "mchid": "1900000109", "out_trade_no": chk.Order.OrderNo,
			"transaction_id": "4200001", "trade_state": "SUCCESS",
			"amount": map[string]any{"total": 700, "currency": "CNY"},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("wechat webhook %d failed: %d %s", i, rec.Code, rec.Body.String())
		}
	}
	w, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	if w.BalanceNanoUSD != 1*billing.NanoUSDPerUSD {
		t.Fatalf("expected 1 USD credited once, got %d", w.BalanceNanoUSD)
	}

	// Trigger WeChat refund -> provider returns PROCESSING (202 Accepted, balance NOT reversed yet!)
	refRec := callJSONWithHeaders(t, env.router, http.MethodPost, "/api/v1/payment/orders/"+chk.Order.ID+"/refund", env.ownerTok, map[string]string{
		"Idempotency-Key": "wx-ref-01",
	}, map[string]any{})
	if refRec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 pending for PROCESSING wechat refund, got %d %s", refRec.Code, refRec.Body.String())
	}
	w, _ = env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	if w.BalanceNanoUSD != 1*billing.NanoUSDPerUSD {
		t.Fatalf("pending refund must NOT reverse balance yet, got %d", w.BalanceNanoUSD)
	}

	// Send REFUND.SUCCESS webhook -> confirms refund & reverses credits once
	refWh := encryptAndSendWechat("ev_wx_ref_1", "REFUND.SUCCESS", map[string]any{
		"mchid": "1900000109", "out_trade_no": chk.Order.OrderNo,
		"out_refund_no": "", "refund_id": "5030090001", "refund_status": "SUCCESS",
		"amount": map[string]any{"refund": 700, "total": 700, "currency": "CNY"},
	})
	if refWh.Code != http.StatusOK {
		t.Fatalf("wechat refund webhook failed: %d %s", refWh.Code, refWh.Body.String())
	}
	w, _ = env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	if w.BalanceNanoUSD != 0 {
		t.Fatalf("expected 0 balance after confirmed wechat refund, got %d", w.BalanceNanoUSD)
	}
	if err := env.ledger.ReconcileWallet(ctx, w.ID); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
}

func TestProviderRefundFailureTimeoutConcurrencyAndCrashRecovery(t *testing.T) {
	env := setupPaymentEnv(t)
	ctx := context.Background()

	var (
		mu            sync.Mutex
		mode          = "fail_400"
		refundCalls   atomic.Int32
		refundReads   atomic.Int32
		refundEntered = make(chan struct{}, 1)
		refundGate    = make(chan struct{})
	)
	var releaseRefundOnce sync.Once
	releaseRefund := func() { releaseRefundOnce.Do(func() { close(refundGate) }) }
	mockStripe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/v1/account" {
			_, _ = io.WriteString(w, `{"id":"acct_rf_test"}`)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/refunds" {
			refundCalls.Add(1)
			mu.Lock()
			m := mode
			mu.Unlock()
			switch m {
			case "fail_400":
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":{"code":"charge_already_disputed","message":"cannot refund disputed charge"}}`)
			case "fail_500":
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, `{"error":{"message":"upstream timeout"}}`)
			case "wrong_amount":
				_, _ = io.WriteString(w, `{"id":"re_pi_rf_4","status":"succeeded","amount":200,"currency":"usd","payment_intent":"pi_rf_4"}`)
			case "succeed", "succeed_blocked":
				if m == "succeed_blocked" {
					select {
					case refundEntered <- struct{}{}:
					default:
					}
					<-refundGate
				} else {
					time.Sleep(30 * time.Millisecond)
				}
				_ = r.ParseForm()
				pi := r.FormValue("payment_intent")
				if pi == "" {
					pi = "default"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":             "re_" + pi,
					"status":         "succeeded",
					"amount":         1000,
					"currency":       "usd",
					"payment_intent": pi,
				})
			}
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/refunds/") {
			rid := strings.TrimPrefix(r.URL.Path, "/v1/refunds/")
			if rid == "re_pi_rf_4" && refundReads.Add(1) == 1 {
				_, _ = io.WriteString(w, `{"id":"re_pi_rf_4","status":"succeeded","amount":1000,"currency":"eur","payment_intent":"pi_rf_4"}`)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             rid,
				"status":         "succeeded",
				"amount":         1000,
				"currency":       "usd",
				"payment_intent": strings.TrimPrefix(rid, "re_"),
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mockStripe.Close()
	defer releaseRefund()

	acctRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/accounts", env.ownerTok, map[string]any{
		"provider": "stripe",
		"name":     "Stripe Refund Matrix",
		"config": map[string]any{
			"api_base_url":   mockStripe.URL,
			"secret_key":     "sk_test_rf",
			"webhook_secret": "whsec_rf",
		},
	})
	var acct struct {
		ID uuid.UUID `json:"id"`
	}
	_ = json.Unmarshal(acctRec.Body.Bytes(), &acct)

	seedPaidOrder := func(pi string) string {
		r := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/orders", env.buyerTok, map[string]any{
			"package_id":         env.pkgID.String(),
			"payment_account_id": acct.ID.String(),
			"provider":           "stripe",
		})
		var o struct {
			ID uuid.UUID `json:"id"`
		}
		_ = json.Unmarshal(r.Body.Bytes(), &o)
		_, err := env.paySvc.MarkOrderPaid(ctx, o.ID, &acct.ID, "stripe", "evt_"+pi, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = env.pool.Exec(ctx, `UPDATE recharge_orders SET payment_intent_id = $2 WHERE id = $1`, o.ID, pi)
		return o.ID.String()
	}

	// 1. Definitive 4xx provider error -> order stays paid, refund_status = 'failed', wallet untouched
	order1 := seedPaidOrder("pi_rf_1")
	failRec := callJSONWithHeaders(t, env.router, http.MethodPost, "/api/v1/payment/orders/"+order1+"/refund", env.ownerTok, map[string]string{
		"Idempotency-Key": "rf-fail-1",
	}, map[string]any{})
	if failRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on definitive provider rejection, got %d %s", failRec.Code, failRec.Body.String())
	}
	o1, _ := env.paySvc.GetOrder(ctx, env.wsID, uuid.MustParse(order1), nil)
	if o1.Status != "paid" || o1.RefundStatus != "failed" {
		t.Fatalf("expected order paid + refund_status=failed, got status=%s refund_status=%s", o1.Status, o1.RefundStatus)
	}
	w, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	if w.BalanceNanoUSD != 10*billing.NanoUSDPerUSD {
		t.Fatalf("failed refund must not touch wallet: got %d", w.BalanceNanoUSD)
	}

	// 2. Transient 502 timeout -> 202 pending, then retry with SAME operation key succeeds once
	mu.Lock()
	mode = "fail_500"
	mu.Unlock()
	pendRec := callJSONWithHeaders(t, env.router, http.MethodPost, "/api/v1/payment/orders/"+order1+"/refund", env.ownerTok, map[string]string{
		"Idempotency-Key": "rf-retry-1",
	}, map[string]any{})
	if pendRec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 pending on transient error, got %d %s", pendRec.Code, pendRec.Body.String())
	}
	w, _ = env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	if w.BalanceNanoUSD != 10*billing.NanoUSDPerUSD {
		t.Fatalf("pending refund must not reverse wallet yet, got %d", w.BalanceNanoUSD)
	}

	// Verify item appears in reconciliation queue
	recQueue := callJSON(t, env.router, http.MethodGet, "/api/v1/payment/reconciliation", env.ownerTok, nil)
	if recQueue.Code != http.StatusOK || !strings.Contains(recQueue.Body.String(), "rf-retry-1") {
		t.Fatalf("expected pending refund in reconciliation queue, got %d %s", recQueue.Code, recQueue.Body.String())
	}

	mu.Lock()
	mode = "succeed"
	mu.Unlock()
	okRec := callJSONWithHeaders(t, env.router, http.MethodPost, "/api/v1/payment/orders/"+order1+"/refund", env.ownerTok, map[string]string{
		"Idempotency-Key": "rf-retry-1",
	}, map[string]any{})
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on retry with same operation key, got %d %s", okRec.Code, okRec.Body.String())
	}
	w, _ = env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	if w.BalanceNanoUSD != 0 {
		t.Fatalf("expected 0 balance after retry confirmed, got %d", w.BalanceNanoUSD)
	}

	// 3. Simultaneous concurrent refund requests -> single provider refund call & single wallet debit.
	// Keep the winning provider call open until the other contenders have been rejected, so the
	// test does not depend on scheduling latency relative to a fast provider response.
	mu.Lock()
	mode = "succeed_blocked"
	mu.Unlock()
	order2 := seedPaidOrder("pi_rf_2")
	refundCalls.Store(0)
	type refundResult struct {
		code int
		body string
	}
	results := make(chan refundResult, 5)
	for i := range 5 {
		go func(idx int) {
			r := callJSONWithHeaders(t, env.router, http.MethodPost, "/api/v1/payment/orders/"+order2+"/refund", env.ownerTok, map[string]string{
				"Idempotency-Key": fmt.Sprintf("rf-conc-%d", idx),
			}, map[string]any{})
			results <- refundResult{code: r.Code, body: r.Body.String()}
		}(i)
	}
	select {
	case <-refundEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the winning refund to reach the provider")
	}
	okCount, confCount := 0, 0
	for range 4 {
		select {
		case res := <-results:
			if res.code != http.StatusConflict {
				t.Errorf("unexpected concurrent refund status %d %s", res.code, res.body)
				continue
			}
			confCount++
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for concurrent refund contenders to be rejected")
		}
	}
	if confCount != 4 {
		t.Fatalf("expected 4 conflicts while the first refund was pending, got %d", confCount)
	}
	releaseRefund()
	select {
	case res := <-results:
		if res.code != http.StatusOK {
			t.Fatalf("expected 200 for the winning refund, got %d %s", res.code, res.body)
		}
		okCount++
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the winning refund to complete")
	}
	if okCount != 1 || refundCalls.Load() != 1 {
		t.Fatalf("expected 1 success, 1 provider call; got ok=%d calls=%d", okCount, refundCalls.Load())
	}
	mu.Lock()
	mode = "succeed"
	mu.Unlock()

	// 4. Crash after provider succeeds before local confirmation -> ReconcileRefund recovers cleanly
	order3 := seedPaidOrder("pi_rf_3")
	env.paySvc.SetAfterRefundProviderHook(func() error {
		return errors.New("simulated worker crash before local confirm")
	})
	crashRec := callJSONWithHeaders(t, env.router, http.MethodPost, "/api/v1/payment/orders/"+order3+"/refund", env.ownerTok, map[string]string{
		"Idempotency-Key": "rf-crash-1",
	}, map[string]any{})
	env.paySvc.SetAfterRefundProviderHook(nil)
	if crashRec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 pending on post-provider crash, got %d %s", crashRec.Code, crashRec.Body.String())
	}
	var crashBody struct {
		Refund struct {
			ID string `json:"id"`
		} `json:"refund"`
	}
	_ = json.Unmarshal(crashRec.Body.Bytes(), &crashBody)

	// Reconcile recovers from Stripe GET /v1/refunds/re_ok_001 and reverses credits exactly once
	reconcileRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/refunds/"+crashBody.Refund.ID+"/reconcile", env.ownerTok, nil)
	if reconcileRec.Code != http.StatusOK {
		t.Fatalf("reconcile after crash failed: %d %s", reconcileRec.Code, reconcileRec.Body.String())
	}
	wFinal, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	if wFinal.BalanceNanoUSD != 0 {
		t.Fatalf("expected 0 USD after all 3 orders refunded, got %d", wFinal.BalanceNanoUSD)
	}
	if err := env.ledger.ReconcileWallet(ctx, wFinal.ID); err != nil {
		t.Fatalf("final wallet reconcile: %v", err)
	}

	// 5. A successful response with a mismatched amount or currency must not reverse the requested credit.
	order4 := seedPaidOrder("pi_rf_4")
	mu.Lock()
	mode = "wrong_amount"
	mu.Unlock()
	refundCalls.Store(0)
	retry := func(amount int) *httptest.ResponseRecorder {
		return callJSONWithHeaders(t, env.router, http.MethodPost, "/api/v1/payment/orders/"+order4+"/refund", env.ownerTok,
			map[string]string{"Idempotency-Key": "rf-mismatch"}, map[string]any{"amount_minor": amount})
	}
	pending := retry(1000)
	if pending.Code != http.StatusAccepted {
		wallet, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
		t.Fatalf("Stripe confirmed 200 of 1000, got HTTP %d and wallet %d, want 202 and unchanged balance", pending.Code, wallet.BalanceNanoUSD)
	}
	var result struct {
		Refund payment.PaymentRefund `json:"refund"`
	}
	if err := json.Unmarshal(pending.Body.Bytes(), &result); err != nil || result.Refund.ProviderRefundID != "re_pi_rf_4" {
		t.Fatalf("missing original provider refund: %s", pending.Body.String())
	}
	if conflict := retry(200); conflict.Code != http.StatusConflict || refundReads.Load() != 0 {
		t.Fatal("changed amount must conflict before contacting Stripe")
	}
	reconcile := func() int {
		return callJSON(t, env.router, http.MethodPost, "/api/v1/payment/refunds/"+result.Refund.ID.String()+"/reconcile", env.ownerTok, nil).Code
	}
	if code := reconcile(); code != http.StatusAccepted {
		t.Fatalf("wrong currency returned %d, want pending", code)
	}
	event := []byte(`{"id":"evt_wrong_amount","type":"refund.updated","data":{"object":{"id":"re_pi_rf_4","status":"succeeded","amount":200,"currency":"usd","payment_intent":"pi_rf_4"}}}`)
	now := time.Now()
	_, err := env.paySvc.VerifyAndApplyStripeWebhook(ctx, acct.ID.String(), signStripePayload("whsec_rf", now.Unix(), event), event, now)
	if !errors.Is(err, payment.ErrAmountMismatch) {
		t.Fatalf("mismatched webhook: %v", err)
	}
	refs, err := env.paySvc.ListRefundsForOrder(ctx, env.wsID, uuid.MustParse(order4))
	if err != nil || len(refs) != 1 || refs[0].Status != "pending" || refs[0].LedgerApplied {
		t.Fatalf("expected one pending refund, got %+v, %v", refs, err)
	}
	wallet, err := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	if err != nil || wallet.BalanceNanoUSD != 10*billing.NanoUSDPerUSD {
		t.Fatalf("wallet changed on mismatch: %v, %v", wallet, err)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		if code := reconcile(); code != http.StatusOK {
			t.Fatalf("reconciliation attempt %d returned HTTP %d", attempt, code)
		}
	}
	if refundCalls.Load() != 1 || refundReads.Load() != 2 {
		t.Fatal("expected one creation and two polls through recovery and replay")
	}
	wallet, err = env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	if err != nil || wallet.BalanceNanoUSD != 0 {
		t.Fatalf("expected one reversal after recovery: %v, %v", wallet, err)
	}
	if err := env.ledger.ReconcileWallet(ctx, wallet.ID); err != nil {
		t.Fatal(err)
	}
}

func callJSON(t *testing.T, h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	return callJSONWithHeaders(t, h, method, path, token, nil, body)
}

func callJSONWithHeaders(t *testing.T, h http.Handler, method, path, token string, headers map[string]string, body any) *httptest.ResponseRecorder {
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
