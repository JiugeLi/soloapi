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
	"github.com/jackc/pgx/v5"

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

		pr.Get("/api/v1/payment/methods", s.handleListMethods(authSvc))
		pr.Get("/api/v1/payment/packages", s.handleListPackages(authSvc))
		pr.Get("/api/v1/payment/orders", s.handleListOrders(authSvc))
		pr.Post("/api/v1/payment/orders", s.handleCreateOrder)
		pr.Post("/api/v1/payment/checkout", s.handleCheckout)
		pr.Get("/api/v1/payment/orders/{orderId}", s.handleGetOrder(authSvc))
		pr.Post("/api/v1/payment/orders/{orderId}/pay", s.handleRetryPay)
		pr.Post("/api/v1/payment/orders/{orderId}/sync", s.handleSyncOrder(authSvc))
		pr.Post("/api/v1/payment/orders/{orderId}/cancel", s.handleCancelOrder(authSvc))

		pr.Post("/api/v1/payment/packages", s.handleCreatePackage(authSvc))
		pr.Patch("/api/v1/payment/packages/{packageId}", s.handleUpdatePackage(authSvc))
		pr.Delete("/api/v1/payment/packages/{packageId}", s.handleArchivePackage(authSvc))

		pr.Get("/api/v1/payment/plans", s.handleListPlans(authSvc))
		pr.Post("/api/v1/payment/plans", s.handleCreatePlan(authSvc))
		pr.Patch("/api/v1/payment/plans/{planId}", s.handleUpdatePlan(authSvc))
		pr.Delete("/api/v1/payment/plans/{planId}", s.handleArchivePlan(authSvc))
		pr.Get("/api/v1/payment/subscriptions", s.handleListSubscriptions(authSvc))
		pr.Post("/api/v1/payment/subscriptions", s.handleSubscribe)
		pr.Post("/api/v1/payment/subscriptions/{subscriptionId}/cancel", s.handleCancelSubscription(authSvc))
		pr.Post("/api/v1/payment/subscriptions/{subscriptionId}/resume", s.handleResumeSubscription(authSvc))

		pr.Get("/api/v1/payment/accounts", s.handleListAccounts(authSvc))
		pr.Post("/api/v1/payment/accounts", s.handleCreateAccount(authSvc))
		pr.Patch("/api/v1/payment/accounts/{accountId}", s.handleUpdateAccount(authSvc))
		pr.Post("/api/v1/payment/orders/{orderId}/mark-paid", s.handleMarkPaid(authSvc))
		pr.Post("/api/v1/payment/orders/{orderId}/refund", s.handleRefund(authSvc))
		pr.Post("/api/v1/payment/refunds/{refundId}/reconcile", s.handleReconcileRefund(authSvc))
		pr.Get("/api/v1/payment/reconciliation", s.handleListReconciliation(authSvc))
		pr.Get("/api/v1/payment/events", s.handleListEvents(authSvc))
	})
}

func (s *Service) requireBillingAccess(w http.ResponseWriter, r *http.Request, authSvc *auth.Service, wsID uuid.UUID) (auth.Principal, bool) {
	p, _ := auth.PrincipalFromContext(r.Context())
	allowed, err := authSvc.CanAccessWorkspace(r.Context(), p, wsID, "billing:manage")
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return auth.Principal{}, false
	}
	if !allowed {
		httpx.WriteError(w, http.StatusForbidden, "forbidden", "missing required workspace permission: billing:manage")
		return auth.Principal{}, false
	}
	return p, true
}

// resolveCatalogAppFilter pins non-billing callers to their own App and rejects
// explicit app_id filters that point at another App or Workspace. Billing
// operators keep the cross-App catalog filter, but the App must belong to the
// resolved Workspace.
func (s *Service) resolveCatalogAppFilter(w http.ResponseWriter, r *http.Request, p auth.Principal, wsID uuid.UUID, canBilling, includeArchived bool) (uuid.UUID, bool) {
	appID := p.AppID
	if q := strings.TrimSpace(r.URL.Query().Get("app_id")); q != "" {
		parsed, err := uuid.Parse(q)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid app_id")
			return uuid.Nil, false
		}
		if parsed != p.AppID && !canBilling {
			httpx.WriteError(w, http.StatusForbidden, "forbidden", "missing required workspace permission: billing:manage")
			return uuid.Nil, false
		}
		if canBilling {
			var belongs bool
			if err := s.pool.QueryRow(r.Context(), "SELECT EXISTS(SELECT 1 FROM apps WHERE id = $1 AND workspace_id = $2)", parsed, wsID).Scan(&belongs); err != nil || !belongs {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", "app belongs to another workspace")
				return uuid.Nil, false
			}
		}
		appID = parsed
	} else if includeArchived || wsID != p.WorkspaceID {
		appID = uuid.Nil
	}
	return appID, true
}

