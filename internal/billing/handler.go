package billing

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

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

		pr.Post("/api/v1/billing/credit", l.handleAdminCredit(authSvc))
		pr.Post("/api/v1/billing/redemption-codes", l.handleCreateRedemptionCode(authSvc))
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
