package payment

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/httpx"
)

// RegisterRoutes mounts user order endpoints, admin commerce management, and public payment webhooks.
func (s *Service) RegisterRoutes(r chi.Router, authSvc *auth.Service) {
	// Signature-verified public webhook per workspace payment account
	r.Post("/api/v1/payment/webhooks/stripe/{accountId}", s.handleStripeWebhook)

	r.Group(func(pr chi.Router) {
		pr.Use(authSvc.RequireAuth)

		pr.Get("/api/v1/payment/packages", s.handleListPackages)
		pr.Get("/api/v1/payment/orders", s.handleListOrders)
		pr.Post("/api/v1/payment/orders", s.handleCreateOrder)

		pr.Group(func(ar chi.Router) {
			ar.Use(auth.RequireSystemPermission("billing:manage"))
			ar.Post("/api/v1/payment/packages", s.handleCreatePackage)
			ar.Get("/api/v1/payment/accounts", s.handleListAccounts)
			ar.Post("/api/v1/payment/accounts", s.handleCreateAccount)
			ar.Post("/api/v1/payment/orders/{orderId}/mark-paid", s.handleMarkPaid)
			ar.Post("/api/v1/payment/orders/{orderId}/refund", s.handleRefund)
		})
	})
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
	orderID, err := uuid.Parse(chi.URLParam(r, "orderId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid orderId")
		return
	}
	order, err := s.MarkOrderPaid(r.Context(), orderID, nil, "manual", "", nil)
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
	orderID, err := uuid.Parse(chi.URLParam(r, "orderId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid orderId")
		return
	}
	order, err := s.RefundOrder(r.Context(), orderID)
	if err != nil {
		if errors.Is(err, ErrOrderNotFound) {
			httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "refund_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, order)
}

func (s *Service) handleStripeWebhook(w http.ResponseWriter, r *http.Request) {
	accountID, err := uuid.Parse(chi.URLParam(r, "accountId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid accountId")
		return
	}
	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "failed to read webhook body")
		return
	}

	_, provider, cfg, err := s.DecryptPaymentAccountConfig(r.Context(), accountID)
	if err != nil || provider != "stripe" {
		httpx.WriteError(w, http.StatusNotFound, "account_not_found", "stripe payment account not found")
		return
	}
	webhookSecret, _ := cfg["webhook_secret"].(string)
	if err := VerifyStripeSignature(r.Header.Get("Stripe-Signature"), rawBody, webhookSecret, time.Now()); err != nil {
		httpx.WriteError(w, http.StatusUnauthorized, "invalid_signature", err.Error())
		return
	}

	var event struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		Data struct {
			Object struct {
				Metadata map[string]string `json:"metadata"`
			} `json:"object"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rawBody, &event); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid stripe event JSON")
		return
	}

	if event.Type != "checkout.session.completed" && event.Type != "payment_intent.succeeded" {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ignored": true})
		return
	}

	orderIDStr := event.Data.Object.Metadata["order_id"]
	orderID, err := uuid.Parse(orderIDStr)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "missing or invalid metadata.order_id")
		return
	}

	order, err := s.MarkOrderPaid(r.Context(), orderID, &accountID, "stripe", event.ID, rawBody)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "webhook_process_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"received": true, "order": order})
}