func (s *Service) workspaceForTableID(w http.ResponseWriter, r *http.Request, query string, id uuid.UUID, notFoundMsg string) (uuid.UUID, bool) {
	var wsID uuid.UUID
	err := s.pool.QueryRow(r.Context(), query, id).Scan(&wsID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.WriteError(w, http.StatusNotFound, "not_found", notFoundMsg)
			return uuid.Nil, false
		}
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return uuid.Nil, false
	}
	return wsID, true
}

func (s *Service) handleListMethods(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		wsID, err := auth.ResolveTargetWorkspace(r, p, r.URL.Query().Get("workspace_id"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		if wsID != p.WorkspaceID {
			if _, ok := s.requireBillingAccess(w, r, authSvc, wsID); !ok {
				return
			}
		}
		methods, err := s.ListEnabledMethods(r.Context(), wsID)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"methods": methods})
	}
}

func (s *Service) handleListPackages(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		wsID, err := auth.ResolveTargetWorkspace(r, p, r.URL.Query().Get("workspace_id"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		includeArchived := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("include_archived")), "true") || strings.TrimSpace(r.URL.Query().Get("include_archived")) == "1"
		canBilling, err := authSvc.CanAccessWorkspace(r.Context(), p, wsID, "billing:manage")
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if (includeArchived || wsID != p.WorkspaceID) && !canBilling {
			httpx.WriteError(w, http.StatusForbidden, "forbidden", "missing required workspace permission: billing:manage")
			return
		}
		appID, ok := s.resolveCatalogAppFilter(w, r, p, wsID, canBilling, includeArchived)
		if !ok {
			return
		}

		pkgs, err := s.ListPackagesWithFilter(r.Context(), wsID, appID, includeArchived)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"packages": pkgs})
	}
}

func (s *Service) handleCreatePackage(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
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
		wsID, err := auth.ResolveTargetWorkspace(r, p, body.WorkspaceID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		if _, ok := s.requireBillingAccess(w, r, authSvc, wsID); !ok {
			return
		}
		appID := p.AppID
		if body.AppID != "" {
			parsed, err := uuid.Parse(body.AppID)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid app_id")
				return
			}
			var belongs bool
			if err := s.pool.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM apps WHERE id = $1 AND workspace_id = $2)`, parsed, wsID).Scan(&belongs); err != nil || !belongs {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", "app belongs to another workspace")
				return
			}
			appID = parsed
		} else if wsID != p.WorkspaceID {
			if err := s.pool.QueryRow(r.Context(), `SELECT id FROM apps WHERE workspace_id = $1 AND is_default = true`, wsID).Scan(&appID); err != nil {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "default app not found in workspace")
				return
			}
		}
		pkg, err := s.CreatePackage(r.Context(), wsID, appID, body.Name, body.CreditNanoUSD, body.PriceMinor, body.Currency)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "create_package_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusCreated, pkg)
	}
}

func (s *Service) handleUpdatePackage(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		pkgID, err := uuid.Parse(chi.URLParam(r, "packageId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid packageId")
			return
		}
		wsID, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM credit_packages WHERE id = $1`, pkgID, ErrPackageNotFound.Error())
		if !ok {
			return
		}
		if _, ok := s.requireBillingAccess(w, r, authSvc, wsID); !ok {
			return
		}
		var body UpdatePackageInput
		if err := httpx.DecodeJSON(w, r, &body); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		pkg, err := s.UpdatePackage(r.Context(), wsID, pkgID, body)
		if err != nil {
			switch {
			case errors.Is(err, ErrPackageNotFound):
				httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
			case errors.Is(err, ErrPackageArchived):
				httpx.WriteError(w, http.StatusConflict, "package_archived", err.Error())
			default:
				httpx.WriteError(w, http.StatusBadRequest, "update_package_failed", err.Error())
			}
			return
		}
		httpx.WriteJSON(w, http.StatusOK, pkg)
	}
}

