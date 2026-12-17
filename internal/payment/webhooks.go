package payment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JiugeLi/soloapi/internal/crypto"
)

// PaymentEvent records a verified or rejected inbound provider webhook event.
type PaymentEvent struct {
	ID                uuid.UUID       `json:"id"`
	PaymentAccountID  uuid.UUID       `json:"payment_account_id"`
	Provider          string          `json:"provider"`
	ExternalEventID   string          `json:"external_event_id"`
	OrderID           *uuid.UUID      `json:"order_id,omitempty"`
	EventType         string          `json:"event_type"`
	Status            string          `json:"status"`
	ErrorMessage      string          `json:"error_message,omitempty"`
	CheckoutSessionID string          `json:"checkout_session_id,omitempty"`
	PaymentIntentID   string          `json:"payment_intent_id,omitempty"`
	RefundID          string          `json:"refund_id,omitempty"`
	AmountMinor       *int64          `json:"amount_minor,omitempty"`
	Currency          string          `json:"currency,omitempty"`
	Payload           json.RawMessage `json:"payload,omitempty"`
	ProcessedAt       time.Time       `json:"processed_at"`
	AppliedAt         *time.Time      `json:"applied_at,omitempty"`
}

// WebhookResult summarizes the outcome of processing an inbound Stripe or WeChat notification.
type WebhookResult struct {
	Received     bool              `json:"received"`
	Ignored      bool              `json:"ignored,omitempty"`
	Order        *RechargeOrder    `json:"order,omitempty"`
	Refund       *PaymentRefund    `json:"refund,omitempty"`
	Subscription *UserSubscription `json:"subscription,omitempty"`
}

type accountCandidate struct {
	Account PaymentAccount
	Config  map[string]any
}

