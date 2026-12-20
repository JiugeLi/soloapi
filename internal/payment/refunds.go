package payment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/db"
)

// PaymentRefund tracks a provider refund and its atomic ledger reversal state.
type PaymentRefund struct {
	ID                 uuid.UUID       `json:"id"`
	OrderID            uuid.UUID       `json:"order_id"`
	WorkspaceID        uuid.UUID       `json:"workspace_id"`
	AppID              uuid.UUID       `json:"app_id"`
	PaymentAccountID   *uuid.UUID      `json:"payment_account_id,omitempty"`
	Provider           string          `json:"provider"`
	MerchantID         string          `json:"merchant_id,omitempty"`
	OperationKey       string          `json:"operation_key"`
	ProviderRefundID   string          `json:"provider_refund_id,omitempty"`
	AmountMinor        int64           `json:"amount_minor"`
	Currency           string          `json:"currency"`
	CreditReversalNano int64           `json:"credit_reversal_nano"`
	Status             string          `json:"status"`
	Reason             string          `json:"reason,omitempty"`
	ErrorMessage       string          `json:"error_message,omitempty"`
	ActorUserID        *uuid.UUID      `json:"actor_user_id,omitempty"`
	LedgerApplied      bool            `json:"ledger_applied"`
	ProviderPayload    json.RawMessage `json:"provider_payload,omitempty"`
	ConfirmedAt        *time.Time      `json:"confirmed_at,omitempty"`
	CreatedAt          time.Time       `json:"created_at"`
	UpdatedAt          time.Time       `json:"updated_at"`
}

// RefundOrderInput specifies a lock-free, idempotent provider refund request.
type RefundOrderInput struct {
	WorkspaceID  uuid.UUID
	OrderID      uuid.UUID
	ActorUserID  *uuid.UUID
	OperationKey string
	AmountMinor  int64
	Reason       string
}

// ReconciliationItem joins unresolved refunds with order details for admin review.
type ReconciliationItem struct {
	Refund PaymentRefund `json:"refund"`
	Order  RechargeOrder `json:"order"`
}

// RefundOrder executes a full refund using a generated operation key (backward-compatible wrapper).
func (s *Service) RefundOrder(ctx context.Context, orderID uuid.UUID) (RechargeOrder, error) {
	order, _, err := s.RefundOrderWithOptions(ctx, RefundOrderInput{
		OrderID:      orderID,
		OperationKey: "auto-" + uuid.NewString(),
	})
	return order, err
}