func (s *Service) handleArchivePackage(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		pkgID, err := uuid.Parse(chi.URLParam(r, "packageId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid packageId")
			return
		}
		wsID, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM credit_packages WHERE id = $1`, pkgID, ErrPackageNotFound.Error())
		if !ok {
			return
		}
		if _, ok := s.requireBillingAccess(w, r, authSvc, wsID); !ok {
			return
		}
		pkg, err := s.ArchivePackage(r.Context(), wsID, pkgID)
		if err != nil {
			if errors.Is(err, ErrPackageNotFound) {
				httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, "archive_package_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, pkg)
	}
}

func (s *Service) handleListPlans(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		wsID, err := auth.ResolveTargetWorkspace(r, p, r.URL.Query().Get("workspace_id"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		includeArchived := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("include_archived")), "true") || strings.TrimSpace(r.URL.Query().Get("include_archived")) == "1"
		canBilling, err := authSvc.CanAccessWorkspace(r.Context(), p, wsID, "billing:manage")
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if (includeArchived || wsID != p.WorkspaceID) && !canBilling {
			httpx.WriteError(w, http.StatusForbidden, "forbidden", "missing required workspace permission: billing:manage")
			return
		}
		appID, ok := s.resolveCatalogAppFilter(w, r, p, wsID, canBilling, includeArchived)
		if !ok {
			return
		}
		plans, err := s.ListPlans(r.Context(), wsID, appID, includeArchived)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"plans": plans})
	}
}

func (s *Service) handleCreatePlan(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		var body struct {
			WorkspaceID          string `json:"workspace_id"`
			AppID                string `json:"app_id"`
			Slug                 string `json:"slug"`
			Name                 string `json:"name"`
			Description          string `json:"description"`
			BillingInterval      string `json:"billing_interval"`
			PriceMinor           int64  `json:"price_minor"`
			Currency             string `json:"currency"`
			MonthlyCreditNanoUSD int64  `json:"monthly_credit_nano_usd"`
			MonthlyRequestQuota  int    `json:"monthly_request_quota"`
			ProviderPriceID      string `json:"provider_price_id"`
		}
		if err := httpx.DecodeJSON(w, r, &body); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		wsID, err := auth.ResolveTargetWorkspace(r, p, body.WorkspaceID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		if _, ok := s.requireBillingAccess(w, r, authSvc, wsID); !ok {
			return
		}
		appID := p.AppID
		if body.AppID != "" {
			parsed, err := uuid.Parse(body.AppID)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid app_id")
				return
			}
			var belongs bool
			if err := s.pool.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM apps WHERE id = $1 AND workspace_id = $2)`, parsed, wsID).Scan(&belongs); err != nil || !belongs {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", "app belongs to another workspace")
				return
			}
			appID = parsed
		} else if wsID != p.WorkspaceID {
			if err := s.pool.QueryRow(r.Context(), `SELECT id FROM apps WHERE workspace_id = $1 AND is_default = true`, wsID).Scan(&appID); err != nil {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "default app not found in workspace")
				return
			}
		}
		plan, err := s.CreatePlan(r.Context(), CreatePlanInput{
			WorkspaceID:          wsID,
			AppID:                appID,
			Slug:                 body.Slug,
			Name:                 body.Name,
			Description:          body.Description,
			BillingInterval:      body.BillingInterval,
			PriceMinor:           body.PriceMinor,
			Currency:             body.Currency,
			MonthlyCreditNanoUSD: body.MonthlyCreditNanoUSD,
			MonthlyRequestQuota:  body.MonthlyRequestQuota,
			ProviderPriceID:      body.ProviderPriceID,
		})
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "create_plan_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusCreated, plan)
	}
}

