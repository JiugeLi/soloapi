package auth

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JiugeLi/soloapi/internal/crypto"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/internal/httpx"
)

// RegisterRoutes mounts setup, authentication, and API key endpoints onto router.
func (s *Service) RegisterRoutes(r chi.Router) {
	r.Get("/api/v1/setup/status", s.handleSetupStatus)
	r.Post("/api/v1/setup/init", s.handleSetupInit)
	r.Get("/api/v1/portal/context", s.handlePortalContext)

	r.Post("/api/v1/auth/register", s.handleRegister)
	r.Post("/api/v1/auth/login", s.handleLogin)
	r.Post("/api/v1/auth/request-password-reset", s.handleRequestPasswordReset)
	r.Post("/api/v1/auth/reset-password", s.handleResetPassword)

	r.Group(func(pr chi.Router) {
		pr.Use(s.RequireAuth)
		pr.Post("/api/v1/auth/logout", s.handleLogout)
		pr.Get("/api/v1/auth/me", s.handleMe)
		pr.Patch("/api/v1/auth/me", s.handleUpdateMe)
		pr.Post("/api/v1/auth/change-password", s.handleChangePassword)
		pr.Post("/api/v1/auth/request-email-verification", s.handleRequestEmailVerification)
		pr.Post("/api/v1/auth/verify-email", s.handleVerifyEmail)
		pr.Get("/api/v1/auth/sessions", s.handleListSessions)
		pr.Delete("/api/v1/auth/sessions/{sessionId}", s.handleRevokeSessionByID)

		pr.Get("/api/v1/api-keys", s.handleListAPIKeys)
		pr.Post("/api/v1/api-keys", s.handleCreateAPIKey)
		pr.Patch("/api/v1/api-keys/{keyId}", s.handleUpdateAPIKey)
		pr.Post("/api/v1/api-keys/{keyId}/rotate", s.handleRotateAPIKey)
		pr.Delete("/api/v1/api-keys/{keyId}", s.handleRevokeAPIKey)
	})
}

func (s *Service) handleSetupStatus(w http.ResponseWriter, r *http.Request) {
	ok, err := s.IsInitialized(r.Context())
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"initialized": ok})
}

func (s *Service) handleSetupInit(w http.ResponseWriter, r *http.Request) {
	var body struct {
		WorkspaceName string `json:"workspace_name"`
		WorkspaceSlug string `json:"workspace_slug"`
		CustomDomain  string `json:"custom_domain"`
		Email         string `json:"email"`
		Password      string `json:"password"`
		DisplayName   string `json:"display_name"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	res, err := s.SetupInit(r.Context(), SetupInitInput{
		WorkspaceName: body.WorkspaceName,
		WorkspaceSlug: body.WorkspaceSlug,
		CustomDomain:  body.CustomDomain,
		Email:         body.Email,
		Password:      body.Password,
		DisplayName:   body.DisplayName,
	})
	if err != nil {
		if errors.Is(err, ErrAlreadyInitialized) {
			httpx.WriteError(w, http.StatusConflict, "already_initialized", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	setSessionCookie(w, r, res.Token)
	httpx.WriteJSON(w, http.StatusCreated, res)
}

func (s *Service) handlePortalContext(w http.ResponseWriter, r *http.Request) {
	ws, ok := WorkspaceFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, http.StatusServiceUnavailable, "not_initialized", "system has not been initialized yet")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, ws)
}

func (s *Service) handleRegister(w http.ResponseWriter, r *http.Request) {
	ws, ok := WorkspaceFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, http.StatusServiceUnavailable, "not_initialized", "workspace not resolved")
		return
	}
	var body struct {
		AppID       string `json:"app_id"`
		Email       string `json:"email"`
		Password    string `json:"password"`
		DisplayName string `json:"display_name"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}

	appID := ws.SoloMuxAppID
	if body.AppID != "" {
		parsed, err := uuid.Parse(body.AppID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid app_id")
			return
		}
		appID = parsed
	}
	// A caller may only select an App that belongs to the resolved Workspace, otherwise
	// registration and login could create or authenticate a user across tenant boundaries.
	if inWorkspace, err := s.AppBelongsToWorkspace(r.Context(), ws.WorkspaceID, appID); err != nil || !inWorkspace {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "app_id is not part of this workspace")
		return
	}

	p, token, err := s.Register(r.Context(), ws.WorkspaceID, appID, body.Email, body.Password, body.DisplayName)
	if err != nil {
		if errors.Is(err, ErrAppDisabled) {
			httpx.WriteError(w, http.StatusForbidden, "app_disabled", err.Error())
			return
		}
		if errors.Is(err, ErrEmailExists) {
			httpx.WriteError(w, http.StatusConflict, "email_exists", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	setSessionCookie(w, r, token)
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"user": p, "token": token})
}

