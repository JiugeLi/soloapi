package auth

import (
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/crypto"
	"github.com/JiugeLi/soloapi/internal/httpx"
)

// RegisterRoutes mounts setup, authentication, and API key endpoints onto router.
func (s *Service) RegisterRoutes(r chi.Router) {
	r.Get("/api/v1/setup/status", s.handleSetupStatus)
	r.Post("/api/v1/setup/init", s.handleSetupInit)
	r.Get("/api/v1/portal/context", s.handlePortalContext)

	r.Post("/api/v1/auth/register", s.handleRegister)
	r.Post("/api/v1/auth/login", s.handleLogin)

	r.Group(func(pr chi.Router) {
		pr.Use(s.RequireAuth)
		pr.Post("/api/v1/auth/logout", s.handleLogout)
		pr.Get("/api/v1/auth/me", s.handleMe)
		pr.Patch("/api/v1/auth/me", s.handleUpdateMe)
		pr.Post("/api/v1/auth/change-password", s.handleChangePassword)

		pr.Get("/api/v1/api-keys", s.handleListAPIKeys)
		pr.Post("/api/v1/api-keys", s.handleCreateAPIKey)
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

	p, token, err := s.Register(r.Context(), ws.WorkspaceID, appID, body.Email, body.Password, body.DisplayName)
	if err != nil {
		if errors.Is(err, ErrEmailExists) {
			httpx.WriteError(w, http.StatusConflict, "email_exists", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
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

	p, token, err := s.Login(r.Context(), ws.WorkspaceID, appID, body.Email, body.Password)
	if err != nil {
		if errors.Is(err, ErrInvalidCredentials) || errors.Is(err, ErrUserDisabled) {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"user": p, "token": token})
}

func (s *Service) handleLogout(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	if p.SessionID != uuid.Nil {
		_ = s.RevokeSession(r.Context(), p.SessionID)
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
	DailyLimitNanoUSD *int64     `json:"daily_limit_nano_usd,omitempty"`
	RPMLimit          *int       `json:"rpm_limit,omitempty"`
	IsActive          bool       `json:"is_active"`
	LastUsedAt        *time.Time `json:"last_used_at,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
}

func (s *Service) handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	rows, err := s.pool.Query(r.Context(), `
		SELECT id, name, key_prefix, scopes, daily_limit_nano_usd, rpm_limit, is_active, last_used_at, created_at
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
		if err := rows.Scan(&k.ID, &k.Name, &k.KeyPrefix, &k.Scopes, &k.DailyLimitNanoUSD, &k.RPMLimit, &k.IsActive, &k.LastUsedAt, &k.CreatedAt); err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		keys = append(keys, k)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"api_keys": keys})
}

func (s *Service) handleCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	var body struct {
		Name              string   `json:"name"`
		Scopes            []string `json:"scopes"`
		DailyLimitNanoUSD *int64   `json:"daily_limit_nano_usd"`
		RPMLimit          *int     `json:"rpm_limit"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if body.DailyLimitNanoUSD != nil && *body.DailyLimitNanoUSD < 0 {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "daily_limit_nano_usd must be non-negative")
		return
	}
	if body.Name == "" {
		body.Name = "default-key"
	}
	if len(body.Scopes) == 0 {
		body.Scopes = []string{"gateway:invoke"}
	}

	secret, err := crypto.RandomHex(24)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	rawKey := "sk-solo-" + secret
	prefix := rawKey[:15] + "..."
	keyID := uuid.New()

	_, err = s.pool.Exec(r.Context(), `
		INSERT INTO api_keys (id, workspace_id, app_id, user_id, name, key_prefix, key_hash, scopes, daily_limit_nano_usd, rpm_limit)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
	`, keyID, p.WorkspaceID, p.AppID, p.UserID, body.Name, prefix, crypto.HashToken(rawKey), body.Scopes, body.DailyLimitNanoUSD, body.RPMLimit)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"id":         keyID,
		"name":       body.Name,
		"key_prefix": prefix,
		"key":        rawKey,
		"scopes":     body.Scopes,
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