func (s *Service) handleUpdatePlan(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		planID, err := uuid.Parse(chi.URLParam(r, "planId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid planId")
			return
		}
		wsID, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM membership_plans WHERE id = $1`, planID, ErrPlanNotFound.Error())
		if !ok {
			return
		}
		if _, ok := s.requireBillingAccess(w, r, authSvc, wsID); !ok {
			return
		}
		var body UpdatePlanInput
		if err := httpx.DecodeJSON(w, r, &body); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		plan, err := s.UpdatePlan(r.Context(), wsID, planID, body)
		if err != nil {
			switch {
			case errors.Is(err, ErrPlanNotFound):
				httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
			case errors.Is(err, ErrPlanArchived):
				httpx.WriteError(w, http.StatusConflict, "plan_archived", err.Error())
			default:
				httpx.WriteError(w, http.StatusBadRequest, "update_plan_failed", err.Error())
			}
			return
		}
		httpx.WriteJSON(w, http.StatusOK, plan)
	}
}

func (s *Service) handleArchivePlan(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		planID, err := uuid.Parse(chi.URLParam(r, "planId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid planId")
			return
		}
		wsID, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM membership_plans WHERE id = $1`, planID, ErrPlanNotFound.Error())
		if !ok {
			return
		}
		if _, ok := s.requireBillingAccess(w, r, authSvc, wsID); !ok {
			return
		}
		plan, err := s.ArchivePlan(r.Context(), wsID, planID)
		if err != nil {
			if errors.Is(err, ErrPlanNotFound) {
				httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, "archive_plan_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, plan)
	}
}

func (s *Service) handleListSubscriptions(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("scope")), "workspace") {
			wsID, err := auth.ResolveTargetWorkspace(r, p, r.URL.Query().Get("workspace_id"))
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
				return
			}
			if _, ok := s.requireBillingAccess(w, r, authSvc, wsID); !ok {
				return
			}
			subs, err := s.ListSubscriptions(r.Context(), wsID, nil)
			if err != nil {
				httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			httpx.WriteJSON(w, http.StatusOK, map[string]any{"subscriptions": subs})
			return
		}
		uid := p.UserID
		subs, err := s.ListSubscriptions(r.Context(), p.WorkspaceID, &uid)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"subscriptions": subs})
	}
}

