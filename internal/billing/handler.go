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

		pr.Group(func(ar chi.Router) {
			ar.Use(auth.RequireSystemPermission("billing:manage"))
			ar.Post("/api/v1/billing/credit", l.handleAdminCredit)
			ar.Post("/api/v1/billing/redemption-codes", l.handleCreateRedemptionCode)
		})
	})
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

func (l *Ledger) handleAdminCredit(w http.ResponseWriter, r *http.Request) {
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

	wsID := p.WorkspaceID
	if body.WorkspaceID != "" {
		parsed, err := uuid.Parse(body.WorkspaceID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		wsID = parsed
	}
	appID := p.AppID
	if body.AppID != "" {
		parsed, err := uuid.Parse(body.AppID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid app_id")
			return
		}
		appID = parsed
	}
	userID := p.UserID
	if body.UserID != "" {
		parsed, err := uuid.Parse(body.UserID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid user_id")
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

func (l *Ledger) handleCreateRedemptionCode(w http.ResponseWriter, r *http.Request) {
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
	wsID := p.WorkspaceID
	if body.WorkspaceID != "" {
		parsed, err := uuid.Parse(body.WorkspaceID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		wsID = parsed
	}
	appID := p.AppID
	if body.AppID != "" {
		parsed, err := uuid.Parse(body.AppID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid app_id")
			return
		}
		appID = parsed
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
