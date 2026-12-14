package billing

import (
	"errors"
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

// RegisterRoutes mounts user and admin billing endpoints onto router.
func (l *Ledger) RegisterRoutes(r chi.Router, authSvc *auth.Service) {
	r.Group(func(pr chi.Router) {
		pr.Use(authSvc.RequireAuth)

		pr.Get("/api/v1/billing/wallet", l.handleGetWallet)
		pr.Get("/api/v1/billing/ledger", l.handleListLedger)
		pr.Post("/api/v1/billing/redeem", l.handleRedeemCode)
		pr.Get("/api/v1/billing/redemptions", l.handleListRedemptions(authSvc))
		pr.Get("/api/v1/billing/quota-grants", l.handleListQuotaGrants(authSvc))

		pr.Post("/api/v1/billing/credit", l.handleAdminCredit(authSvc))
		pr.Post("/api/v1/billing/quota-grants", l.handleCreateQuotaGrant(authSvc))
		pr.Get("/api/v1/billing/redemption-codes", l.handleListRedemptionCodes(authSvc))
		pr.Post("/api/v1/billing/redemption-codes", l.handleCreateRedemptionCode(authSvc))
		pr.Post("/api/v1/billing/redemption-codes/bulk", l.handleBulkCreateRedemptionCodes(authSvc))
		pr.Patch("/api/v1/billing/redemption-codes/{codeId}", l.handleUpdateRedemptionCode(authSvc))
	})
}

func (l *Ledger) requireBillingAccess(w http.ResponseWriter, r *http.Request, authSvc *auth.Service, wsID uuid.UUID) (auth.Principal, bool) {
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

func (l *Ledger) handleGetWallet(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	wallet, err := l.GetWallet(r.Context(), p.WorkspaceID, p.AppID, p.UserID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, wallet)
}

func (l *Ledger) handleListLedger(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	wallet, err := l.GetWallet(r.Context(), p.WorkspaceID, p.AppID, p.UserID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	entries, err := l.ListLedger(r.Context(), wallet.ID, limit)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if entries == nil {
		entries = []LedgerEntry{}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (l *Ledger) handleAdminCredit(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		var body struct {
			WorkspaceID    string `json:"workspace_id"`
			AppID          string `json:"app_id"`
			UserID         string `json:"user_id"`
			AmountNanoUSD  int64  `json:"amount_nano_usd"`
			IdempotencyKey string `json:"idempotency_key"`
			Note           string `json:"note"`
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
		if _, ok := l.requireBillingAccess(w, r, authSvc, wsID); !ok {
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
			if err := l.pool.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM apps WHERE id = $1 AND workspace_id = $2)`, parsed, wsID).Scan(&belongs); err != nil || !belongs {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", "app does not belong to target workspace")
				return
			}
			appID = parsed
		} else if wsID != p.WorkspaceID {
			if err := l.pool.QueryRow(r.Context(), `SELECT id FROM apps WHERE workspace_id = $1 AND is_default = true`, wsID).Scan(&appID); err != nil {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "default app not found in workspace")
				return
			}
		}

		userID := p.UserID
		if body.UserID != "" {
			parsed, err := uuid.Parse(body.UserID)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid user_id")
				return
			}
			var userWS, userApp uuid.UUID
			if err := l.pool.QueryRow(r.Context(), `SELECT workspace_id, app_id FROM users WHERE id = $1`, parsed).Scan(&userWS, &userApp); err != nil {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "target user not found")
				return
			}
			if userWS != wsID {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", "target user belongs to another workspace")
				return
			}
			if body.AppID == "" {
				appID = userApp
			} else if userApp != appID {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "target user does not belong to app_id")
				return
			}
			userID = parsed
		}
		if body.IdempotencyKey == "" {
			body.IdempotencyKey = "admin_credit:" + uuid.NewString()
		}

		wallet, err := l.Credit(r.Context(), CreditInput{
			WorkspaceID:    wsID,
			AppID:          appID,
			UserID:         userID,
			AmountNanoUSD:  body.AmountNanoUSD,
			EntryType:      "admin_credit",
			IdempotencyKey: body.IdempotencyKey,
			ReferenceType:  "admin",
			ReferenceID:    p.UserID.String(),
			Metadata:       map[string]any{"note": body.Note},
		})
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, wallet)
	}
}

func (l *Ledger) handleCreateRedemptionCode(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		var body struct {
			WorkspaceID   string     `json:"workspace_id"`
			AppID         string     `json:"app_id"`
			CreditNanoUSD int64      `json:"credit_nano_usd"`
			MaxUses       int        `json:"max_uses"`
			ExpiresAt     *time.Time `json:"expires_at"`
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
		if _, ok := l.requireBillingAccess(w, r, authSvc, wsID); !ok {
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
			if err := l.pool.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM apps WHERE id = $1 AND workspace_id = $2)`, parsed, wsID).Scan(&belongs); err != nil || !belongs {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", "app does not belong to target workspace")
				return
			}
			appID = parsed
		} else if wsID != p.WorkspaceID {
			if err := l.pool.QueryRow(r.Context(), `SELECT id FROM apps WHERE workspace_id = $1 AND is_default = true`, wsID).Scan(&appID); err != nil {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "default app not found in workspace")
				return
			}
		}

		code, codeID, err := l.CreateRedemptionCode(r.Context(), wsID, appID, p.UserID, body.CreditNanoUSD, body.MaxUses, body.ExpiresAt)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusCreated, map[string]any{
			"id":              codeID,
			"code":            code,
			"credit_nano_usd": body.CreditNanoUSD,
			"max_uses":        max(1, body.MaxUses),
		})
	}
}

func (l *Ledger) handleRedeemCode(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var body struct {
		Code string `json:"code"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	wallet, credited, err := l.RedeemCode(r.Context(), p.WorkspaceID, p.AppID, p.UserID, body.Code)
	if err != nil {
		if errors.Is(err, ErrRedeemInvalid) {
			httpx.WriteError(w, http.StatusBadRequest, "invalid_code", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"credited_nano_usd": credited,
		"wallet":            wallet,
	})
}

func (l *Ledger) handleListRedemptions(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("scope")), "workspace") {
			wsID, err := auth.ResolveTargetWorkspace(r, p, r.URL.Query().Get("workspace_id"))
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
				return
			}
			if _, ok := l.requireBillingAccess(w, r, authSvc, wsID); !ok {
				return
			}
			items, err := l.ListRedemptionHistory(r.Context(), wsID, nil, limit)
			if err != nil {
				httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			httpx.WriteJSON(w, http.StatusOK, map[string]any{"redemptions": items})
			return
		}
		userID := p.UserID
		items, err := l.ListRedemptionHistory(r.Context(), p.WorkspaceID, &userID, limit)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"redemptions": items})
	}
}

func (l *Ledger) handleListRedemptionCodes(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		wsID, err := auth.ResolveTargetWorkspace(r, p, r.URL.Query().Get("workspace_id"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		if _, ok := l.requireBillingAccess(w, r, authSvc, wsID); !ok {
			return
		}
		var appID *uuid.UUID
		if qApp := strings.TrimSpace(r.URL.Query().Get("app_id")); qApp != "" {
			parsed, err := uuid.Parse(qApp)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid app_id")
				return
			}
			appID = &parsed
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		codes, err := l.ListRedemptionCodes(r.Context(), wsID, appID, limit)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"codes": codes})
	}
}

func (l *Ledger) handleBulkCreateRedemptionCodes(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		var body struct {
			WorkspaceID   string     `json:"workspace_id"`
			AppID         string     `json:"app_id"`
			Count         int        `json:"count"`
			CreditNanoUSD int64      `json:"credit_nano_usd"`
			MaxUses       int        `json:"max_uses"`
			ExpiresAt     *time.Time `json:"expires_at"`
			BatchLabel    string     `json:"batch_label"`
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
		if _, ok := l.requireBillingAccess(w, r, authSvc, wsID); !ok {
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
			if err := l.pool.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM apps WHERE id = $1 AND workspace_id = $2)`, parsed, wsID).Scan(&belongs); err != nil || !belongs {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", "app does not belong to target workspace")
				return
			}
			appID = parsed
		} else if wsID != p.WorkspaceID {
			if err := l.pool.QueryRow(r.Context(), `SELECT id FROM apps WHERE workspace_id = $1 AND is_default = true`, wsID).Scan(&appID); err != nil {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "default app not found in workspace")
				return
			}
		}
		codes, err := l.BulkCreateRedemptionCodes(r.Context(), wsID, appID, p.UserID, body.Count, body.CreditNanoUSD, body.MaxUses, body.ExpiresAt, body.BatchLabel)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusCreated, map[string]any{
			"count": len(codes),
			"codes": codes,
		})
	}
}