// RefundOrderWithOptions executes a two-phase lock-free provider refund and reverses wallet credits only after provider confirmation.
func (s *Service) RefundOrderWithOptions(ctx context.Context, in RefundOrderInput) (RechargeOrder, PaymentRefund, error) {
	if in.AmountMinor < 0 {
		return RechargeOrder{}, PaymentRefund{}, ErrAmountMismatch
	}

	opKey := strings.TrimSpace(in.OperationKey)
	if opKey == "" {
		opKey = "refund-" + uuid.NewString()
	}

	var (
		order  RechargeOrder
		refund PaymentRefund
		done   bool
	)

	// Phase 1: Claim or resume refund row in DB without holding locks across external provider I/O.
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if in.WorkspaceID != uuid.Nil {
			err := scanOrderRow(tx.QueryRow(ctx, `
				SELECT `+orderColumns+`
				FROM recharge_orders
				WHERE id = $1 AND workspace_id = $2
				FOR UPDATE
			`, in.OrderID, in.WorkspaceID), &order)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrOrderNotFound
			}
			if err != nil {
				return err
			}
		} else {
			if err := scanOrderTxForUpdate(ctx, tx, in.OrderID, &order); err != nil {
				return err
			}
		}

		// Idempotency replay by operation_key.
		err := scanRefundRow(tx.QueryRow(ctx, `
			SELECT `+refundColumns+`
			FROM payment_refunds
			WHERE operation_key = $1
			FOR UPDATE
		`, opKey), &refund)
		if err == nil {
			if refund.OrderID != order.ID || (in.AmountMinor > 0 && refund.AmountMinor != in.AmountMinor) {
				return ErrIdempotencyConflict
			}
			if refund.Status == "confirmed" {
				if !refund.LedgerApplied {
					if err := s.applyConfirmedRefundInTx(ctx, tx, &order, &refund); err != nil {
						return err
					}
				}
				done = true
				return nil
			}
			if refund.Status == "failed" {
				done = true
				msg := refund.ErrorMessage
				if msg == "" {
					msg = "refund failed at provider"
				}
				return errors.New(msg)
			}
			// Status == "pending": fall through to Phase 2 with existing refund record.
			return nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		// Reject if another refund for this order is currently pending.
		var otherPending bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS(
				SELECT 1 FROM payment_refunds
				WHERE order_id = $1 AND status = 'pending'
			)
		`, order.ID).Scan(&otherPending); err != nil {
			return err
		}
		if otherPending {
			return ErrRefundInProgress
		}

		if order.Status == "refunded" {
			return ErrRefundExhausted
		}
		if order.Status != "paid" {
			return ErrOrderInvalidState
		}

		remaining := order.PriceMinor - order.RefundedMinor
		if remaining <= 0 {
			return ErrRefundExhausted
		}
		amt := remaining
		if in.AmountMinor > 0 {
			if in.AmountMinor > remaining {
				return ErrAmountMismatch
			}
			amt = in.AmountMinor
		}

		refundID := uuid.New()
		err = scanRefundRow(tx.QueryRow(ctx, `
			INSERT INTO payment_refunds (
				id, order_id, workspace_id, app_id, payment_account_id, provider, merchant_id,
				operation_key, amount_minor, currency, status, reason, actor_user_id
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'pending',$11,$12)
			RETURNING `+refundColumns,
			refundID, order.ID, order.WorkspaceID, order.AppID, order.PaymentAccountID,
			order.Provider, order.MerchantID, opKey, amt, order.Currency,
			strings.TrimSpace(in.Reason), in.ActorUserID,
		), &refund)
		if err != nil {
			return err
		}

		if err := scanOrderRow(tx.QueryRow(ctx, `
			UPDATE recharge_orders
			SET refund_status = 'pending', refund_error = '', updated_at = NOW()
			WHERE id = $1
			RETURNING `+orderColumns, order.ID), &order); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return order, refund, err
	}
	if done {
		return order, refund, nil
	}

	// Phase 2: Execute external refund call outside all DB transactions & wallet locks.
	return s.executeProviderRefundAndConfirm(ctx, order, refund)
}

// Stripe reports amounts in the same minor units as the persisted refund.
func checkStripeRefundMoney(refund PaymentRefund, resp stripeRefundResp) error {
	if resp.Amount != refund.AmountMinor {
		return ErrAmountMismatch
	}
	if !strings.EqualFold(resp.Currency, refund.Currency) {
		return ErrCurrencyMismatch
	}
	return nil
}

func (s *Service) executeProviderRefundAndConfirm(ctx context.Context, order RechargeOrder, refund PaymentRefund) (RechargeOrder, PaymentRefund, error) {
	if order.Provider == "manual" || order.PaymentAccountID == nil {
		return s.confirmRefundTx(ctx, order.ID, refund.ID, "manual:"+refund.ID.String(), []byte(`{"manual":true}`))
	}

	acct, cfg, err := s.DecryptPaymentAccountConfigForOrder(ctx, *order.PaymentAccountID)
	if err != nil {
		return s.failRefundAttempt(ctx, order.ID, refund.ID, err.Error(), false)
	}

	switch order.Provider {
	case "stripe":
		secretKey, _ := cfg["secret_key"].(string)
		base := stripeAPIBase(cfg)
		piID := order.PaymentIntentID
		if piID == "" && order.CheckoutSessionID != "" {
			sess, err := stripeGetCheckoutSession(ctx, s.client(), base, secretKey, order.CheckoutSessionID)
			if err == nil && string(sess.PaymentIntent) != "" {
				piID = string(sess.PaymentIntent)
				_, _ = s.pool.Exec(ctx, `UPDATE recharge_orders SET payment_intent_id = $2, updated_at = NOW() WHERE id = $1`, order.ID, piID)
			}
		}
		if piID == "" && strings.HasPrefix(order.ExternalOrderID, "pi_") {
			piID = order.ExternalOrderID
		}
		if piID == "" {
			return s.failRefundAttempt(ctx, order.ID, refund.ID, "order has no Stripe payment_intent_id", true)
		}

		var resp stripeRefundResp
		if refund.ProviderRefundID != "" {
			resp, err = stripeGetRefund(ctx, s.client(), base, secretKey, refund.ProviderRefundID)
		} else {
			resp, err = stripeCreateRefund(ctx, s.client(), base, secretKey, stripeRefundInput{
				PaymentIntentID: piID,
				AmountMinor:     refund.AmountMinor,
				Reason:          refund.Reason,
				OrderID:         order.ID.String(),
				RefundID:        refund.ID.String(),
				OperationKey:    refund.OperationKey,
			})
		}
		if err != nil {
			var pErr *ProviderAPIError
			definitive := errors.As(err, &pErr) && pErr.IsDefinitiveClientError()
			return s.failRefundAttempt(ctx, order.ID, refund.ID, err.Error(), definitive)
		}

		rawResp, _ := json.Marshal(resp)
		_, _ = s.pool.Exec(ctx, `
			UPDATE payment_refunds
			SET provider_refund_id = COALESCE(NULLIF($2, ''), provider_refund_id),
			    provider_payload = $3,
			    updated_at = NOW()
			WHERE id = $1
		`, refund.ID, resp.ID, rawResp)

		if s.afterRefundConfirm != nil {
			if hookErr := s.afterRefundConfirm(); hookErr != nil {
				return s.failRefundAttempt(ctx, order.ID, refund.ID, hookErr.Error(), false)
			}
		}

		switch strings.ToLower(resp.Status) {
		case "succeeded":
			// Keep the provider ID for polling. A mismatch is not proof of failure.
			if err := checkStripeRefundMoney(refund, resp); err != nil {
				return s.failRefundAttempt(ctx, order.ID, refund.ID, err.Error(), false)
			}
			return s.confirmRefundTx(ctx, order.ID, refund.ID, resp.ID, rawResp)
		case "failed", "canceled":
			msg := resp.FailureReason
			if msg == "" {
				msg = "stripe refund " + resp.Status
			}
			return s.failRefundAttempt(ctx, order.ID, refund.ID, msg, true)
		default:
			// pending / requires_action: keep pending without reversing wallet credits yet.
			return s.reloadOrderAndRefund(ctx, order.ID, refund.ID, ErrRefundPending)
		}

	case "wechat":
		wcfg := extractWechatConfig(cfg)
		outRefundNo := wechatOutRefundNo(refund.ID)
		notifyURL := s.publicOrigin + "/api/v1/payment/webhooks/wechat/" + acct.WebhookAccountID

		var resp wechatRefundResp
		if refund.ProviderRefundID != "" {
			resp, err = wechatQueryRefund(ctx, s.client(), wcfg, outRefundNo)
		} else {
			resp, err = wechatCreateRefund(ctx, s.client(), wcfg, order.OrderNo, outRefundNo, refund.Reason, notifyURL, refund.AmountMinor, order.PriceMinor, order.Currency)
		}
		if err != nil {
			var pErr *ProviderAPIError
			definitive := errors.As(err, &pErr) && pErr.IsDefinitiveClientError()
			return s.failRefundAttempt(ctx, order.ID, refund.ID, err.Error(), definitive)
		}

		rawResp, _ := json.Marshal(resp)
		_, _ = s.pool.Exec(ctx, `
			UPDATE payment_refunds
			SET provider_refund_id = COALESCE(NULLIF($2, ''), provider_refund_id),
			    provider_payload = $3,
			    updated_at = NOW()
			WHERE id = $1
		`, refund.ID, resp.RefundID, rawResp)

		if s.afterRefundConfirm != nil {
			if hookErr := s.afterRefundConfirm(); hookErr != nil {
				return s.failRefundAttempt(ctx, order.ID, refund.ID, hookErr.Error(), false)
			}
		}

		switch strings.ToUpper(resp.Status) {
		case "SUCCESS":
			return s.confirmRefundTx(ctx, order.ID, refund.ID, resp.RefundID, rawResp)
		case "ABNORMAL", "CLOSED":
			return s.failRefundAttempt(ctx, order.ID, refund.ID, "wechat refund "+resp.Status, true)
		default:
			return s.reloadOrderAndRefund(ctx, order.ID, refund.ID, ErrRefundPending)
		}

	default:
		return s.failRefundAttempt(ctx, order.ID, refund.ID, "unsupported refund provider", true)
	}
}

// ReconcileRefund polls the original provider or repairs an interrupted local confirmation for a pending/failed/unapplied refund.
func (s *Service) ReconcileRefund(ctx context.Context, wsID, refundID uuid.UUID) (RechargeOrder, PaymentRefund, error) {
	var (
		order  RechargeOrder
		refund PaymentRefund
	)
	if err := scanRefundRow(s.pool.QueryRow(ctx, `
		SELECT `+refundColumns+`
		FROM payment_refunds
		WHERE id = $1 AND workspace_id = $2
	`, refundID, wsID), &refund); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return RechargeOrder{}, PaymentRefund{}, ErrRefundNotFound
		}
		return RechargeOrder{}, PaymentRefund{}, err
	}

	var err error
	order, err = s.GetOrder(ctx, wsID, refund.OrderID, nil)
	if err != nil {
		return RechargeOrder{}, PaymentRefund{}, err
	}
	if refund.Status == "confirmed" && refund.LedgerApplied {
		return order, refund, nil
	}
	if refund.Status == "confirmed" && !refund.LedgerApplied {
		return s.confirmRefundTx(ctx, order.ID, refund.ID, refund.ProviderRefundID, refund.ProviderPayload)
	}
	if refund.Status == "failed" {
		return order, refund, errors.New(refund.ErrorMessage)
	}

	return s.executeProviderRefundAndConfirm(ctx, order, refund)
}

// ListRefundsForOrder returns refund attempts for a given order scoped to workspace.
func (s *Service) ListRefundsForOrder(ctx context.Context, wsID, orderID uuid.UUID) ([]PaymentRefund, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+refundColumns+`
		FROM payment_refunds
		WHERE workspace_id = $1 AND order_id = $2
		ORDER BY created_at DESC
	`, wsID, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []PaymentRefund{}
	for rows.Next() {
		var r PaymentRefund
		if err := scanRefundRow(rows, &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListReconciliationItems lists pending, failed, or unapplied refunds for admin reconciliation.
func (s *Service) ListReconciliationItems(ctx context.Context, wsID uuid.UUID) ([]ReconciliationItem, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT r.id, r.order_id, r.workspace_id, r.app_id, r.payment_account_id, r.provider, r.merchant_id,
			r.operation_key, r.provider_refund_id, r.amount_minor, r.currency, r.credit_reversal_nano,
			r.status, r.reason, r.error_message, r.actor_user_id, r.ledger_applied, r.provider_payload,
			r.confirmed_at, r.created_at, r.updated_at,
			o.id, o.order_no, o.workspace_id, o.app_id, o.user_id, o.package_id, o.payment_account_id,
			o.provider, o.merchant_id, o.package_snapshot, o.credit_nano_usd, o.price_minor, o.currency, o.status,
			o.external_order_id, o.checkout_session_id, o.payment_intent_id, o.checkout_url,
			o.refunded_minor, o.refund_status, o.refund_error, o.expires_at, o.paid_at, o.cancelled_at, o.refunded_at,
			o.metadata, o.created_at, o.updated_at
		FROM payment_refunds r
		JOIN recharge_orders o ON o.id = r.order_id
		WHERE r.workspace_id = $1
		  AND (r.status IN ('pending', 'failed') OR (r.status = 'confirmed' AND r.ledger_applied = false))
		ORDER BY r.created_at DESC
		LIMIT 100
	`, wsID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []ReconciliationItem{}
	for rows.Next() {
		var item ReconciliationItem
		if err := rows.Scan(
			&item.Refund.ID, &item.Refund.OrderID, &item.Refund.WorkspaceID, &item.Refund.AppID,
			&item.Refund.PaymentAccountID, &item.Refund.Provider, &item.Refund.MerchantID,
			&item.Refund.OperationKey, &item.Refund.ProviderRefundID, &item.Refund.AmountMinor,
			&item.Refund.Currency, &item.Refund.CreditReversalNano, &item.Refund.Status,
			&item.Refund.Reason, &item.Refund.ErrorMessage, &item.Refund.ActorUserID,
			&item.Refund.LedgerApplied, &item.Refund.ProviderPayload, &item.Refund.ConfirmedAt,
			&item.Refund.CreatedAt, &item.Refund.UpdatedAt,
			&item.Order.ID, &item.Order.OrderNo, &item.Order.WorkspaceID, &item.Order.AppID,
			&item.Order.UserID, &item.Order.PackageID, &item.Order.PaymentAccountID,
			&item.Order.Provider, &item.Order.MerchantID, &item.Order.PackageSnapshot,
			&item.Order.CreditNanoUSD, &item.Order.PriceMinor, &item.Order.Currency, &item.Order.Status,
			&item.Order.ExternalOrderID, &item.Order.CheckoutSessionID, &item.Order.PaymentIntentID, &item.Order.CheckoutURL,
			&item.Order.RefundedMinor, &item.Order.RefundStatus, &item.Order.RefundError,
			&item.Order.ExpiresAt, &item.Order.PaidAt, &item.Order.CancelledAt, &item.Order.RefundedAt,
			&item.Order.Metadata, &item.Order.CreatedAt, &item.Order.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Service) confirmRefundTx(ctx context.Context, orderID, refundID uuid.UUID, providerRefundID string, rawPayload []byte) (RechargeOrder, PaymentRefund, error) {
	var (
		order  RechargeOrder
		refund PaymentRefund
	)
	if len(rawPayload) == 0 {
		rawPayload = []byte("{}")
	}
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := scanOrderTxForUpdate(ctx, tx, orderID, &order); err != nil {
			return err
		}
		if err := scanRefundRow(tx.QueryRow(ctx, `
			SELECT `+refundColumns+`
			FROM payment_refunds
			WHERE id = $1
			FOR UPDATE
		`, refundID), &refund); err != nil {
			return err
		}
		if providerRefundID != "" && refund.ProviderRefundID == "" {
			refund.ProviderRefundID = providerRefundID
		}
		refund.ProviderPayload = rawPayload
		return s.applyConfirmedRefundInTx(ctx, tx, &order, &refund)
	})
	return order, refund, err
}

