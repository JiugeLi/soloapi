package payment_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/payment"
)

func TestMembershipSubscriptionsLifecycleRenewalCancelResumeOverdueAndDedupe(t *testing.T) {
	env := setupPaymentEnv(t)
	ctx := context.Background()

	var (
		mu              sync.Mutex
		cancelUpdates   []string
		stripeAPICalls  int
	)
	stripeMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		stripeAPICalls++
		mu.Unlock()
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/checkout/sessions":
			_, _ = w.Write([]byte(`{"id":"cs_sub_1","url":"https://checkout.stripe.test/pay/cs_sub_1","mode":"subscription","status":"open","payment_status":"unpaid"}`))
		case "/v1/subscriptions/sub_stripe_1":
			mu.Lock()
			cancelUpdates = append(cancelUpdates, r.Method+":"+r.FormValue("cancel_at_period_end"))
			mu.Unlock()
			_, _ = w.Write([]byte(`{"id":"sub_stripe_1","status":"active"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer stripeMock.Close()

	whSecret := "whsec_sub_test_12345"
	acctRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/accounts", env.ownerTok, map[string]any{
		"provider": "stripe",
		"name":     "Stripe Subscriptions",
		"config": map[string]any{
			"merchant_id":    "acct_sub_test",
			"currency":       "USD",
			"secret_key":     "sk_test_sub_123",
			"webhook_secret": whSecret,
			"api_base_url":   stripeMock.URL,
		},
	})
	if acctRec.Code != http.StatusCreated {
		t.Fatalf("create stripe account: %d %s", acctRec.Code, acctRec.Body.String())
	}
	var acct payment.PaymentAccount
	_ = json.Unmarshal(acctRec.Body.Bytes(), &acct)

	// 1. Create Pro membership plan ($20/mo -> $20 wallet credit + 10 quota requests per invoice)
	planRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/plans", env.ownerTok, map[string]any{
		"slug":                    "pro-monthly",
		"name":                    "Pro Monthly",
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

	// 2. Subscribe via Stripe -> status=incomplete + checkout URL
	subRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/subscriptions", env.buyerTok, map[string]any{
		"plan_id":  plan.ID.String(),
		"provider": "stripe",
	})
	if subRec.Code != http.StatusCreated {
		t.Fatalf("subscribe: %d %s", subRec.Code, subRec.Body.String())
	}
	var subOut payment.SubscribeResult
	_ = json.Unmarshal(subRec.Body.Bytes(), &subOut)
	if subOut.Subscription.Status != "incomplete" || subOut.CheckoutURL == "" {
		t.Fatalf("unexpected subscribe output: %+v", subOut)
	}

	sendWebhook := func(eventID, eventType string, object any) *httptest.ResponseRecorder {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"id":   eventID,
			"type": eventType,
			"data": map[string]any{"object": object},
		})
		now := time.Now().UTC().Unix()
		sig := signStripePayload(whSecret, now, raw)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/payment/webhooks/stripe/"+acct.WebhookAccountID, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Stripe-Signature", sig)
		rec := httptest.NewRecorder()
		env.router.ServeHTTP(rec, req)
		return rec
	}

	// Deliver checkout.session.completed (mode=subscription) to bind provider_subscription_id
	whCheckout := sendWebhook("evt_sub_cs_1", "checkout.session.completed", map[string]any{
		"id":                  "cs_sub_1",
		"mode":                "subscription",
		"status":              "complete",
		"payment_status":      "paid",
		"subscription":        "sub_stripe_1",
		"customer":            "cus_stripe_1",
		"amount_total":        2000,
		"currency":            "usd",
		"client_reference_id": subOut.Subscription.ID.String(),
		"metadata":            map[string]string{"subscription_id": subOut.Subscription.ID.String()},
	})
	if whCheckout.Code != http.StatusOK {
		t.Fatalf("checkout webhook: %d %s", whCheckout.Code, whCheckout.Body.String())
	}

	// 3. Deliver invoice.paid (in_001) -> active + $20 wallet credit + 10 quota grant
	pStart := time.Now().UTC().Unix()
	pEnd := time.Now().UTC().Add(30 * 24 * time.Hour).Unix()
	whInv1 := sendWebhook("evt_inv_1", "invoice.paid", map[string]any{
		"id":           "in_001",
		"subscription": "sub_stripe_1",
		"amount_paid":  2000,
		"currency":     "usd",
		"period_start": pStart,
		"period_end":   pEnd,
	})
	if whInv1.Code != http.StatusOK {
		t.Fatalf("invoice.paid webhook: %d %s", whInv1.Code, whInv1.Body.String())
	}

	w1, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	if w1.BalanceNanoUSD != 20*billing.NanoUSDPerUSD {
		t.Fatalf("expected $20 wallet balance after in_001, got %d", w1.BalanceNanoUSD)
	}
	grants1, err := env.ledger.ListQuotaGrants(ctx, env.wsID, env.appID, &env.buyerID)
	if err != nil || len(grants1) != 1 || grants1[0].LimitCount != 10 {
		t.Fatalf("expected 1 quota grant (limit=10) after in_001, err=%v grants=%+v", err, grants1)
	}

	// 4. Duplicate invoice replay (same invoice id in_001 under different Stripe event id) -> NO duplicate credit or quota
	whInv1Dup := sendWebhook("evt_inv_1_dup", "invoice.paid", map[string]any{
		"id":           "in_001",
		"subscription": "sub_stripe_1",
		"amount_paid":  2000,
		"currency":     "usd",
		"period_start": pStart,
		"period_end":   pEnd,
	})
	if whInv1Dup.Code != http.StatusOK {
		t.Fatalf("duplicate invoice webhook: %d %s", whInv1Dup.Code, whInv1Dup.Body.String())
	}
	wAfterDup, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	grantsAfterDup, _ := env.ledger.ListQuotaGrants(ctx, env.wsID, env.appID, &env.buyerID)
	if wAfterDup.BalanceNanoUSD != 20*billing.NanoUSDPerUSD || len(grantsAfterDup) != 1 {
		t.Fatalf("duplicate invoice leaked extra credit/quota: bal=%d grants=%d", wAfterDup.BalanceNanoUSD, len(grantsAfterDup))
	}

	// 5. Purchase restriction: cannot purchase a second active subscription (409)
	dupSub := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/subscriptions", env.buyerTok, map[string]any{
		"plan_id":  plan.ID.String(),
		"provider": "manual",
	})
	if dupSub.Code != http.StatusConflict {
		t.Fatalf("expected 409 purchasing second subscription while active, got %d %s", dupSub.Code, dupSub.Body.String())
	}

	// 6. Cancel at period end & Resume
	cancelRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/subscriptions/"+subOut.Subscription.ID.String()+"/cancel", env.buyerTok, map[string]any{
		"immediate": false,
	})
	if cancelRec.Code != http.StatusOK {
		t.Fatalf("cancel subscription: %d %s", cancelRec.Code, cancelRec.Body.String())
	}
	var cancelledSub payment.UserSubscription
	_ = json.Unmarshal(cancelRec.Body.Bytes(), &cancelledSub)
	if cancelledSub.Status != "active" || !cancelledSub.CancelAtPeriodEnd {
		t.Fatalf("expected active with cancel_at_period_end=true, got %+v", cancelledSub)
	}

	resumeRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/subscriptions/"+subOut.Subscription.ID.String()+"/resume", env.buyerTok, nil)
	if resumeRec.Code != http.StatusOK {
		t.Fatalf("resume subscription: %d %s", resumeRec.Code, resumeRec.Body.String())
	}
	var resumedSub payment.UserSubscription
	_ = json.Unmarshal(resumeRec.Body.Bytes(), &resumedSub)
	if resumedSub.Status != "active" || resumedSub.CancelAtPeriodEnd {
		t.Fatalf("expected active with cancel_at_period_end=false after resume, got %+v", resumedSub)
	}

	// 7. Renewal (in_002) -> wallet $40, 2 quota grants
	p2Start := pEnd
	p2End := p2Start + 30*24*3600
	whInv2 := sendWebhook("evt_inv_2", "invoice.paid", map[string]any{
		"id":           "in_002",
		"subscription": "sub_stripe_1",
		"amount_paid":  2000,
		"currency":     "usd",
		"period_start": p2Start,
		"period_end":   p2End,
	})
	if whInv2.Code != http.StatusOK {
		t.Fatalf("renewal invoice webhook: %d %s", whInv2.Code, whInv2.Body.String())
	}
	w2, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	grants2, _ := env.ledger.ListQuotaGrants(ctx, env.wsID, env.appID, &env.buyerID)
	if w2.BalanceNanoUSD != 40*billing.NanoUSDPerUSD || len(grants2) != 2 {
		t.Fatalf("expected $40 and 2 quota grants after renewal, got bal=%d grants=%d", w2.BalanceNanoUSD, len(grants2))
	}

	// 8. Overdue (invoice.payment_failed in_003) -> past_due, zero extra credits, resume & re-purchase blocked (409)
	whFail := sendWebhook("evt_inv_3_fail", "invoice.payment_failed", map[string]any{
		"id":           "in_003",
		"subscription": "sub_stripe_1",
		"amount_due":   2000,
		"currency":     "usd",
	})
	if whFail.Code != http.StatusOK {
		t.Fatalf("invoice failed webhook: %d %s", whFail.Code, whFail.Body.String())
	}
	subsAfterFail, _ := env.paySvc.ListSubscriptions(ctx, env.wsID, &env.buyerID)
	if len(subsAfterFail) != 1 || subsAfterFail[0].Status != "past_due" {
		t.Fatalf("expected past_due subscription, got %+v", subsAfterFail)
	}
	w3, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.buyerID)
	if w3.BalanceNanoUSD != 40*billing.NanoUSDPerUSD {
		t.Fatalf("expected unchanged wallet balance on failed invoice, got %d", w3.BalanceNanoUSD)
	}
	if rec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/subscriptions/"+subOut.Subscription.ID.String()+"/resume", env.buyerTok, nil); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 resuming past_due subscription, got %d", rec.Code)
	}
	if rec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/subscriptions", env.buyerTok, map[string]any{"plan_id": plan.ID.String(), "provider": "manual"}); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 purchasing new subscription while past_due, got %d", rec.Code)
	}

	// 9. Deleted webhook -> cancelled -> user can now subscribe cleanly (e.g. manual activation)
	whDel := sendWebhook("evt_sub_del", "customer.subscription.deleted", map[string]any{
		"id":       "sub_stripe_1",
		"status":   "canceled",
		"metadata": map[string]string{"subscription_id": subOut.Subscription.ID.String()},
	})
	if whDel.Code != http.StatusOK {
		t.Fatalf("subscription deleted webhook: %d %s", whDel.Code, whDel.Body.String())
	}
	newManualSub := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/subscriptions", env.buyerTok, map[string]any{
		"plan_id":  plan.ID.String(),
		"provider": "manual",
	})
	if newManualSub.Code != http.StatusCreated {
		t.Fatalf("expected 201 subscribing after previous subscription cancelled, got %d %s", newManualSub.Code, newManualSub.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if len(cancelUpdates) != 2 || cancelUpdates[0] != "POST:true" || cancelUpdates[1] != "POST:false" {
		t.Fatalf("unexpected Stripe cancel/resume calls: %+v", cancelUpdates)
	}
}
