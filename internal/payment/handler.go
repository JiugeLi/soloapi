package payment

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/httpx"
)

// RegisterRoutes mounts user order/checkout endpoints, admin commerce management, and public payment webhooks.
func (s *Service) RegisterRoutes(r chi.Router, authSvc *auth.Service) {
	// Signature-verified public webhooks per workspace payment account (or stable webhook_account_id)
	r.Post("/api/v1/payment/webhooks/stripe/{accountId}", s.handleStripeWebhook)
	r.Post("/api/v1/payment/webhooks/wechat/{accountId}", s.handleWechatWebhook)

	r.Group(func(pr chi.Router) {
		pr.Use(authSvc.RequireAuth)

		pr.Get("/api/v1/payment/methods", s.handleListMethods)
		pr.Get("/api/v1/payment/packages", s.handleListPackages)
		pr.Get("/api/v1/payment/orders", s.handleListOrders)
		pr.Post("/api/v1/payment/orders", s.handleCreateOrder)
		pr.Post("/api/v1/payment/checkout", s.handleCheckout)
		pr.Get("/api/v1/payment/orders/{orderId}", s.handleGetOrder)
		pr.Post("/api/v1/payment/orders/{orderId}/pay", s.handleRetryPay)
		pr.Post("/api/v1/payment/orders/{orderId}/sync", s.handleSyncOrder)
		pr.Post("/api/v1/payment/orders/{orderId}/cancel", s.handleCancelOrder)

		pr.Group(func(ar chi.Router) {
			ar.Use(auth.RequireSystemPermission("billing:manage"))
			ar.Post("/api/v1/payment/packages", s.handleCreatePackage)
			ar.Get("/api/v1/payment/accounts", s.handleListAccounts)
			ar.Post("/api/v1/payment/accounts", s.handleCreateAccount)
			ar.Patch("/api/v1/payment/accounts/{accountId}", s.handleUpdateAccount)
			ar.Post("/api/v1/payment/orders/{orderId}/mark-paid", s.handleMarkPaid)
			ar.Post("/api/v1/payment/orders/{orderId}/refund", s.handleRefund)
			ar.Post("/api/v1/payment/refunds/{refundId}/reconcile", s.handleReconcileRefund)
			ar.Get("/api/v1/payment/reconciliation", s.handleListReconciliation)
			ar.Get("/api/v1/payment/events", s.handleListEvents)
		})
	})
}

func (s *Service) handleListMethods(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	methods, err := s.ListEnabledMethods(r.Context(), p.WorkspaceID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"methods": methods})
}

func (s *Service) handleListPackages(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	appID := p.AppID
	if q := strings.TrimSpace(r.URL.Query().Get("app_id")); q != "" {
		parsed, err := uuid.Parse(q)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid app_id")
			return
		}
		appID = parsed
	}
	pkgs, err := s.ListPackages(r.Context(), p.WorkspaceID, appID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"packages": pkgs})
}