func (s *Service) applyConfirmedRefundInTx(ctx context.Context, tx pgx.Tx, order *RechargeOrder, refund *PaymentRefund) error {
	if refund.LedgerApplied && refund.Status == "confirmed" {
		return nil
	}
	// Ensure initial credit grant was applied before clawing back (handles out-of-order refund arrival).
	if order.Status == "pending" || order.Status == "expired" || order.Status == "cancelled" || order.Status == "failed" {
		if _, err := tx.Exec(ctx, `
			UPDATE recharge_orders SET status = 'paid', paid_at = COALESCE(paid_at, NOW()), updated_at = NOW()
			WHERE id = $1
		`, order.ID); err != nil {
			return err
		}
		order.Status = "paid"
	}
	if _, err := billing.ApplyBalanceTx(ctx, tx, billing.CreditInput{
		WorkspaceID:    order.WorkspaceID,
		AppID:          order.AppID,
		UserID:         order.UserID,
		AmountNanoUSD:  order.CreditNanoUSD,
		EntryType:      "recharge",
		IdempotencyKey: "recharge:" + order.ID.String(),
		ReferenceType:  "recharge_order",
		ReferenceID:    order.ID.String(),
	}); err != nil {
		return err
	}

	prevCum := order.RefundedMinor
	newCum := min(order.PriceMinor, prevCum+refund.AmountMinor)
	if newCum < prevCum {
		newCum = prevCum
	}
	reversalNano := proportionalNanoUSD(order.CreditNanoUSD, newCum, order.PriceMinor) -
		proportionalNanoUSD(order.CreditNanoUSD, prevCum, order.PriceMinor)
	if reversalNano < 0 {
		reversalNano = 0
	}

	if reversalNano > 0 {
		if _, err := billing.ApplyBalanceTx(ctx, tx, billing.CreditInput{
			WorkspaceID:    order.WorkspaceID,
			AppID:          order.AppID,
			UserID:         order.UserID,
			AmountNanoUSD:  -reversalNano,
			EntryType:      "refund",
			IdempotencyKey: "refund:" + order.ID.String() + ":" + refund.ID.String(),
			ReferenceType:  "payment_refund",
			ReferenceID:    refund.ID.String(),
			Metadata: map[string]any{
				"order_no":           order.OrderNo,
				"provider":           order.Provider,
				"provider_refund_id": refund.ProviderRefundID,
				"operation_key":      refund.OperationKey,
				"amount_minor":       refund.AmountMinor,
				"currency":           order.Currency,
			},
		}); err != nil {
			return err
		}
	}

	payloadBytes := refund.ProviderPayload
	if len(payloadBytes) == 0 {
		payloadBytes = []byte("{}")
	}
	if err := scanRefundRow(tx.QueryRow(ctx, `
		UPDATE payment_refunds
		SET status = 'confirmed',
		    ledger_applied = true,
		    credit_reversal_nano = $2,
		    provider_refund_id = COALESCE(NULLIF($3, ''), provider_refund_id),
		    provider_payload = $4,
		    error_message = '',
		    confirmed_at = COALESCE(confirmed_at, NOW()),
		    updated_at = NOW()
		WHERE id = $1
		RETURNING `+refundColumns,
		refund.ID, reversalNano, refund.ProviderRefundID, payloadBytes), refund); err != nil {
		return err
	}

	newOrderStatus := order.Status
	newRefundStatus := "partial"
	if newCum >= order.PriceMinor {
		newOrderStatus = "refunded"
		newRefundStatus = "confirmed"
	}
	return scanOrderRow(tx.QueryRow(ctx, `
		UPDATE recharge_orders
		SET status = $2,
		    refunded_minor = $3,
		    refund_status = $4,
		    refund_error = '',
		    refunded_at = CASE WHEN $2 = 'refunded' THEN COALESCE(refunded_at, NOW()) ELSE refunded_at END,
		    updated_at = NOW()
		WHERE id = $1
		RETURNING `+orderColumns,
		order.ID, newOrderStatus, newCum, newRefundStatus), order)
}