func (l *Ledger) handleUpdateRedemptionCode(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		codeID, err := uuid.Parse(chi.URLParam(r, "codeId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid codeId")
			return
		}
		var wsID uuid.UUID
		err = l.pool.QueryRow(r.Context(), `SELECT workspace_id FROM redemption_codes WHERE id = $1`, codeID).Scan(&wsID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "redemption code not found")
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if _, ok := l.requireBillingAccess(w, r, authSvc, wsID); !ok {
			return
		}
		var body struct {
			IsActive *bool `json:"is_active"`
		}
		if err := httpx.DecodeJSON(w, r, &body); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		if body.IsActive == nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "is_active is required")
			return
		}
		item, err := l.SetRedemptionCodeActive(r.Context(), wsID, codeID, *body.IsActive)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "redemption code not found")
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, "update_code_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, item)
	}
}

func (l *Ledger) handleListQuotaGrants(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("scope")), "workspace") {
			wsID, err := auth.ResolveTargetWorkspace(r, p, r.URL.Query().Get("workspace_id"))
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
				return
			}
			if _, ok := l.requireBillingAccess(w, r, authSvc, wsID); !ok {
				return
			}
			var userID *uuid.UUID
			if qUser := strings.TrimSpace(r.URL.Query().Get("user_id")); qUser != "" {
				parsed, err := uuid.Parse(qUser)
				if err != nil {
					httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid user_id")
					return
				}
				userID = &parsed
			}
			var appID uuid.UUID
			if qApp := strings.TrimSpace(r.URL.Query().Get("app_id")); qApp != "" {
				parsed, err := uuid.Parse(qApp)
				if err != nil {
					httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid app_id")
					return
				}
				appID = parsed
			}
			grants, err := l.ListQuotaGrants(r.Context(), wsID, appID, userID)
			if err != nil {
				httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			httpx.WriteJSON(w, http.StatusOK, map[string]any{"quota_grants": grants})
			return
		}
		userID := p.UserID
		grants, err := l.ListQuotaGrants(r.Context(), p.WorkspaceID, p.AppID, &userID)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"quota_grants": grants})
	}
}