func (s *Service) handleCreatePackage(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var body struct {
		WorkspaceID   string `json:"workspace_id"`
		AppID         string `json:"app_id"`
		Name          string `json:"name"`
		CreditNanoUSD int64  `json:"credit_nano_usd"`
		PriceMinor    int64  `json:"price_minor"`
		Currency      string `json:"currency"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	wsID, appID := p.WorkspaceID, p.AppID
	if body.WorkspaceID != "" {
		parsed, err := uuid.Parse(body.WorkspaceID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		wsID = parsed
	}
	if body.AppID != "" {
		parsed, err := uuid.Parse(body.AppID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid app_id")
			return
		}
		appID = parsed
	}
	pkg, err := s.CreatePackage(r.Context(), wsID, appID, body.Name, body.CreditNanoUSD, body.PriceMinor, body.Currency)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "create_package_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, pkg)
}

func (s *Service) handleListAccounts(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	wsID := p.WorkspaceID
	if q := strings.TrimSpace(r.URL.Query().Get("workspace_id")); q != "" {
		parsed, err := uuid.Parse(q)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		wsID = parsed
	}
	accts, err := s.ListPaymentAccounts(r.Context(), wsID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"accounts": accts})
}

func (s *Service) handleCreateAccount(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var body struct {
		WorkspaceID string         `json:"workspace_id"`
		Provider    string         `json:"provider"`
		Name        string         `json:"name"`
		Config      map[string]any `json:"config"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	wsID := p.WorkspaceID
	if body.WorkspaceID != "" {
		parsed, err := uuid.Parse(body.WorkspaceID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		wsID = parsed
	}
	acct, err := s.CreatePaymentAccount(r.Context(), wsID, body.Provider, body.Name, body.Config)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "create_account_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, acct)
}

func (s *Service) handleUpdateAccount(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	accountID, err := uuid.Parse(chi.URLParam(r, "accountId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid accountId")
		return
	}
	var body struct {
		Name     *string        `json:"name"`
		IsActive *bool          `json:"is_active"`
		Config   map[string]any `json:"config"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	acct, err := s.UpdatePaymentAccount(r.Context(), p.WorkspaceID, accountID, body.Name, body.IsActive, body.Config)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "update_account_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, acct)
}

func (s *Service) handleCreateOrder(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var body struct {
		PackageID        string `json:"package_id"`
		PaymentAccountID string `json:"payment_account_id"`
		Provider         string `json:"provider"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	pkgID, err := uuid.Parse(body.PackageID)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid package_id")
		return
	}
	var acctID *uuid.UUID
	if body.PaymentAccountID != "" {
		parsed, err := uuid.Parse(body.PaymentAccountID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid payment_account_id")
			return
		}
		acctID = &parsed
	}
	order, err := s.CreateOrder(r.Context(), p.WorkspaceID, p.AppID, p.UserID, pkgID, acctID, body.Provider)
	if err != nil {
		if errors.Is(err, ErrPackageNotFound) {
			httpx.WriteError(w, http.StatusNotFound, "package_not_found", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "create_order_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, order)
}

func (s *Service) handleCheckout(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var body struct {
		PackageID        string `json:"package_id"`
		PaymentAccountID string `json:"payment_account_id"`
		Provider         string `json:"provider"`
		IdempotencyKey   string `json:"idempotency_key"`
		ReturnPath       string `json:"return_path"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	pkgID, err := uuid.Parse(strings.TrimSpace(body.PackageID))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid package_id")
		return
	}
	var acctID *uuid.UUID
	if strings.TrimSpace(body.PaymentAccountID) != "" {
		parsed, err := uuid.Parse(strings.TrimSpace(body.PaymentAccountID))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid payment_account_id")
			return
		}
		acctID = &parsed
	}
	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idemKey == "" {
		idemKey = strings.TrimSpace(body.IdempotencyKey)
	}

	res, err := s.CreateCheckout(r.Context(), CheckoutInput{
		WorkspaceID:      p.WorkspaceID,
		AppID:            p.AppID,
		UserID:           p.UserID,
		PackageID:        pkgID,
		PaymentAccountID: acctID,
		Provider:         body.Provider,
		IdempotencyKey:   idemKey,
		ReturnPath:       body.ReturnPath,
	})
	if err != nil {
		switch {
		case errors.Is(err, ErrPackageNotFound):
			httpx.WriteError(w, http.StatusNotFound, "package_not_found", err.Error())
		case errors.Is(err, ErrAccountDisabled), errors.Is(err, ErrAccountNotFound):
			httpx.WriteError(w, http.StatusBadRequest, "payment_channel_unavailable", err.Error())
		case errors.Is(err, ErrIdempotencyConflict):
			httpx.WriteError(w, http.StatusConflict, "idempotency_conflict", err.Error())
		default:
			httpx.WriteError(w, http.StatusBadRequest, "checkout_failed", err.Error())
		}
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, res)
}

func (s *Service) handleGetOrder(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	orderID, err := uuid.Parse(chi.URLParam(r, "orderId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid orderId")
		return
	}
	var userFilter *uuid.UUID
	if !p.HasSystemPermission("billing:manage") {
		userFilter = &p.UserID
	}
	order, err := s.GetOrder(r.Context(), p.WorkspaceID, orderID, userFilter)
	if err != nil {
		if errors.Is(err, ErrOrderNotFound) {
			httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	refunds, err := s.ListRefundsForOrder(r.Context(), p.WorkspaceID, order.ID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"order":   order,
		"refunds": refunds,
	})
}

func (s *Service) handleRetryPay(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	orderID, err := uuid.Parse(chi.URLParam(r, "orderId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid orderId")
		return
	}
	var body struct {
		ReturnPath string `json:"return_path"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil && !errors.Is(err, io.EOF) {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	res, err := s.RetryOrderPayment(r.Context(), p.WorkspaceID, p.AppID, p.UserID, orderID, body.ReturnPath)
	if err != nil {
		switch {
		case errors.Is(err, ErrOrderNotFound):
			httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
		case errors.Is(err, ErrOrderAlreadyPaid):
			httpx.WriteError(w, http.StatusConflict, "order_already_paid", err.Error())
		case errors.Is(err, ErrAccountDisabled):
			httpx.WriteError(w, http.StatusBadRequest, "payment_channel_unavailable", err.Error())
		default:
			httpx.WriteError(w, http.StatusBadRequest, "retry_pay_failed", err.Error())
		}
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (s *Service) handleSyncOrder(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	orderID, err := uuid.Parse(chi.URLParam(r, "orderId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid orderId")
		return
	}
	var userFilter *uuid.UUID
	if !p.HasSystemPermission("billing:manage") {
		userFilter = &p.UserID
	}
	order, err := s.SyncOrder(r.Context(), p.WorkspaceID, orderID, userFilter)
	if err != nil {
		if errors.Is(err, ErrOrderNotFound) {
			httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "sync_order_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"order": order})
}

func (s *Service) handleCancelOrder(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	orderID, err := uuid.Parse(chi.URLParam(r, "orderId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid orderId")
		return
	}
	var userFilter *uuid.UUID
	if !p.HasSystemPermission("billing:manage") {
		userFilter = &p.UserID
	}
	order, err := s.CancelOrder(r.Context(), p.WorkspaceID, orderID, userFilter)
	if err != nil {
		switch {
		case errors.Is(err, ErrOrderNotFound):
			httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
		case errors.Is(err, ErrOrderAlreadyPaid):
			httpx.WriteJSON(w, http.StatusConflict, map[string]any{
				"error": map[string]string{
					"code":    "order_already_paid",
					"message": err.Error(),
				},
				"order": order,
			})
		default:
			httpx.WriteError(w, http.StatusBadRequest, "cancel_order_failed", err.Error())
		}
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"order": order})
}

func (s *Service) handleListOrders(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var (
		wsID   = p.WorkspaceID
		appID  *uuid.UUID
		userID *uuid.UUID
	)
	if p.HasSystemPermission("billing:manage") {
		if q := strings.TrimSpace(r.URL.Query().Get("workspace_id")); q != "" {
			parsed, err := uuid.Parse(q)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
				return
			}
			wsID = parsed
		}
		if q := strings.TrimSpace(r.URL.Query().Get("app_id")); q != "" {
			parsed, err := uuid.Parse(q)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid app_id")
				return
			}
			appID = &parsed
		}
	} else {
		appID = &p.AppID
		userID = &p.UserID
	}

	orders, err := s.ListOrders(r.Context(), wsID, appID, userID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"orders": orders})
}

func (s *Service) handleMarkPaid(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	orderID, err := uuid.Parse(chi.URLParam(r, "orderId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid orderId")
		return
	}
	var body struct {
		ExpectedPriceMinor int64  `json:"expected_price_minor"`
		ExpectedCurrency   string `json:"expected_currency"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil && !errors.Is(err, io.EOF) {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	order, err := s.markOrderPaidVerified(r.Context(), verifiedPaymentInput{
		OrderID:          orderID,
		WorkspaceID:      p.WorkspaceID,
		Provider:         "manual",
		ExpectedMinor:    body.ExpectedPriceMinor,
		ExpectedCurrency: strings.ToUpper(strings.TrimSpace(body.ExpectedCurrency)),
		Manual:           true,
	})
	if err != nil {
		if errors.Is(err, ErrOrderNotFound) {
			httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "mark_paid_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, order)
}

func (s *Service) handleRefund(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	orderID, err := uuid.Parse(chi.URLParam(r, "orderId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid orderId")
		return
	}
	var body struct {
		OperationKey string `json:"operation_key"`
		AmountMinor  int64  `json:"amount_minor"`
		Reason       string `json:"reason"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil && !errors.Is(err, io.EOF) {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	opKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if opKey == "" {
		opKey = strings.TrimSpace(body.OperationKey)
	}

	order, refund, err := s.RefundOrderWithOptions(r.Context(), RefundOrderInput{
		WorkspaceID:  p.WorkspaceID,
		OrderID:      orderID,
		ActorUserID:  &p.UserID,
		OperationKey: opKey,
		AmountMinor:  body.AmountMinor,
		Reason:       body.Reason,
	})
	if err != nil {
		switch {
		case errors.Is(err, ErrRefundPending):
			httpx.WriteJSON(w, http.StatusAccepted, map[string]any{
				"pending": true,
				"order":   order,
				"refund":  refund,
				"message": err.Error(),
			})
		case errors.Is(err, ErrOrderNotFound):
			httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
		case errors.Is(err, ErrRefundInProgress), errors.Is(err, ErrIdempotencyConflict):
			httpx.WriteError(w, http.StatusConflict, "refund_conflict", err.Error())
		default:
			httpx.WriteError(w, http.StatusBadRequest, "refund_failed", err.Error())
		}
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"order":         order,
		"refund":        refund,
		"status":        order.Status,
		"refund_status": order.RefundStatus,
	})
}

func (s *Service) handleReconcileRefund(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	refundID, err := uuid.Parse(chi.URLParam(r, "refundId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid refundId")
		return
	}
	order, refund, err := s.ReconcileRefund(r.Context(), p.WorkspaceID, refundID)
	if err != nil {
		switch {
		case errors.Is(err, ErrRefundPending):
			httpx.WriteJSON(w, http.StatusAccepted, map[string]any{
				"pending": true,
				"order":   order,
				"refund":  refund,
				"message": err.Error(),
			})
		case errors.Is(err, ErrRefundNotFound):
			httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
		default:
			httpx.WriteError(w, http.StatusBadRequest, "reconcile_failed", err.Error())
		}
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"order":  order,
		"refund": refund,
	})
}

func (s *Service) handleListReconciliation(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	items, err := s.ListReconciliationItems(r.Context(), p.WorkspaceID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Service) handleListEvents(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	events, err := s.ListPaymentEvents(r.Context(), p.WorkspaceID, limit)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (s *Service) handleStripeWebhook(w http.ResponseWriter, r *http.Request) {
	accountID := chi.URLParam(r, "accountId")
	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "failed to read webhook body")
		return
	}

	res, err := s.VerifyAndApplyStripeWebhook(r.Context(), accountID, r.Header.Get("Stripe-Signature"), rawBody, time.Now())
	if err != nil {
		switch {
		case errors.Is(err, ErrAccountNotFound):
			httpx.WriteError(w, http.StatusNotFound, "account_not_found", "stripe payment account not found")
		case errors.Is(err, ErrInvalidSignature):
			httpx.WriteError(w, http.StatusUnauthorized, "invalid_signature", err.Error())
		default:
			httpx.WriteError(w, http.StatusBadRequest, "webhook_process_failed", err.Error())
		}
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (s *Service) handleWechatWebhook(w http.ResponseWriter, r *http.Request) {
	accountID := chi.URLParam(r, "accountId")
	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"code": "FAIL", "message": "failed to read webhook body"})
		return
	}

	_, err = s.VerifyAndApplyWechatWebhook(
		r.Context(),
		accountID,
		r.Header.Get("Wechatpay-Serial"),
		r.Header.Get("Wechatpay-Timestamp"),
		r.Header.Get("Wechatpay-Nonce"),
		r.Header.Get("Wechatpay-Signature"),
		rawBody,
		time.Now(),
	)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrInvalidSignature) {
			status = http.StatusUnauthorized
		} else if errors.Is(err, ErrAccountNotFound) {
			status = http.StatusNotFound
		}
		httpx.WriteJSON(w, status, map[string]string{"code": "FAIL", "message": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"code": "SUCCESS", "message": "success"})
}