func (s *Service) failRefundAttempt(ctx context.Context, orderID, refundID uuid.UUID, errMsg string, definitive bool) (RechargeOrder, PaymentRefund, error) {
	refundStatus := "pending"
	orderRefundStatus := "pending"
	if definitive {
		refundStatus = "failed"
		orderRefundStatus = "failed"
	}
	_, _ = s.pool.Exec(ctx, `
		UPDATE payment_refunds
		SET status = $2, error_message = $3, updated_at = NOW()
		WHERE id = $1 AND status <> 'confirmed'
	`, refundID, refundStatus, errMsg)
	_, _ = s.pool.Exec(ctx, `
		UPDATE recharge_orders
		SET refund_status = CASE WHEN refunded_minor > 0 AND $2 = 'failed' THEN 'partial' ELSE $2 END,
		    refund_error = $3,
		    updated_at = NOW()
		WHERE id = $1 AND status = 'paid'
	`, orderID, orderRefundStatus, errMsg)

	var retErr error
	if definitive {
		retErr = errors.New(errMsg)
	} else {
		retErr = fmt.Errorf("%w: %s", ErrRefundPending, errMsg)
	}
	return s.reloadOrderAndRefund(ctx, orderID, refundID, retErr)
}

func (s *Service) reloadOrderAndRefund(ctx context.Context, orderID, refundID uuid.UUID, retErr error) (RechargeOrder, PaymentRefund, error) {
	var (
		order  RechargeOrder
		refund PaymentRefund
	)
	_ = scanOrderRow(s.pool.QueryRow(ctx, `SELECT `+orderColumns+` FROM recharge_orders WHERE id = $1`, orderID), &order)
	_ = scanRefundRow(s.pool.QueryRow(ctx, `SELECT `+refundColumns+` FROM payment_refunds WHERE id = $1`, refundID), &refund)
	return order, refund, retErr
}