func (s *Service) loadWebhookCandidates(ctx context.Context, accountOrWebhookID, provider string) ([]accountCandidate, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, workspace_id, webhook_account_id, provider, name, merchant_id,
			status, is_active, public_config, encrypted_config, nonce, created_at, updated_at
		FROM payment_accounts
		WHERE provider = $2
		  AND (id::text = $1 OR webhook_account_id = $1)
		ORDER BY is_active DESC, created_at DESC
	`, strings.TrimSpace(accountOrWebhookID), provider)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var candidates []accountCandidate
	for rows.Next() {
		var (
			acct       PaymentAccount
			enc, nonce []byte
		)
		if err := rows.Scan(
			&acct.ID, &acct.WorkspaceID, &acct.WebhookAccountID, &acct.Provider, &acct.Name, &acct.MerchantID,
			&acct.Status, &acct.IsActive, &acct.PublicConfig, &enc, &nonce, &acct.CreatedAt, &acct.UpdatedAt,
		); err != nil {
			return nil, err
		}
		plain, err := crypto.DecryptAESGCM(s.masterKey, enc, nonce, accountAAD(acct.WorkspaceID, acct.ID))
		if err != nil {
			continue
		}
		var cfg map[string]any
		if json.Unmarshal(plain, &cfg) != nil {
			continue
		}
		candidates = append(candidates, accountCandidate{Account: acct, Config: cfg})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return nil, ErrAccountNotFound
	}
	return candidates, nil
}

func (s *Service) recordWebhookOutcome(
	ctx context.Context,
	accountID uuid.UUID,
	provider, externalEventID, eventType, status, errMsg string,
	orderID *uuid.UUID,
	sessionID, intentID, refundID string,
	amountMinor *int64,
	currency string,
	payload []byte,
) {
	if externalEventID == "" {
		return
	}
	if len(payload) == 0 {
		payload = []byte("{}")
	}
	_, _ = s.pool.Exec(ctx, `
		INSERT INTO payment_events (
			id, payment_account_id, provider, external_event_id, order_id,
			event_type, status, error_message, checkout_session_id, payment_intent_id,
			refund_id, amount_minor, currency, payload, applied_at
		) VALUES (
			$1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,
			CASE WHEN $7 = 'applied' THEN NOW() ELSE NULL END
		)
		ON CONFLICT (payment_account_id, provider, external_event_id) DO UPDATE
		SET status = CASE WHEN payment_events.status = 'applied' THEN 'applied' ELSE EXCLUDED.status END,
		    order_id = COALESCE(EXCLUDED.order_id, payment_events.order_id),
		    error_message = CASE WHEN payment_events.status = 'applied' THEN '' ELSE EXCLUDED.error_message END,
		    applied_at = CASE WHEN payment_events.status = 'applied' THEN payment_events.applied_at WHEN EXCLUDED.status = 'applied' THEN NOW() ELSE NULL END
	`, uuid.New(), accountID, provider, externalEventID, orderID,
		eventType, status, errMsg, sessionID, intentID, refundID, amountMinor, currency, payload)
}

// VerifyAndApplyStripeWebhook verifies Stripe signatures across account revisions and processes checkout, payment_intent, and refund events.
func (s *Service) VerifyAndApplyStripeWebhook(ctx context.Context, accountOrWebhookID, sigHeader string, rawBody []byte, now time.Time) (WebhookResult, error) {
	candidates, err := s.loadWebhookCandidates(ctx, accountOrWebhookID, "stripe")
	if err != nil {
		return WebhookResult{}, err
	}

	var matched *accountCandidate
	for i := range candidates {
		secret, _ := candidates[i].Config["webhook_secret"].(string)
		if VerifyStripeSignature(sigHeader, rawBody, secret, now) == nil {
			matched = &candidates[i]
			break
		}
	}
	if matched == nil {
		return WebhookResult{}, ErrInvalidSignature
	}

	var event struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		Data struct {
			Object json.RawMessage `json:"object"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rawBody, &event); err != nil {
		return WebhookResult{}, fmt.Errorf("invalid stripe event JSON: %w", err)
	}
	if strings.TrimSpace(event.ID) == "" {
		return WebhookResult{}, errors.New("stripe event missing id")
	}

	acct := matched.Account

	switch event.Type {
	case "checkout.session.completed", "checkout.session.async_payment_succeeded":
		var sess stripeCheckoutSession
		if err := json.Unmarshal(event.Data.Object, &sess); err != nil {
			return WebhookResult{}, fmt.Errorf("invalid checkout session object: %w", err)
		}
		if strings.EqualFold(sess.Mode, "subscription") {
			subRef := sess.Metadata["subscription_id"]
			if strings.TrimSpace(subRef) == "" {
				subRef = sess.ClientReferenceID
			}
			sub, err := s.bindStripeCheckoutSubscription(ctx, acct.WorkspaceID, subRef, string(sess.Subscription), string(sess.Customer))
			if err != nil {
				s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "failed", err.Error(), nil, sess.ID, "", "", &sess.AmountTotal, strings.ToUpper(sess.Currency), rawBody)
				return WebhookResult{}, err
			}
			s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "applied", "", nil, sess.ID, "", "", &sess.AmountTotal, strings.ToUpper(sess.Currency), rawBody)
			return WebhookResult{Received: true, Subscription: sub}, nil
		}
		if !strings.EqualFold(sess.PaymentStatus, "paid") {
			s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "ignored", "payment_status is not paid", nil, sess.ID, string(sess.PaymentIntent), "", &sess.AmountTotal, strings.ToUpper(sess.Currency), rawBody)
			return WebhookResult{Received: true, Ignored: true}, nil
		}
		orderID, err := parseStripeOrderID(sess.Metadata["order_id"], sess.ClientReferenceID)
		if err != nil {
			s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "failed", err.Error(), nil, sess.ID, string(sess.PaymentIntent), "", &sess.AmountTotal, strings.ToUpper(sess.Currency), rawBody)
			return WebhookResult{}, err
		}
		order, err := s.markOrderPaidVerified(ctx, verifiedPaymentInput{
			OrderID:           orderID,
			WorkspaceID:       acct.WorkspaceID,
			PaymentAccountID:  &acct.ID,
			Provider:          "stripe",
			MerchantID:        acct.MerchantID,
			ExternalEventID:   event.ID,
			EventType:         event.Type,
			ExternalOrderID:   sess.ID,
			CheckoutSessionID: sess.ID,
			PaymentIntentID:   string(sess.PaymentIntent),
			ExpectedMinor:     sess.AmountTotal,
			ExpectedCurrency:  strings.ToUpper(sess.Currency),
			Payload:           rawBody,
			Presentment:       sess.PresentmentDetails,
		})
		if err != nil {
			s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "failed", err.Error(), &orderID, sess.ID, string(sess.PaymentIntent), "", &sess.AmountTotal, strings.ToUpper(sess.Currency), rawBody)
			return WebhookResult{}, err
		}
		return WebhookResult{Received: true, Order: &order}, nil

	case "checkout.session.expired", "checkout.session.async_payment_failed":
		var sess stripeCheckoutSession
		if err := json.Unmarshal(event.Data.Object, &sess); err != nil {
			return WebhookResult{}, fmt.Errorf("invalid checkout session object: %w", err)
		}
		orderID, err := parseStripeOrderID(sess.Metadata["order_id"], sess.ClientReferenceID)
		if err != nil {
			s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "ignored", err.Error(), nil, sess.ID, string(sess.PaymentIntent), "", nil, strings.ToUpper(sess.Currency), rawBody)
			return WebhookResult{Received: true, Ignored: true}, nil
		}
		targetStatus := "expired"
		if event.Type == "checkout.session.async_payment_failed" {
			targetStatus = "failed"
		}
		var order RechargeOrder
		err = scanOrderRow(s.pool.QueryRow(ctx, `
			UPDATE recharge_orders
			SET status = $3, updated_at = NOW()
			WHERE id = $1 AND workspace_id = $2 AND status = 'pending'
			RETURNING `+orderColumns, orderID, acct.WorkspaceID, targetStatus), &order)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return WebhookResult{}, err
		}
		s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "applied", "", &orderID, sess.ID, string(sess.PaymentIntent), "", nil, strings.ToUpper(sess.Currency), rawBody)
		if errors.Is(err, pgx.ErrNoRows) {
			existing, getErr := s.GetOrder(ctx, acct.WorkspaceID, orderID, nil)
			if getErr == nil {
				return WebhookResult{Received: true, Order: &existing}, nil
			}
			return WebhookResult{Received: true}, nil
		}
		return WebhookResult{Received: true, Order: &order}, nil

	case "payment_intent.succeeded":
		var pi struct {
			ID             string            `json:"id"`
			Status         string            `json:"status"`
			Amount         int64             `json:"amount"`
			AmountReceived int64             `json:"amount_received"`
			Currency       string            `json:"currency"`
			Metadata       map[string]string `json:"metadata"`
		}
		if err := json.Unmarshal(event.Data.Object, &pi); err != nil {
			return WebhookResult{}, fmt.Errorf("invalid payment_intent object: %w", err)
		}
		if pi.Status != "" && !strings.EqualFold(pi.Status, "succeeded") {
			s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "ignored", "payment_intent status is not succeeded", nil, "", pi.ID, "", &pi.Amount, strings.ToUpper(pi.Currency), rawBody)
			return WebhookResult{Received: true, Ignored: true}, nil
		}
		amt := pi.AmountReceived
		if amt <= 0 {
			amt = pi.Amount
		}
		orderID, err := s.resolveOrderIDByMetadataOrIntent(ctx, acct.WorkspaceID, pi.Metadata["order_id"], pi.ID)
		if err != nil {
			s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "failed", err.Error(), nil, "", pi.ID, "", &amt, strings.ToUpper(pi.Currency), rawBody)
			return WebhookResult{}, err
		}
		order, err := s.markOrderPaidVerified(ctx, verifiedPaymentInput{
			OrderID:          orderID,
			WorkspaceID:      acct.WorkspaceID,
			PaymentAccountID: &acct.ID,
			Provider:         "stripe",
			MerchantID:       acct.MerchantID,
			ExternalEventID:  event.ID,
			EventType:        event.Type,
			ExternalOrderID:  pi.ID,
			PaymentIntentID:  pi.ID,
			ExpectedMinor:    amt,
			ExpectedCurrency: strings.ToUpper(pi.Currency),
			Payload:          rawBody,
		})
		if err != nil {
			s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "failed", err.Error(), &orderID, "", pi.ID, "", &amt, strings.ToUpper(pi.Currency), rawBody)
			return WebhookResult{}, err
		}
		return WebhookResult{Received: true, Order: &order}, nil

	case "charge.refunded":
		var ch struct {
			ID             string            `json:"id"`
			PaymentIntent  stripeFlexibleID  `json:"payment_intent"`
			AmountRefunded int64             `json:"amount_refunded"`
			Currency       string            `json:"currency"`
			Metadata       map[string]string `json:"metadata"`
			Refunds        struct {
				Data []stripeRefundResp `json:"data"`
			} `json:"refunds"`
		}
		if err := json.Unmarshal(event.Data.Object, &ch); err != nil {
			return WebhookResult{}, fmt.Errorf("invalid charge object: %w", err)
		}
		orderID, err := s.resolveOrderIDByMetadataOrIntent(ctx, acct.WorkspaceID, ch.Metadata["order_id"], string(ch.PaymentIntent))
		if err != nil {
			s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "failed", err.Error(), nil, "", string(ch.PaymentIntent), "", &ch.AmountRefunded, strings.ToUpper(ch.Currency), rawBody)
			return WebhookResult{}, err
		}
		var latestRefundID string
		if len(ch.Refunds.Data) > 0 {
			latestRefundID = ch.Refunds.Data[0].ID
		}
		order, ref, err := s.reconcileStripeChargeRefundWebhook(ctx, acct, orderID, ch.AmountRefunded, strings.ToUpper(ch.Currency), ch.Refunds.Data, rawBody)
		if err != nil {
			s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "failed", err.Error(), &orderID, "", string(ch.PaymentIntent), latestRefundID, &ch.AmountRefunded, strings.ToUpper(ch.Currency), rawBody)
			return WebhookResult{}, err
		}
		s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "applied", "", &orderID, "", string(ch.PaymentIntent), latestRefundID, &ch.AmountRefunded, strings.ToUpper(ch.Currency), rawBody)
		return WebhookResult{Received: true, Order: &order, Refund: ref}, nil

	case "refund.updated", "refund.created":
		var rf stripeRefundResp
		if err := json.Unmarshal(event.Data.Object, &rf); err != nil {
			return WebhookResult{}, fmt.Errorf("invalid refund object: %w", err)
		}
		order, ref, err := s.reconcileStripeSingleRefundWebhook(ctx, acct, rf, rawBody)
		if err != nil {
			s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "failed", err.Error(), nil, "", string(rf.PaymentIntent), rf.ID, &rf.Amount, strings.ToUpper(rf.Currency), rawBody)
			return WebhookResult{}, err
		}
		var oid *uuid.UUID
		if order.ID != uuid.Nil {
			oid = &order.ID
		}
		s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "applied", "", oid, "", string(rf.PaymentIntent), rf.ID, &rf.Amount, strings.ToUpper(rf.Currency), rawBody)
		return WebhookResult{Received: true, Order: &order, Refund: ref}, nil

	case "invoice.paid", "invoice.payment_succeeded":
		var inv struct {
			ID           string           `json:"id"`
			Subscription stripeFlexibleID `json:"subscription"`
			AmountPaid   int64            `json:"amount_paid"`
			Currency     string           `json:"currency"`
			PeriodStart  int64            `json:"period_start"`
			PeriodEnd    int64            `json:"period_end"`
			Parent       struct {
				SubscriptionDetails struct {
					Subscription stripeFlexibleID  `json:"subscription"`
					Metadata     map[string]string `json:"metadata"`
				} `json:"subscription_details"`
			} `json:"parent"`
			Lines struct {
				Data []struct {
					Period struct {
						Start int64 `json:"start"`
						End   int64 `json:"end"`
					} `json:"period"`
					Metadata map[string]string `json:"metadata"`
				} `json:"data"`
			} `json:"lines"`
			SubscriptionDetails struct {
				Metadata map[string]string `json:"metadata"`
			} `json:"subscription_details"`
		}
		if err := json.Unmarshal(event.Data.Object, &inv); err != nil {
			return WebhookResult{}, fmt.Errorf("invalid stripe invoice object: %w", err)
		}
		provSubID := string(inv.Subscription)
		if provSubID == "" {
			provSubID = string(inv.Parent.SubscriptionDetails.Subscription)
		}
		fallbackSubID := inv.SubscriptionDetails.Metadata["subscription_id"]
		if fallbackSubID == "" {
			fallbackSubID = inv.Parent.SubscriptionDetails.Metadata["subscription_id"]
		}
		if fallbackSubID == "" && len(inv.Lines.Data) > 0 {
			fallbackSubID = inv.Lines.Data[0].Metadata["subscription_id"]
		}
		var pStart, pEnd *time.Time
		startUnix, endUnix := inv.PeriodStart, inv.PeriodEnd
		if len(inv.Lines.Data) > 0 && inv.Lines.Data[0].Period.End > 0 {
			startUnix = inv.Lines.Data[0].Period.Start
			endUnix = inv.Lines.Data[0].Period.End
		}
		if startUnix > 0 {
			t := time.Unix(startUnix, 0).UTC()
			pStart = &t
		}
		if endUnix > 0 {
			t := time.Unix(endUnix, 0).UTC()
			pEnd = &t
		}
		sub, err := s.settleSubscriptionInvoicePaid(ctx, acct.WorkspaceID, "stripe", inv.ID, provSubID, fallbackSubID, inv.AmountPaid, strings.ToUpper(inv.Currency), pStart, pEnd)
		if err != nil {
			if errors.Is(err, ErrSubscriptionNotFound) {
				s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "ignored", err.Error(), nil, "", "", "", &inv.AmountPaid, strings.ToUpper(inv.Currency), rawBody)
				return WebhookResult{Received: true, Ignored: true}, nil
			}
			s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "failed", err.Error(), nil, "", "", "", &inv.AmountPaid, strings.ToUpper(inv.Currency), rawBody)
			return WebhookResult{}, err
		}
		s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "applied", "", nil, "", "", "", &inv.AmountPaid, strings.ToUpper(inv.Currency), rawBody)
		return WebhookResult{Received: true, Subscription: sub}, nil

	case "invoice.payment_failed":
		var inv struct {
			ID           string           `json:"id"`
			Subscription stripeFlexibleID `json:"subscription"`
			AmountDue    int64            `json:"amount_due"`
			Currency     string           `json:"currency"`
			Parent       struct {
				SubscriptionDetails struct {
					Subscription stripeFlexibleID  `json:"subscription"`
					Metadata     map[string]string `json:"metadata"`
				} `json:"subscription_details"`
			} `json:"parent"`
			SubscriptionDetails struct {
				Metadata map[string]string `json:"metadata"`
			} `json:"subscription_details"`
		}
		if err := json.Unmarshal(event.Data.Object, &inv); err != nil {
			return WebhookResult{}, fmt.Errorf("invalid stripe failed invoice object: %w", err)
		}
		provSubID := string(inv.Subscription)
		if provSubID == "" {
			provSubID = string(inv.Parent.SubscriptionDetails.Subscription)
		}
		fallbackSubID := inv.SubscriptionDetails.Metadata["subscription_id"]
		if fallbackSubID == "" {
			fallbackSubID = inv.Parent.SubscriptionDetails.Metadata["subscription_id"]
		}
		sub, err := s.reconcileStripeInvoiceFailed(ctx, acct.WorkspaceID, inv.ID, provSubID, fallbackSubID, inv.AmountDue, strings.ToUpper(inv.Currency))
		if err != nil {
			if errors.Is(err, ErrSubscriptionNotFound) {
				s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "ignored", err.Error(), nil, "", "", "", &inv.AmountDue, strings.ToUpper(inv.Currency), rawBody)
				return WebhookResult{Received: true, Ignored: true}, nil
			}
			s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "failed", err.Error(), nil, "", "", "", &inv.AmountDue, strings.ToUpper(inv.Currency), rawBody)
			return WebhookResult{}, err
		}
		s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "applied", "", nil, "", "", "", &inv.AmountDue, strings.ToUpper(inv.Currency), rawBody)
		return WebhookResult{Received: true, Subscription: sub}, nil

	case "customer.subscription.updated", "customer.subscription.deleted":
		var subObj struct {
			ID                 string            `json:"id"`
			Status             string            `json:"status"`
			CancelAtPeriodEnd  bool              `json:"cancel_at_period_end"`
			CurrentPeriodStart int64             `json:"current_period_start"`
			CurrentPeriodEnd   int64             `json:"current_period_end"`
			Metadata           map[string]string `json:"metadata"`
		}
		if err := json.Unmarshal(event.Data.Object, &subObj); err != nil {
			return WebhookResult{}, fmt.Errorf("invalid stripe subscription object: %w", err)
		}
		var pStart, pEnd *time.Time
		if subObj.CurrentPeriodStart > 0 {
			t := time.Unix(subObj.CurrentPeriodStart, 0).UTC()
			pStart = &t
		}
		if subObj.CurrentPeriodEnd > 0 {
			t := time.Unix(subObj.CurrentPeriodEnd, 0).UTC()
			pEnd = &t
		}
		sub, err := s.reconcileStripeSubscriptionSync(
			ctx, acct.WorkspaceID, subObj.ID, subObj.Metadata["subscription_id"],
			subObj.Status, subObj.CancelAtPeriodEnd, pStart, pEnd, event.Type == "customer.subscription.deleted",
		)
		if err != nil {
			if errors.Is(err, ErrSubscriptionNotFound) {
				s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "ignored", err.Error(), nil, "", "", "", nil, "", rawBody)
				return WebhookResult{Received: true, Ignored: true}, nil
			}
			s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "failed", err.Error(), nil, "", "", "", nil, "", rawBody)
			return WebhookResult{}, err
		}
		s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "applied", "", nil, "", "", "", nil, "", rawBody)
		return WebhookResult{Received: true, Subscription: sub}, nil

	default:
		s.recordWebhookOutcome(ctx, acct.ID, "stripe", event.ID, event.Type, "ignored", "", nil, "", "", "", nil, "", rawBody)
		return WebhookResult{Received: true, Ignored: true}, nil
	}
}