func (s *Service) handleLogin(w http.ResponseWriter, r *http.Request) {
	ws, ok := WorkspaceFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, http.StatusServiceUnavailable, "not_initialized", "workspace not resolved")
		return
	}
	var body struct {
		AppID    string `json:"app_id"`
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}

	appID := ws.SoloMuxAppID
	if body.AppID != "" {
		parsed, err := uuid.Parse(body.AppID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid app_id")
			return
		}
		appID = parsed
	}
	// A caller may only select an App that belongs to the resolved Workspace, otherwise
	// registration and login could create or authenticate a user across tenant boundaries.
	if inWorkspace, err := s.AppBelongsToWorkspace(r.Context(), ws.WorkspaceID, appID); err != nil || !inWorkspace {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "app_id is not part of this workspace")
		return
	}

	p, token, err := s.Login(r.Context(), ws.WorkspaceID, appID, body.Email, body.Password)
	if errors.Is(err, ErrLoginLimited) {
		httpx.WriteError(w, http.StatusTooManyRequests, "login_limited", err.Error())
		return
	}
	if err != nil {
		if errors.Is(err, ErrAppDisabled) {
			httpx.WriteError(w, http.StatusForbidden, "app_disabled", err.Error())
			return
		}
		if errors.Is(err, ErrInvalidCredentials) || errors.Is(err, ErrUserDisabled) {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	setSessionCookie(w, r, token)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"user": p, "token": token})
}