func (s *Service) reconcileStripeChargeRefundWebhook(ctx context.Context, acct PaymentAccount, orderID uuid.UUID, amountRefunded int64, currency string, refunds []stripeRefundResp, rawPayload []byte) (RechargeOrder, *PaymentRefund, error) {
	if len(refunds) > 0 {
		var lastOrder RechargeOrder
		var lastRef *PaymentRefund
		for _, rf := range refunds {
			if strings.ToLower(rf.Status) != "succeeded" {
				continue
			}
			o, r, err := s.reconcileStripeSingleRefundWebhook(ctx, acct, rf, rawPayload)
			if err != nil {
				return RechargeOrder{}, nil, err
			}
			lastOrder = o
			lastRef = r
		}
		if lastRef != nil {
			return lastOrder, lastRef, nil
		}
	}
	// Fallback when charge.refunded lacks embedded refunds array: synthesize single refund delta up to amountRefunded.
	var (
		order RechargeOrder
		ref   PaymentRefund
	)
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := scanOrderTxForUpdate(ctx, tx, orderID, &order); err != nil {
			return err
		}
		if order.WorkspaceID != acct.WorkspaceID {
			return ErrMerchantMismatch
		}
		if currency != "" && !strings.EqualFold(order.Currency, currency) {
			return ErrCurrencyMismatch
		}
		delta := amountRefunded - order.RefundedMinor
		if delta <= 0 {
			return nil
		}
		opKey := fmt.Sprintf("stripe-charge-refund-%s-%d", order.ID.String(), amountRefunded)
		err := scanRefundRow(tx.QueryRow(ctx, `
			SELECT `+refundColumns+` FROM payment_refunds WHERE operation_key = $1 FOR UPDATE
		`, opKey), &ref)
		if errors.Is(err, pgx.ErrNoRows) {
			if err := scanRefundRow(tx.QueryRow(ctx, `
				INSERT INTO payment_refunds (
					id, order_id, workspace_id, app_id, payment_account_id, provider, merchant_id,
					operation_key, amount_minor, currency, status, provider_payload
				) VALUES ($1,$2,$3,$4,$5,'stripe',$6,$7,$8,$9,'pending',$10)
				RETURNING `+refundColumns,
				uuid.New(), order.ID, order.WorkspaceID, order.AppID, order.PaymentAccountID,
				order.MerchantID, opKey, delta, order.Currency, rawPayload), &ref); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		return s.applyConfirmedRefundInTx(ctx, tx, &order, &ref)
	})
	if err != nil {
		return RechargeOrder{}, nil, err
	}
	return order, &ref, nil
}