func (s *Service) handleSubscribe(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var body struct {
		PlanID     string `json:"plan_id"`
		Provider   string `json:"provider"`
		ReturnPath string `json:"return_path"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	planID, err := uuid.Parse(strings.TrimSpace(body.PlanID))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid plan_id")
		return
	}
	res, err := s.Subscribe(r.Context(), SubscribeInput{
		WorkspaceID: p.WorkspaceID,
		AppID:       p.AppID,
		UserID:      p.UserID,
		PlanID:      planID,
		Provider:    body.Provider,
		ReturnPath:  body.ReturnPath,
	})
	if err != nil {
		switch {
		case errors.Is(err, ErrPlanNotFound):
			httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
		case errors.Is(err, ErrPlanArchived), errors.Is(err, ErrSubscriptionConflict):
			httpx.WriteError(w, http.StatusConflict, "subscription_conflict", err.Error())
		default:
			httpx.WriteError(w, http.StatusBadRequest, "subscribe_failed", err.Error())
		}
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, res)
}

func (s *Service) handleCancelSubscription(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		subID, err := uuid.Parse(chi.URLParam(r, "subscriptionId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid subscriptionId")
			return
		}
		subWS, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM user_subscriptions WHERE id = $1`, subID, ErrSubscriptionNotFound.Error())
		if !ok {
			return
		}
		canBilling, _ := authSvc.CanAccessWorkspace(r.Context(), p, subWS, "billing:manage")
		var userFilter *uuid.UUID
		if !canBilling {
			if subWS != p.WorkspaceID {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", "subscription belongs to another workspace")
				return
			}
			uid := p.UserID
			userFilter = &uid
		}
		var body struct {
			Immediate bool `json:"immediate"`
		}
		if r.ContentLength > 0 {
			_ = httpx.DecodeJSON(w, r, &body)
		}
		sub, err := s.CancelSubscription(r.Context(), subWS, subID, userFilter, body.Immediate)
		if err != nil {
			if errors.Is(err, ErrSubscriptionNotFound) {
				httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
				return
			}
			httpx.WriteError(w, http.StatusBadRequest, "cancel_subscription_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, sub)
	}
}

func (s *Service) handleResumeSubscription(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		subID, err := uuid.Parse(chi.URLParam(r, "subscriptionId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid subscriptionId")
			return
		}
		subWS, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM user_subscriptions WHERE id = $1`, subID, ErrSubscriptionNotFound.Error())
		if !ok {
			return
		}
		canBilling, _ := authSvc.CanAccessWorkspace(r.Context(), p, subWS, "billing:manage")
		var userFilter *uuid.UUID
		if !canBilling {
			if subWS != p.WorkspaceID {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", "subscription belongs to another workspace")
				return
			}
			uid := p.UserID
			userFilter = &uid
		}
		sub, err := s.ResumeSubscription(r.Context(), subWS, subID, userFilter)
		if err != nil {
			switch {
			case errors.Is(err, ErrSubscriptionNotFound):
				httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
			case errors.Is(err, ErrSubscriptionInvalidState):
				httpx.WriteError(w, http.StatusConflict, "invalid_subscription_state", err.Error())
			default:
				httpx.WriteError(w, http.StatusBadRequest, "resume_subscription_failed", err.Error())
			}
			return
		}
		httpx.WriteJSON(w, http.StatusOK, sub)
	}
}

func (s *Service) handleListAccounts(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		wsID, err := auth.ResolveTargetWorkspace(r, p, r.URL.Query().Get("workspace_id"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		if _, ok := s.requireBillingAccess(w, r, authSvc, wsID); !ok {
			return
		}
		accts, err := s.ListPaymentAccounts(r.Context(), wsID)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"accounts": accts})
	}
}

func (s *Service) handleCreateAccount(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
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
		wsID, err := auth.ResolveTargetWorkspace(r, p, body.WorkspaceID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		if _, ok := s.requireBillingAccess(w, r, authSvc, wsID); !ok {
			return
		}
		acct, err := s.CreatePaymentAccount(r.Context(), wsID, body.Provider, body.Name, body.Config)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "create_account_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusCreated, acct)
	}
}

func (s *Service) handleUpdateAccount(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		accountID, err := uuid.Parse(chi.URLParam(r, "accountId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid accountId")
			return
		}
		wsID, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM payment_accounts WHERE id = $1`, accountID, ErrAccountNotFound.Error())
		if !ok {
			return
		}
		if _, ok := s.requireBillingAccess(w, r, authSvc, wsID); !ok {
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
		acct, err := s.UpdatePaymentAccount(r.Context(), wsID, accountID, body.Name, body.IsActive, body.Config)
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

func (s *Service) handleGetOrder(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		orderID, err := uuid.Parse(chi.URLParam(r, "orderId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid orderId")
			return
		}
		orderWS, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM recharge_orders WHERE id = $1`, orderID, ErrOrderNotFound.Error())
		if !ok {
			return
		}
		canBilling, err := authSvc.CanAccessWorkspace(r.Context(), p, orderWS, "billing:manage")
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		var userFilter *uuid.UUID
		if !canBilling {
			if orderWS != p.WorkspaceID {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", "order belongs to another workspace")
				return
			}
			userFilter = &p.UserID
		}
		order, err := s.GetOrder(r.Context(), orderWS, orderID, userFilter)
		if err != nil {
			if errors.Is(err, ErrOrderNotFound) {
				httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		refunds, err := s.ListRefundsForOrder(r.Context(), orderWS, order.ID)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"order":   order,
			"refunds": refunds,
		})
	}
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

func (s *Service) handleSyncOrder(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		orderID, err := uuid.Parse(chi.URLParam(r, "orderId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid orderId")
			return
		}
		orderWS, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM recharge_orders WHERE id = $1`, orderID, ErrOrderNotFound.Error())
		if !ok {
			return
		}
		canBilling, err := authSvc.CanAccessWorkspace(r.Context(), p, orderWS, "billing:manage")
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		var userFilter *uuid.UUID
		if !canBilling {
			if orderWS != p.WorkspaceID {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", "order belongs to another workspace")
				return
			}
			userFilter = &p.UserID
		}
		order, err := s.SyncOrder(r.Context(), orderWS, orderID, userFilter)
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
}

func (s *Service) handleCancelOrder(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		orderID, err := uuid.Parse(chi.URLParam(r, "orderId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid orderId")
			return
		}
		orderWS, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM recharge_orders WHERE id = $1`, orderID, ErrOrderNotFound.Error())
		if !ok {
			return
		}
		canBilling, err := authSvc.CanAccessWorkspace(r.Context(), p, orderWS, "billing:manage")
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		var userFilter *uuid.UUID
		if !canBilling {
			if orderWS != p.WorkspaceID {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", "order belongs to another workspace")
				return
			}
			userFilter = &p.UserID
		}
		order, err := s.CancelOrder(r.Context(), orderWS, orderID, userFilter)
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
}

func (s *Service) handleListOrders(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		wsParam := strings.TrimSpace(r.URL.Query().Get("workspace_id"))
		wsID, err := auth.ResolveTargetWorkspace(r, p, wsParam)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		canBilling, err := authSvc.CanAccessWorkspace(r.Context(), p, wsID, "billing:manage")
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if wsParam != "" && !canBilling {
			httpx.WriteError(w, http.StatusForbidden, "forbidden", "missing required workspace permission: billing:manage")
			return
		}

		var (
			appID  *uuid.UUID
			userID *uuid.UUID
		)
		if canBilling {
			if q := strings.TrimSpace(r.URL.Query().Get("app_id")); q != "" {
				parsed, err := uuid.Parse(q)
				if err != nil {
					httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid app_id")
					return
				}
				appID = &parsed
			}
		} else {
			if wsID != p.WorkspaceID {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", "cannot list orders of another workspace")
				return
			}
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
}

func (s *Service) handleMarkPaid(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		orderID, err := uuid.Parse(chi.URLParam(r, "orderId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid orderId")
			return
		}
		var (
			wsID     uuid.UUID
			provider string
		)
		if err := s.pool.QueryRow(r.Context(), `SELECT workspace_id, provider FROM recharge_orders WHERE id = $1`, orderID).Scan(&wsID, &provider); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				httpx.WriteError(w, http.StatusNotFound, "not_found", ErrOrderNotFound.Error())
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if _, ok := s.requireBillingAccess(w, r, authSvc, wsID); !ok {
			return
		}
		if provider != "manual" {
			httpx.WriteError(w, http.StatusBadRequest, "mark_paid_failed", "only manual payment orders can be manually marked paid")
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
			WorkspaceID:      wsID,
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
}

func (s *Service) handleRefund(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		orderID, err := uuid.Parse(chi.URLParam(r, "orderId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid orderId")
			return
		}
		wsID, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM recharge_orders WHERE id = $1`, orderID, ErrOrderNotFound.Error())
		if !ok {
			return
		}
		p, ok := s.requireBillingAccess(w, r, authSvc, wsID)
		if !ok {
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
			WorkspaceID:  wsID,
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
}

func (s *Service) handleReconcileRefund(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		refundID, err := uuid.Parse(chi.URLParam(r, "refundId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid refundId")
			return
		}
		wsID, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM payment_refunds WHERE id = $1`, refundID, ErrRefundNotFound.Error())
		if !ok {
			return
		}
		if _, ok := s.requireBillingAccess(w, r, authSvc, wsID); !ok {
			return
		}
		order, refund, err := s.ReconcileRefund(r.Context(), wsID, refundID)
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
}

func (s *Service) handleListReconciliation(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		wsID, err := auth.ResolveTargetWorkspace(r, p, r.URL.Query().Get("workspace_id"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		if _, ok := s.requireBillingAccess(w, r, authSvc, wsID); !ok {
			return
		}
		items, err := s.ListReconciliationItems(r.Context(), wsID)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}
}

func (s *Service) handleListEvents(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		wsID, err := auth.ResolveTargetWorkspace(r, p, r.URL.Query().Get("workspace_id"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		if _, ok := s.requireBillingAccess(w, r, authSvc, wsID); !ok {
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		events, err := s.ListPaymentEvents(r.Context(), wsID, limit)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"events": events})
	}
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