func (s *Service) handleLogout(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	if p.SessionID != uuid.Nil {
		_ = s.RevokeSession(r.Context(), p.SessionID)
	}
	clearSessionCookie(w, r)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleRequestEmailVerification(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	if err := s.RequestEmailVerification(r.Context(), p); err != nil {
		if errors.Is(err, ErrCodeRateLimited) {
			httpx.WriteError(w, http.StatusTooManyRequests, "rate_limited", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "verification_request_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleVerifyEmail(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	var body struct {
		Code string `json:"code"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.VerifyEmail(r.Context(), p, body.Code); err != nil {
		if errors.Is(err, ErrInvalidCode) {
			httpx.WriteError(w, http.StatusBadRequest, "invalid_code", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "verify_email_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleRequestPasswordReset(w http.ResponseWriter, r *http.Request) {
	ws, ok := WorkspaceFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, http.StatusServiceUnavailable, "not_initialized", "workspace not resolved")
		return
	}
	var body struct {
		AppID string `json:"app_id"`
		Email string `json:"email"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	appID := ws.SoloMuxAppID
	if body.AppID != "" {
		parsed, err := uuid.Parse(body.AppID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid app_id")
			return
		}
		appID = parsed
	}
	// A caller may only select an App that belongs to the resolved Workspace, otherwise
	// registration and login could create or authenticate a user across tenant boundaries.
	if inWorkspace, err := s.AppBelongsToWorkspace(r.Context(), ws.WorkspaceID, appID); err != nil || !inWorkspace {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "app_id is not part of this workspace")
		return
	}
	if err := s.RequestPasswordReset(r.Context(), ws.WorkspaceID, appID, body.Email); err != nil {
		if errors.Is(err, ErrAppDisabled) {
			httpx.WriteError(w, http.StatusForbidden, "app_disabled", err.Error())
			return
		}
		if errors.Is(err, ErrCodeRateLimited) {
			httpx.WriteError(w, http.StatusTooManyRequests, "rate_limited", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "reset_request_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleResetPassword(w http.ResponseWriter, r *http.Request) {
	ws, ok := WorkspaceFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, http.StatusServiceUnavailable, "not_initialized", "workspace not resolved")
		return
	}
	var body struct {
		AppID       string `json:"app_id"`
		Email       string `json:"email"`
		Code        string `json:"code"`
		NewPassword string `json:"new_password"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	appID := ws.SoloMuxAppID
	if body.AppID != "" {
		parsed, err := uuid.Parse(body.AppID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid app_id")
			return
		}
		appID = parsed
	}
	// A caller may only select an App that belongs to the resolved Workspace, otherwise
	// registration and login could create or authenticate a user across tenant boundaries.
	if inWorkspace, err := s.AppBelongsToWorkspace(r.Context(), ws.WorkspaceID, appID); err != nil || !inWorkspace {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "app_id is not part of this workspace")
		return
	}
	if err := s.ResetPassword(r.Context(), ws.WorkspaceID, appID, body.Email, body.Code, body.NewPassword); err != nil {
		if errors.Is(err, ErrAppDisabled) {
			httpx.WriteError(w, http.StatusForbidden, "app_disabled", err.Error())
			return
		}
		if errors.Is(err, ErrInvalidCode) {
			httpx.WriteError(w, http.StatusBadRequest, "invalid_code", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "reset_password_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleListSessions(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	items, err := s.ListUserSessions(r.Context(), p.UserID, p.SessionID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"sessions": items})
}

func (s *Service) handleRevokeSessionByID(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	sessID, err := uuid.Parse(chi.URLParam(r, "sessionId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid sessionId")
		return
	}
	if err := s.RevokeUserSession(r.Context(), p.UserID, sessID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.WriteError(w, http.StatusNotFound, "not_found", "session not found")
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "revoke_session_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleMe(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	ws, _ := WorkspaceFromContext(r.Context())
	memberships, err := s.ListUserMemberships(r.Context(), p.UserID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}

	activeRole := ""
	activePerms := []string{}
	if p.SystemRole == "owner" {
		activeRole = WorkspaceRoleOwner
		activePerms = WorkspaceRolePermissions(WorkspaceRoleOwner)
	} else {
		targetWS := ws.WorkspaceID
		if targetWS == uuid.Nil {
			targetWS = p.WorkspaceID
		}
		role, perms, ok, err := s.GetWorkspaceRole(r.Context(), p.UserID, targetWS)
		if err == nil && ok {
			activeRole = role
			if len(perms) > 0 {
				activePerms = perms
			} else {
				activePerms = WorkspaceRolePermissions(role)
			}
		} else if p.SystemRole == "admin" && p.WorkspaceID == targetWS {
			activeRole = WorkspaceRoleAdmin
			activePerms = append(activePerms, p.SystemPermissions...)
		}
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"user":                         p,
		"workspace":                    ws,
		"memberships":                  memberships,
		"active_workspace_role":        activeRole,
		"active_workspace_permissions": activePerms,
	})
}

func (s *Service) handleUpdateMe(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	var body struct {
		DisplayName string `json:"display_name"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.UpdateDisplayName(r.Context(), p.UserID, body.DisplayName); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "update_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "display_name": body.DisplayName})
}

func (s *Service) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	var body struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.ChangePassword(r.Context(), p.UserID, body.CurrentPassword, body.NewPassword); err != nil {
		if errors.Is(err, ErrInvalidCredentials) {
			httpx.WriteError(w, http.StatusUnauthorized, "invalid_password", "current password is incorrect")
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "change_password_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type apiKeyItem struct {
	ID                uuid.UUID  `json:"id"`
	Name              string     `json:"name"`
	KeyPrefix         string     `json:"key_prefix"`
	Scopes            []string   `json:"scopes"`
	AllowedModels     []string   `json:"allowed_models"`
	DailyLimitNanoUSD *int64     `json:"daily_limit_nano_usd,omitempty"`
	RPMLimit          *int       `json:"rpm_limit,omitempty"`
	ExpiresAt         *time.Time `json:"expires_at,omitempty"`
	IsActive          bool       `json:"is_active"`
	LastUsedAt        *time.Time `json:"last_used_at,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
}

func normalizeAllowedModels(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		key := strings.ToLower(v)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, v)
	}
	return out
}

func (s *Service) handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	rows, err := s.pool.Query(r.Context(), `
		SELECT id, name, key_prefix, scopes, allowed_models, daily_limit_nano_usd, rpm_limit, expires_at, is_active, last_used_at, created_at
		FROM api_keys
		WHERE workspace_id = $1 AND app_id = $2 AND user_id = $3 AND revoked_at IS NULL
		ORDER BY created_at DESC
	`, p.WorkspaceID, p.AppID, p.UserID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	defer rows.Close()

	keys := []apiKeyItem{}
	for rows.Next() {
		var k apiKeyItem
		if err := rows.Scan(&k.ID, &k.Name, &k.KeyPrefix, &k.Scopes, &k.AllowedModels, &k.DailyLimitNanoUSD, &k.RPMLimit, &k.ExpiresAt, &k.IsActive, &k.LastUsedAt, &k.CreatedAt); err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if k.AllowedModels == nil {
			k.AllowedModels = []string{}
		}
		if k.Scopes == nil {
			k.Scopes = []string{}
		}
		keys = append(keys, k)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"api_keys": keys})
}

func (s *Service) handleCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	var body struct {
		Name              string     `json:"name"`
		Scopes            []string   `json:"scopes"`
		AllowedModels     []string   `json:"allowed_models"`
		DailyLimitNanoUSD *int64     `json:"daily_limit_nano_usd"`
		RPMLimit          *int       `json:"rpm_limit"`
		ExpiresAt         *time.Time `json:"expires_at"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if body.DailyLimitNanoUSD != nil && *body.DailyLimitNanoUSD < 0 {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "daily_limit_nano_usd must be non-negative")
		return
	}
	if body.RPMLimit != nil && *body.RPMLimit <= 0 {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "rpm_limit must be positive")
		return
	}
	if body.ExpiresAt != nil && !body.ExpiresAt.After(time.Now()) {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "expires_at must be in the future")
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	if body.Name == "" {
		body.Name = "default-key"
	}
	if len(body.Scopes) == 0 {
		body.Scopes = []string{"gateway:invoke"}
	}
	allowedModels := normalizeAllowedModels(body.AllowedModels)

	secret, err := crypto.RandomHex(24)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	rawKey := "sk-solo-" + secret
	prefix := rawKey[:15] + "..."
	keyID := uuid.New()

	var createdAt time.Time
	err = s.pool.QueryRow(r.Context(), `
		INSERT INTO api_keys (id, workspace_id, app_id, user_id, name, key_prefix, key_hash, scopes, allowed_models, daily_limit_nano_usd, rpm_limit, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
		RETURNING created_at
	`, keyID, p.WorkspaceID, p.AppID, p.UserID, body.Name, prefix, crypto.HashToken(rawKey), body.Scopes, allowedModels, body.DailyLimitNanoUSD, body.RPMLimit, body.ExpiresAt).Scan(&createdAt)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"id":                   keyID,
		"name":                 body.Name,
		"key_prefix":           prefix,
		"key":                  rawKey,
		"scopes":               body.Scopes,
		"allowed_models":       allowedModels,
		"daily_limit_nano_usd": body.DailyLimitNanoUSD,
		"rpm_limit":            body.RPMLimit,
		"expires_at":           body.ExpiresAt,
		"is_active":            true,
		"created_at":           createdAt,
	})
}

func (s *Service) handleUpdateAPIKey(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	keyID, err := uuid.Parse(chi.URLParam(r, "keyId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid key id")
		return
	}
	var body struct {
		Name              *string    `json:"name"`
		Scopes            *[]string  `json:"scopes"`
		AllowedModels     *[]string  `json:"allowed_models"`
		DailyLimitNanoUSD *int64     `json:"daily_limit_nano_usd"`
		ClearDailyLimit   bool       `json:"clear_daily_limit"`
		RPMLimit          *int       `json:"rpm_limit"`
		ClearRPMLimit     bool       `json:"clear_rpm_limit"`
		ExpiresAt         *time.Time `json:"expires_at"`
		ClearExpiresAt    bool       `json:"clear_expires_at"`
		IsActive          *bool      `json:"is_active"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if body.DailyLimitNanoUSD != nil && *body.DailyLimitNanoUSD < 0 {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "daily_limit_nano_usd must be non-negative")
		return
	}
	if body.RPMLimit != nil && *body.RPMLimit <= 0 {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "rpm_limit must be positive")
		return
	}
	if body.ExpiresAt != nil && !body.ExpiresAt.After(time.Now()) {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "expires_at must be in the future")
		return
	}

	var cur apiKeyItem
	err = s.pool.QueryRow(r.Context(), `
		SELECT id, name, key_prefix, scopes, allowed_models, daily_limit_nano_usd, rpm_limit, expires_at, is_active, last_used_at, created_at
		FROM api_keys
		WHERE id = $1 AND workspace_id = $2 AND app_id = $3 AND user_id = $4 AND revoked_at IS NULL
	`, keyID, p.WorkspaceID, p.AppID, p.UserID).Scan(
		&cur.ID, &cur.Name, &cur.KeyPrefix, &cur.Scopes, &cur.AllowedModels,
		&cur.DailyLimitNanoUSD, &cur.RPMLimit, &cur.ExpiresAt, &cur.IsActive, &cur.LastUsedAt, &cur.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.WriteError(w, http.StatusNotFound, "not_found", "api key not found")
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}

	if body.Name != nil {
		trimmed := strings.TrimSpace(*body.Name)
		if trimmed == "" {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "name cannot be empty")
			return
		}
		cur.Name = trimmed
	}
	if body.Scopes != nil {
		if len(*body.Scopes) == 0 {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "scopes cannot be empty")
			return
		}
		cur.Scopes = *body.Scopes
	}
	if body.AllowedModels != nil {
		cur.AllowedModels = normalizeAllowedModels(*body.AllowedModels)
	} else if cur.AllowedModels == nil {
		cur.AllowedModels = []string{}
	}
	if body.ClearDailyLimit {
		cur.DailyLimitNanoUSD = nil
	} else if body.DailyLimitNanoUSD != nil {
		cur.DailyLimitNanoUSD = body.DailyLimitNanoUSD
	}
	if body.ClearRPMLimit {
		cur.RPMLimit = nil
	} else if body.RPMLimit != nil {
		cur.RPMLimit = body.RPMLimit
	}
	if body.ClearExpiresAt {
		cur.ExpiresAt = nil
	} else if body.ExpiresAt != nil {
		cur.ExpiresAt = body.ExpiresAt
	}
	if body.IsActive != nil {
		cur.IsActive = *body.IsActive
	}

	err = s.pool.QueryRow(r.Context(), `
		UPDATE api_keys
		SET name = $5,
		    scopes = $6,
		    allowed_models = $7,
		    daily_limit_nano_usd = $8,
		    rpm_limit = $9,
		    expires_at = $10,
		    is_active = $11
		WHERE id = $1 AND workspace_id = $2 AND app_id = $3 AND user_id = $4 AND revoked_at IS NULL
		RETURNING id, name, key_prefix, scopes, allowed_models, daily_limit_nano_usd, rpm_limit, expires_at, is_active, last_used_at, created_at
	`, keyID, p.WorkspaceID, p.AppID, p.UserID, cur.Name, cur.Scopes, cur.AllowedModels, cur.DailyLimitNanoUSD, cur.RPMLimit, cur.ExpiresAt, cur.IsActive).Scan(
		&cur.ID, &cur.Name, &cur.KeyPrefix, &cur.Scopes, &cur.AllowedModels,
		&cur.DailyLimitNanoUSD, &cur.RPMLimit, &cur.ExpiresAt, &cur.IsActive, &cur.LastUsedAt, &cur.CreatedAt,
	)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if cur.AllowedModels == nil {
		cur.AllowedModels = []string{}
	}
	httpx.WriteJSON(w, http.StatusOK, cur)
}

func (s *Service) handleRotateAPIKey(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	keyID, err := uuid.Parse(chi.URLParam(r, "keyId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid key id")
		return
	}

	secret, err := crypto.RandomHex(24)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	rawKey := "sk-solo-" + secret
	prefix := rawKey[:15] + "..."
	newID := uuid.New()

	var item apiKeyItem
	err = db.WithTx(r.Context(), s.pool, func(tx pgx.Tx) error {
		var (
			name          string
			scopes        []string
			allowedModels []string
			dailyLimit    *int64
			rpmLimit      *int
			expiresAt     *time.Time
		)
		err := tx.QueryRow(r.Context(), `
			SELECT name, scopes, allowed_models, daily_limit_nano_usd, rpm_limit, expires_at
			FROM api_keys
			WHERE id = $1 AND workspace_id = $2 AND app_id = $3 AND user_id = $4 AND revoked_at IS NULL
			FOR UPDATE
		`, keyID, p.WorkspaceID, p.AppID, p.UserID).Scan(
			&name, &scopes, &allowedModels, &dailyLimit, &rpmLimit, &expiresAt,
		)
		if err != nil {
			return err
		}
		if allowedModels == nil {
			allowedModels = []string{}
		}
		if _, err := tx.Exec(r.Context(), `
			UPDATE api_keys SET is_active = false, revoked_at = NOW() WHERE id = $1
		`, keyID); err != nil {
			return err
		}
		return tx.QueryRow(r.Context(), `
			INSERT INTO api_keys (id, workspace_id, app_id, user_id, name, key_prefix, key_hash, scopes, allowed_models, daily_limit_nano_usd, rpm_limit, expires_at, is_active)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,true)
			RETURNING id, name, key_prefix, scopes, allowed_models, daily_limit_nano_usd, rpm_limit, expires_at, is_active, last_used_at, created_at
		`, newID, p.WorkspaceID, p.AppID, p.UserID, name, prefix, crypto.HashToken(rawKey), scopes, allowedModels, dailyLimit, rpmLimit, expiresAt).Scan(
			&item.ID, &item.Name, &item.KeyPrefix, &item.Scopes, &item.AllowedModels,
			&item.DailyLimitNanoUSD, &item.RPMLimit, &item.ExpiresAt, &item.IsActive, &item.LastUsedAt, &item.CreatedAt,
		)
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.WriteError(w, http.StatusNotFound, "not_found", "api key not found")
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if item.AllowedModels == nil {
		item.AllowedModels = []string{}
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"id":                   item.ID,
		"replaced_key_id":      keyID,
		"name":                 item.Name,
		"key_prefix":           item.KeyPrefix,
		"key":                  rawKey,
		"scopes":               item.Scopes,
		"allowed_models":       item.AllowedModels,
		"daily_limit_nano_usd": item.DailyLimitNanoUSD,
		"rpm_limit":            item.RPMLimit,
		"expires_at":           item.ExpiresAt,
		"is_active":            item.IsActive,
		"created_at":           item.CreatedAt,
	})
}

func (s *Service) handleRevokeAPIKey(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	keyID, err := uuid.Parse(chi.URLParam(r, "keyId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid key id")
		return
	}
	tag, err := s.pool.Exec(r.Context(), `
		UPDATE api_keys SET is_active = false, revoked_at = NOW()
		WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL
	`, keyID, p.UserID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if tag.RowsAffected() == 0 {
		httpx.WriteError(w, http.StatusNotFound, "not_found", "api key not found")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}