func (s *Service) reconcileStripeSingleRefundWebhook(ctx context.Context, acct PaymentAccount, rf stripeRefundResp, rawPayload []byte) (RechargeOrder, *PaymentRefund, error) {
	var (
		order RechargeOrder
		ref   PaymentRefund
	)
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		// Look up by provider_refund_id or metadata.operation_key or metadata.refund_id first.
		err := scanRefundRow(tx.QueryRow(ctx, `
			SELECT `+refundColumns+`
			FROM payment_refunds
			WHERE workspace_id = $1
			  AND (
				(provider = 'stripe' AND provider_refund_id = $2 AND $2 <> '')
				OR (operation_key = $3 AND $3 <> '')
				OR (id::text = $4 AND $4 <> '')
			  )
			FOR UPDATE
		`, acct.WorkspaceID, rf.ID, rf.Metadata["operation_key"], rf.Metadata["refund_id"]), &ref)

		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		if errors.Is(err, pgx.ErrNoRows) {
			orderID, oidErr := s.resolveOrderIDByMetadataOrIntent(ctx, acct.WorkspaceID, rf.Metadata["order_id"], string(rf.PaymentIntent))
			if oidErr != nil {
				return oidErr
			}
			if err := scanOrderTxForUpdate(ctx, tx, orderID, &order); err != nil {
				return err
			}
			if err := scanRefundRow(tx.QueryRow(ctx, `
				INSERT INTO payment_refunds (
					id, order_id, workspace_id, app_id, payment_account_id, provider, merchant_id,
					operation_key, provider_refund_id, amount_minor, currency, status, provider_payload
				) VALUES ($1,$2,$3,$4,$5,'stripe',$6,$7,$8,$9,$10,'pending',$11)
				RETURNING `+refundColumns,
				uuid.New(), order.ID, order.WorkspaceID, order.AppID, order.PaymentAccountID,
				order.MerchantID, "stripe-webhook-"+rf.ID, rf.ID, rf.Amount, order.Currency, rawPayload), &ref); err != nil {
				return err
			}
		} else {
			if err := scanOrderTxForUpdate(ctx, tx, ref.OrderID, &order); err != nil {
				return err
			}
		}

		if rf.ID != "" {
			ref.ProviderRefundID = rf.ID
		}
		ref.ProviderPayload = rawPayload

		switch strings.ToLower(rf.Status) {
		case "succeeded":
			if err := checkStripeRefundMoney(ref, rf); err != nil {
				return err
			}
			return s.applyConfirmedRefundInTx(ctx, tx, &order, &ref)
		case "failed", "canceled":
			msg := rf.FailureReason
			if msg == "" {
				msg = "stripe refund " + rf.Status
			}
			if err := scanRefundRow(tx.QueryRow(ctx, `
				UPDATE payment_refunds
				SET status = 'failed', error_message = $2, provider_refund_id = COALESCE(NULLIF($3, ''), provider_refund_id),
				    provider_payload = $4, updated_at = NOW()
				WHERE id = $1 AND status <> 'confirmed'
				RETURNING `+refundColumns, ref.ID, msg, ref.ProviderRefundID, rawPayload), &ref); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			return scanOrderRow(tx.QueryRow(ctx, `
				UPDATE recharge_orders
				SET refund_status = CASE WHEN refunded_minor > 0 THEN 'partial' ELSE 'failed' END,
				    refund_error = $2, updated_at = NOW()
				WHERE id = $1 AND status = 'paid'
				RETURNING `+orderColumns, order.ID, msg), &order)
		default:
			return nil
		}
	})
	if err != nil {
		return RechargeOrder{}, nil, err
	}
	return order, &ref, nil
}