func (l *Ledger) handleCreateQuotaGrant(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		var body struct {
			WorkspaceID   string     `json:"workspace_id"`
			AppID         string     `json:"app_id"`
			UserID        string     `json:"user_id"`
			Name          string     `json:"name"`
			LimitCount    int        `json:"limit_count"`
			AllowedModels []string   `json:"allowed_models"`
			ExpiresAt     *time.Time `json:"expires_at"`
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
		if _, ok := l.requireBillingAccess(w, r, authSvc, wsID); !ok {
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
			if err := l.pool.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM apps WHERE id = $1 AND workspace_id = $2)`, parsed, wsID).Scan(&belongs); err != nil || !belongs {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", "app does not belong to target workspace")
				return
			}
			appID = parsed
		} else if wsID != p.WorkspaceID {
			if err := l.pool.QueryRow(r.Context(), `SELECT id FROM apps WHERE workspace_id = $1 AND is_default = true`, wsID).Scan(&appID); err != nil {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "default app not found in workspace")
				return
			}
		}

		userID := p.UserID
		if body.UserID != "" {
			parsed, err := uuid.Parse(body.UserID)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid user_id")
				return
			}
			var userWS, userApp uuid.UUID
			if err := l.pool.QueryRow(r.Context(), `SELECT workspace_id, app_id FROM users WHERE id = $1`, parsed).Scan(&userWS, &userApp); err != nil {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "target user not found")
				return
			}
			if userWS != wsID {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", "target user belongs to another workspace")
				return
			}
			if body.AppID == "" {
				appID = userApp
			} else if userApp != appID {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "target user does not belong to app_id")
				return
			}
			userID = parsed
		}

		grant, err := l.CreateQuotaGrant(r.Context(), CreateQuotaGrantInput{
			WorkspaceID:   wsID,
			AppID:         appID,
			UserID:        userID,
			Name:          body.Name,
			LimitCount:    body.LimitCount,
			AllowedModels: body.AllowedModels,
			ExpiresAt:     body.ExpiresAt,
		})
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusCreated, grant)
	}
}
