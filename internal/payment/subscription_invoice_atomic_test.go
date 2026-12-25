package payment_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/payment"
)

// TestSubscriptionInvoiceSettlementIsAtomicAcrossCreditFailure injects a
// transient ledger failure while a paid subscription invoice is settling. The
// invoice claim, subscription activation, wallet credit and quota grant must
// commit or roll back together; a Stripe retry of the same invoice must deliver
// the missing monthly credit and quota exactly once.
func TestSubscriptionInvoiceSettlementIsAtomicAcrossCreditFailure(t *testing.T) {
	runSubscriptionInvoiceAtomicityScenario(t, "ledger_entries")
}

// TestSubscriptionInvoiceQuotaFailureRollsBackCredit injects a failure while
// the monthly quota grant is created, after the invoice was claimed and the
// wallet credit ran. The earlier credit and claim must roll back together so a
// retry delivers both entitlements exactly once.
func TestSubscriptionInvoiceQuotaFailureRollsBackCredit(t *testing.T) {
	runSubscriptionInvoiceAtomicityScenario(t, "quota_grants")
}

func runSubscriptionInvoiceAtomicityScenario(t *testing.T, failureTable string) {
	t.Helper()
	env := setupPaymentEnv(t)
	ctx := context.Background()

	stripeMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/checkout/sessions":
			_, _ = w.Write([]byte(`{"id":"cs_sub_atomic","url":"https://checkout.stripe.test/pay/cs_sub_atomic","mode":"subscription","status":"open","payment_status":"unpaid"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer stripeMock.Close()

	whSecret := "whsec_sub_atomic_12345"
	acctRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/accounts", env.ownerTok, map[string]any{
		"provider": "stripe",
		"name":     "Stripe Subscriptions Atomic",
		"config": map[string]any{
			"merchant_id":    "acct_sub_atomic",
			"currency":       "USD",
			"secret_key":     "sk_test_sub_atomic",
			"webhook_secret": whSecret,
			"api_base_url":   stripeMock.URL,
		},
	})
	if acctRec.Code != http.StatusCreated {
		t.Fatalf("create stripe account: %d %s", acctRec.Code, acctRec.Body.String())
	}
	var acct payment.PaymentAccount
	_ = json.Unmarshal(acctRec.Body.Bytes(), &acct)

	planRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/plans", env.ownerTok, map[string]any{
		"slug":                    "pro-atomic",
		"name":                    "Pro Atomic",
		"billing_interval":        "month",
		"price_minor":             2000,
		"currency":                "USD",
		"monthly_credit_nano_usd": 20 * billing.NanoUSDPerUSD,
		"monthly_request_quota":   10,
	})
	if planRec.Code != http.StatusCreated {
		t.Fatalf("create plan: %d %s", planRec.Code, planRec.Body.String())
	}
	var plan payment.MembershipPlan
	_ = json.Unmarshal(planRec.Body.Bytes(), &plan)

	subRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/subscriptions", env.buyerTok, map[string]any{
		"plan_id":  plan.ID.String(),
		"provider": "stripe",
	})
	if subRec.Code != http.StatusCreated {
		t.Fatalf("subscribe: %d %s", subRec.Code, subRec.Body.String())
	}
	var subOut payment.SubscribeResult
	_ = json.Unmarshal(subRec.Body.Bytes(), &subOut)

	sendWebhook := func(eventID, eventType string, object any) *httptest.ResponseRecorder {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"id":   eventID,
			"type": eventType,
			"data": map[string]any{"object": object},
		})
		now := time.Now().UTC().Unix()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/payment/webhooks/stripe/"+acct.WebhookAccountID, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Stripe-Signature", signStripePayload(whSecret, now, raw))
		rec := httptest.NewRecorder()
		env.router.ServeHTTP(rec, req)
		return rec
	}

	whCheckout := sendWebhook("evt_atomic_cs_1", "checkout.session.completed", map[string]any{
		"id":                  "cs_sub_atomic",
		"mode":                "subscription",
		"status":              "complete",
		"payment_status":      "paid",
		"subscription":        "sub_stripe_atomic",
		"customer":            "cus_stripe_atomic",
		"amount_total":        2000,
		"currency":            "usd",
		"client_reference_id": subOut.Subscription.ID.String(),
		"metadata":            map[string]string{"subscription_id": subOut.Subscription.ID.String()},
	})
	if whCheckout.Code != http.StatusOK {
		t.Fatalf("checkout webhook: %d %s", whCheckout.Code, whCheckout.Body.String())
	}

	// Simulate a transient database failure at the selected settlement step.
	if _, err := env.pool.Exec(ctx, `
		CREATE OR REPLACE FUNCTION test_fail_subscription_invoice_settle() RETURNS trigger AS $$
		BEGIN
			RAISE EXCEPTION 'simulated transient settlement failure';
		END;
		$$ LANGUAGE plpgsql;
		CREATE TRIGGER test_fail_subscription_invoice_settle
			BEFORE INSERT ON `+failureTable+`
			FOR EACH ROW EXECUTE FUNCTION test_fail_subscription_invoice_settle();
	`); err != nil {
		t.Fatalf("install failure trigger: %v", err)
	}
	dropTrigger := func() {
		if _, err := env.pool.Exec(ctx, `
			DROP TRIGGER IF EXISTS test_fail_subscription_invoice_settle ON `+failureTable+`;
			DROP FUNCTION IF EXISTS test_fail_subscription_invoice_settle();
		`); err != nil {
			t.Fatalf("drop failure trigger: %v", err)
		}
	}
	defer dropTrigger()

	pStart := time.Now().UTC().Unix()
	pEnd := time.Now().UTC().Add(30 * 24 * time.Hour).Unix()
	whFailed := sendWebhook("evt_atomic_inv_1", "invoice.paid", map[string]any{
		"id":           "in_atomic_1",
		"subscription": "sub_stripe_atomic",
		"amount_paid":  2000,
		"currency":     "usd",
		"period_start": pStart,
		"period_end":   pEnd,
	})
	if whFailed.Code == http.StatusOK {
		t.Fatalf("expected invoice settlement to fail while %s is unavailable, got 200: %s", failureTable, whFailed.Body.String())
	}
	dropTrigger()

	wAfterFail, err := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	if err != nil {
		t.Fatalf("get wallet after failure: %v", err)
	}
	grantsAfterFail, err := env.ledger.ListQuotaGrants(ctx, env.wsID, env.appID, &env.buyerID)
	if err != nil {
		t.Fatalf("list grants after failure: %v", err)
	}
	if wAfterFail.BalanceNanoUSD != 0 || len(grantsAfterFail) != 0 {
		t.Fatalf("failed settlement partially applied: balance=%d grants=%d", wAfterFail.BalanceNanoUSD, len(grantsAfterFail))
	}

	// Stripe retries the same invoice after the transient failure clears.
	whRetry := sendWebhook("evt_atomic_inv_1_retry", "invoice.paid", map[string]any{
		"id":           "in_atomic_1",
		"subscription": "sub_stripe_atomic",
		"amount_paid":  2000,
		"currency":     "usd",
		"period_start": pStart,
		"period_end":   pEnd,
	})
	if whRetry.Code != http.StatusOK {
		t.Fatalf("retry invoice webhook: %d %s", whRetry.Code, whRetry.Body.String())
	}
	wAfterRetry, err := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	if err != nil {
		t.Fatalf("get wallet after retry: %v", err)
	}
	grantsAfterRetry, err := env.ledger.ListQuotaGrants(ctx, env.wsID, env.appID, &env.buyerID)
	if err != nil {
		t.Fatalf("list grants after retry: %v", err)
	}
	if wAfterRetry.BalanceNanoUSD != 20*billing.NanoUSDPerUSD || len(grantsAfterRetry) != 1 || grantsAfterRetry[0].LimitCount != 10 {
		t.Fatalf("invoice retry lost monthly entitlement: balance=%d grants=%+v", wAfterRetry.BalanceNanoUSD, grantsAfterRetry)
	}

	// A further duplicate delivery of the same invoice must not grant again.
	whDup := sendWebhook("evt_atomic_inv_1_dup", "invoice.paid", map[string]any{
		"id":           "in_atomic_1",
		"subscription": "sub_stripe_atomic",
		"amount_paid":  2000,
		"currency":     "usd",
		"period_start": pStart,
		"period_end":   pEnd,
	})
	if whDup.Code != http.StatusOK {
		t.Fatalf("duplicate invoice webhook: %d %s", whDup.Code, whDup.Body.String())
	}
	wAfterDup, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	grantsAfterDup, _ := env.ledger.ListQuotaGrants(ctx, env.wsID, env.appID, &env.buyerID)
	if wAfterDup.BalanceNanoUSD != 20*billing.NanoUSDPerUSD || len(grantsAfterDup) != 1 {
		t.Fatalf("duplicate invoice granted extra entitlement: balance=%d grants=%d", wAfterDup.BalanceNanoUSD, len(grantsAfterDup))
	}
}