func (s *Service) reconcileWechatRefundWebhook(ctx context.Context, acct PaymentAccount, rf wechatRefundResp, rawPayload []byte) (RechargeOrder, *PaymentRefund, error) {
	var (
		order RechargeOrder
		ref   PaymentRefund
	)
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		err := scanOrderRow(tx.QueryRow(ctx, `
			SELECT `+orderColumns+`
			FROM recharge_orders
			WHERE workspace_id = $1 AND order_no = $2
			FOR UPDATE
		`, acct.WorkspaceID, strings.TrimSpace(rf.OutTradeNo)), &order)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrOrderNotFound
		}
		if err != nil {
			return err
		}

		err = scanRefundRow(tx.QueryRow(ctx, `
			SELECT `+refundColumns+`
			FROM payment_refunds
			WHERE order_id = $1
			  AND (
				(provider = 'wechat' AND provider_refund_id = $2 AND $2 <> '')
				OR ('rf-' || REPLACE(id::text, '-', '') = $3 AND $3 <> '')
				OR (operation_key = $3 AND $3 <> '')
			  )
			FOR UPDATE
		`, order.ID, rf.RefundID, rf.OutRefundNo), &ref)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if errors.Is(err, pgx.ErrNoRows) {
			amt := rf.Amount.Refund
			if amt <= 0 {
				amt = order.PriceMinor - order.RefundedMinor
			}
			opKey := "wechat-webhook-" + rf.RefundID
			if rf.OutRefundNo != "" {
				opKey = "wechat-webhook-" + rf.OutRefundNo
			}
			if err := scanRefundRow(tx.QueryRow(ctx, `
				INSERT INTO payment_refunds (
					id, order_id, workspace_id, app_id, payment_account_id, provider, merchant_id,
					operation_key, provider_refund_id, amount_minor, currency, status, provider_payload
				) VALUES ($1,$2,$3,$4,$5,'wechat',$6,$7,$8,$9,$10,'pending',$11)
				RETURNING `+refundColumns,
				uuid.New(), order.ID, order.WorkspaceID, order.AppID, order.PaymentAccountID,
				order.MerchantID, opKey, rf.RefundID, amt, order.Currency, rawPayload), &ref); err != nil {
				return err
			}
		}

		if rf.RefundID != "" {
			ref.ProviderRefundID = rf.RefundID
		}
		ref.ProviderPayload = rawPayload

		switch strings.ToUpper(rf.Status) {
		case "SUCCESS":
			return s.applyConfirmedRefundInTx(ctx, tx, &order, &ref)
		case "ABNORMAL", "CLOSED":
			msg := "wechat refund " + rf.Status
			if err := scanRefundRow(tx.QueryRow(ctx, `
				UPDATE payment_refunds
				SET status = 'failed', error_message = $2, provider_refund_id = COALESCE(NULLIF($3, ''), provider_refund_id),
				    provider_payload = $4, updated_at = NOW()
				WHERE id = $1 AND status <> 'confirmed'
				RETURNING `+refundColumns, ref.ID, msg, ref.ProviderRefundID, rawPayload), &ref); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			_, _ = tx.Exec(ctx, `
				UPDATE recharge_orders
				SET refund_status = CASE WHEN refunded_minor > 0 THEN 'partial' ELSE 'failed' END,
				    refund_error = $2, updated_at = NOW()
				WHERE id = $1 AND status = 'paid'
			`, order.ID, msg)
			return nil
		default:
			return nil
		}
	})
	if err != nil {
		return RechargeOrder{}, nil, err
	}
	return order, &ref, nil
}