// VerifyAndApplyWechatWebhook verifies RSA-SHA256 signature, decrypts AEAD-AES-256-GCM payload, and applies payment or refund state.
func (s *Service) VerifyAndApplyWechatWebhook(ctx context.Context, accountOrWebhookID, serial, timestamp, nonce, sigB64 string, rawBody []byte, now time.Time) (WebhookResult, error) {
	candidates, err := s.loadWebhookCandidates(ctx, accountOrWebhookID, "wechat")
	if err != nil {
		return WebhookResult{}, err
	}

	var matched *accountCandidate
	for i := range candidates {
		wcfg := extractWechatConfig(candidates[i].Config)
		if VerifyWechatSignature(serial, timestamp, nonce, sigB64, rawBody, wcfg.PlatformPublicKeyPEM, wcfg.PlatformPublicKeyID, now) == nil {
			matched = &candidates[i]
			break
		}
	}
	if matched == nil {
		return WebhookResult{}, ErrInvalidSignature
	}

	var env struct {
		ID        string `json:"id"`
		EventType string `json:"event_type"`
		Resource  struct {
			Algorithm      string `json:"algorithm"`
			Ciphertext     string `json:"ciphertext"`
			AssociatedData string `json:"associated_data"`
			Nonce          string `json:"nonce"`
		} `json:"resource"`
	}
	if err := json.Unmarshal(rawBody, &env); err != nil {
		return WebhookResult{}, fmt.Errorf("invalid wechat webhook JSON: %w", err)
	}
	if strings.TrimSpace(env.ID) == "" {
		return WebhookResult{}, errors.New("wechat event missing id")
	}

	acct := matched.Account
	wcfg := extractWechatConfig(matched.Config)
	plain, err := DecryptWechatResource(wcfg.APIv3Key, env.Resource.Nonce, env.Resource.AssociatedData, env.Resource.Ciphertext)
	if err != nil {
		s.recordWebhookOutcome(ctx, acct.ID, "wechat", env.ID, env.EventType, "failed", err.Error(), nil, "", "", "", nil, "", rawBody)
		return WebhookResult{}, err
	}

	switch env.EventType {
	case "TRANSACTION.SUCCESS":
		var txBody wechatOrderStatus
		if err := json.Unmarshal(plain, &txBody); err != nil {
			return WebhookResult{}, fmt.Errorf("decode wechat transaction: %w", err)
		}
		if wcfg.MchID != "" && txBody.MchID != wcfg.MchID {
			s.recordWebhookOutcome(ctx, acct.ID, "wechat", env.ID, env.EventType, "failed", ErrMerchantMismatch.Error(), nil, "", txBody.TransactionID, "", &txBody.Amount.Total, txBody.Amount.Currency, plain)
			return WebhookResult{}, ErrMerchantMismatch
		}
		if wcfg.AppID != "" && txBody.AppID != wcfg.AppID {
			s.recordWebhookOutcome(ctx, acct.ID, "wechat", env.ID, env.EventType, "failed", ErrMerchantMismatch.Error(), nil, "", txBody.TransactionID, "", &txBody.Amount.Total, txBody.Amount.Currency, plain)
			return WebhookResult{}, ErrMerchantMismatch
		}
		if !strings.EqualFold(txBody.TradeState, "SUCCESS") {
			s.recordWebhookOutcome(ctx, acct.ID, "wechat", env.ID, env.EventType, "ignored", "trade_state is not SUCCESS", nil, "", txBody.TransactionID, "", &txBody.Amount.Total, txBody.Amount.Currency, plain)
			return WebhookResult{Received: true, Ignored: true}, nil
		}

		order, err := s.findOrderByOrderNo(ctx, acct.WorkspaceID, txBody.OutTradeNo)
		if err != nil {
			s.recordWebhookOutcome(ctx, acct.ID, "wechat", env.ID, env.EventType, "failed", err.Error(), nil, "", txBody.TransactionID, "", &txBody.Amount.Total, txBody.Amount.Currency, plain)
			return WebhookResult{}, err
		}
		curr := txBody.Amount.Currency
		if curr == "" {
			curr = order.Currency
		}
		paid, err := s.markOrderPaidVerified(ctx, verifiedPaymentInput{
			OrderID:          order.ID,
			WorkspaceID:      acct.WorkspaceID,
			PaymentAccountID: &acct.ID,
			Provider:         "wechat",
			MerchantID:       txBody.MchID,
			ExternalEventID:  env.ID,
			EventType:        env.EventType,
			ExternalOrderID:  txBody.TransactionID,
			PaymentIntentID:  txBody.TransactionID,
			ExpectedMinor:    txBody.Amount.Total,
			ExpectedCurrency: strings.ToUpper(curr),
			Payload:          plain,
		})
		if err != nil {
			s.recordWebhookOutcome(ctx, acct.ID, "wechat", env.ID, env.EventType, "failed", err.Error(), &order.ID, "", txBody.TransactionID, "", &txBody.Amount.Total, strings.ToUpper(curr), plain)
			return WebhookResult{}, err
		}
		return WebhookResult{Received: true, Order: &paid}, nil

	case "REFUND.SUCCESS", "REFUND.ABNORMAL", "REFUND.CLOSED":
		var rf struct {
			MchID        string `json:"mchid"`
			OutTradeNo   string `json:"out_trade_no"`
			OutRefundNo  string `json:"out_refund_no"`
			RefundID     string `json:"refund_id"`
			RefundStatus string `json:"refund_status"`
			Amount       struct {
				Refund   int64  `json:"refund"`
				Total    int64  `json:"total"`
				Currency string `json:"currency"`
			} `json:"amount"`
		}
		if err := json.Unmarshal(plain, &rf); err != nil {
			return WebhookResult{}, fmt.Errorf("decode wechat refund: %w", err)
		}
		if wcfg.MchID != "" && rf.MchID != wcfg.MchID {
			s.recordWebhookOutcome(ctx, acct.ID, "wechat", env.ID, env.EventType, "failed", ErrMerchantMismatch.Error(), nil, "", "", rf.RefundID, &rf.Amount.Refund, rf.Amount.Currency, plain)
			return WebhookResult{}, ErrMerchantMismatch
		}
		order, ref, err := s.reconcileWechatRefundWebhook(ctx, acct, wechatRefundResp{
			RefundID:    rf.RefundID,
			OutRefundNo: rf.OutRefundNo,
			OutTradeNo:  rf.OutTradeNo,
			Status:      rf.RefundStatus,
			Amount:      rf.Amount,
		}, plain)
		if err != nil {
			s.recordWebhookOutcome(ctx, acct.ID, "wechat", env.ID, env.EventType, "failed", err.Error(), nil, "", "", rf.RefundID, &rf.Amount.Refund, rf.Amount.Currency, plain)
			return WebhookResult{}, err
		}
		s.recordWebhookOutcome(ctx, acct.ID, "wechat", env.ID, env.EventType, "applied", "", &order.ID, "", "", rf.RefundID, &rf.Amount.Refund, rf.Amount.Currency, plain)
		return WebhookResult{Received: true, Order: &order, Refund: ref}, nil

	default:
		s.recordWebhookOutcome(ctx, acct.ID, "wechat", env.ID, env.EventType, "ignored", "", nil, "", "", "", nil, "", plain)
		return WebhookResult{Received: true, Ignored: true}, nil
	}
}