const refundColumns = `id, order_id, workspace_id, app_id, payment_account_id, provider, merchant_id,
	operation_key, provider_refund_id, amount_minor, currency, credit_reversal_nano,
	status, reason, error_message, actor_user_id, ledger_applied, provider_payload,
	confirmed_at, created_at, updated_at`

func scanRefundRow(row pgx.Row, r *PaymentRefund) error {
	return row.Scan(
		&r.ID, &r.OrderID, &r.WorkspaceID, &r.AppID, &r.PaymentAccountID, &r.Provider, &r.MerchantID,
		&r.OperationKey, &r.ProviderRefundID, &r.AmountMinor, &r.Currency, &r.CreditReversalNano,
		&r.Status, &r.Reason, &r.ErrorMessage, &r.ActorUserID, &r.LedgerApplied, &r.ProviderPayload,
		&r.ConfirmedAt, &r.CreatedAt, &r.UpdatedAt,
	)
}

func wechatOutRefundNo(refundID uuid.UUID) string {
	return "rf-" + strings.ReplaceAll(refundID.String(), "-", "")
}

func proportionalNanoUSD(creditNano, partMinor, totalMinor int64) int64 {
	if totalMinor <= 0 || partMinor <= 0 {
		return 0
	}
	if partMinor >= totalMinor {
		return creditNano
	}
	num := new(big.Int).Mul(big.NewInt(creditNano), big.NewInt(partMinor))
	half := new(big.Int).Div(big.NewInt(totalMinor), big.NewInt(2))
	num.Add(num, half)
	den := big.NewInt(totalMinor)
	return new(big.Int).Div(num, den).Int64()
}