// ListPaymentEvents lists recent payment webhook events scoped to workspace.
func (s *Service) ListPaymentEvents(ctx context.Context, wsID uuid.UUID, limit int) ([]PaymentEvent, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `
		SELECT e.id, e.payment_account_id, e.provider, e.external_event_id, e.order_id,
			e.event_type, e.status, e.error_message, e.checkout_session_id, e.payment_intent_id,
			e.refund_id, e.amount_minor, e.currency, e.payload, e.processed_at, e.applied_at
		FROM payment_events e
		JOIN payment_accounts a ON a.id = e.payment_account_id
		WHERE a.workspace_id = $1
		ORDER BY e.processed_at DESC
		LIMIT $2
	`, wsID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []PaymentEvent{}
	for rows.Next() {
		var ev PaymentEvent
		if err := rows.Scan(
			&ev.ID, &ev.PaymentAccountID, &ev.Provider, &ev.ExternalEventID, &ev.OrderID,
			&ev.EventType, &ev.Status, &ev.ErrorMessage, &ev.CheckoutSessionID, &ev.PaymentIntentID,
			&ev.RefundID, &ev.AmountMinor, &ev.Currency, &ev.Payload, &ev.ProcessedAt, &ev.AppliedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func parseStripeOrderID(metaOrderID, clientRef string) (uuid.UUID, error) {
	raw := strings.TrimSpace(metaOrderID)
	if raw == "" {
		raw = strings.TrimSpace(clientRef)
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, errors.New("missing or invalid metadata.order_id")
	}
	return id, nil
}

func (s *Service) resolveOrderIDByMetadataOrIntent(ctx context.Context, wsID uuid.UUID, metaOrderID, paymentIntentID string) (uuid.UUID, error) {
	if strings.TrimSpace(metaOrderID) != "" {
		if id, err := uuid.Parse(strings.TrimSpace(metaOrderID)); err == nil {
			return id, nil
		}
	}
	if strings.TrimSpace(paymentIntentID) != "" {
		var id uuid.UUID
		err := s.pool.QueryRow(ctx, `
			SELECT id FROM recharge_orders
			WHERE workspace_id = $1 AND payment_intent_id = $2
			LIMIT 1
		`, wsID, strings.TrimSpace(paymentIntentID)).Scan(&id)
		if err == nil {
			return id, nil
		}
	}
	return uuid.Nil, ErrOrderNotFound
}

func (s *Service) findOrderByOrderNo(ctx context.Context, wsID uuid.UUID, orderNo string) (RechargeOrder, error) {
	var order RechargeOrder
	err := scanOrderRow(s.pool.QueryRow(ctx, `
		SELECT `+orderColumns+`
		FROM recharge_orders
		WHERE workspace_id = $1 AND order_no = $2
	`, wsID, strings.TrimSpace(orderNo)), &order)
	if errors.Is(err, pgx.ErrNoRows) {
		return RechargeOrder{}, ErrOrderNotFound
	}
	return order, err
}
