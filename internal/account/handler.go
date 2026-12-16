package account

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/crypto"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/internal/httpx"
)

// Handler exposes Workspace, App, unified User, RBAC, and operational analytics APIs.
type Handler struct {
	pool *pgxpool.Pool
}

// NewHandler constructs an account Handler.
func NewHandler(pool *pgxpool.Pool) *Handler {
	return &Handler{pool: pool}
}

// RegisterRoutes mounts account & operations endpoints onto router.
func (h *Handler) RegisterRoutes(r chi.Router, authSvc *auth.Service) {
	r.Group(func(pr chi.Router) {
		pr.Use(authSvc.RequireAuth)

		// Workspaces (each workspace owns a built-in default SoloMux portal App)
		pr.Get("/api/v1/workspaces", h.handleListWorkspaces(authSvc))
		pr.With(auth.RequireSystemPermission("workspaces:manage")).Post("/api/v1/workspaces", h.handleCreateWorkspace)
		pr.Patch("/api/v1/workspaces/{workspaceId}", h.handleUpdateWorkspace(authSvc))

		// Workspace members & invitations
		pr.Get("/api/v1/workspaces/{workspaceId}/members", h.handleListMembers(authSvc))
		pr.Patch("/api/v1/workspaces/{workspaceId}/members/{userId}", h.handleUpdateMemberRole(authSvc))
		pr.Delete("/api/v1/workspaces/{workspaceId}/members/{userId}", h.handleRemoveMember(authSvc))
		pr.Post("/api/v1/workspaces/{workspaceId}/transfer-owner", h.handleTransferOwnership(authSvc))
		pr.Get("/api/v1/workspaces/{workspaceId}/invitations", h.handleListInvitations(authSvc))
		pr.Post("/api/v1/workspaces/{workspaceId}/invitations", h.handleCreateInvitation(authSvc))
		pr.Delete("/api/v1/workspaces/{workspaceId}/invitations/{invitationId}", h.handleRevokeInvitation(authSvc))
		pr.Post("/api/v1/workspace-invitations/accept", h.handleAcceptInvitation)

		// Apps inside a workspace (built-in SoloMux + custom Apps)
		pr.Get("/api/v1/workspaces/{workspaceId}/apps", h.handleListApps(authSvc))
		pr.Post("/api/v1/workspaces/{workspaceId}/apps", h.handleCreateApp(authSvc))
		pr.Patch("/api/v1/workspaces/{workspaceId}/apps/{appId}", h.handleUpdateApp(authSvc))
		pr.Post("/api/v1/workspaces/{workspaceId}/apps/{appId}/rotate-runtime-token", h.handleRotateAppRuntimeToken(authSvc))

		// Unified Users & Granular RBAC
		pr.Get("/api/v1/users", h.handleListUsers(authSvc))
		pr.With(auth.RequireOwner).Patch("/api/v1/users/{userId}/permissions", h.handleUpdateUserPermissions)
		pr.Patch("/api/v1/users/{userId}/status", h.handleUpdateUserStatus(authSvc))

		// Operations Analytics Overview (sliceable by workspace_id & app_id)
		pr.Get("/api/v1/analytics/overview", h.handleAnalyticsOverview(authSvc))
	})
}

type workspaceItem struct {
	ID            uuid.UUID       `json:"id"`
	Slug          string          `json:"slug"`
	Name          string          `json:"name"`
	IsDefault     bool            `json:"is_default"`
	CustomDomain  *string         `json:"custom_domain,omitempty"`
	SoloMuxConfig json.RawMessage `json:"solomux_config"`
	SoloMuxAppID  uuid.UUID       `json:"solomux_app_id"`
	CreatedAt     time.Time       `json:"created_at"`
}

func (h *Handler) handleListWorkspaces(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		allowedIDs, isGlobalOwner, err := authSvc.AllowedWorkspaces(r.Context(), p, auth.WorkspaceActionManage)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if !isGlobalOwner && len(allowedIDs) == 0 {
			httpx.WriteError(w, http.StatusForbidden, "forbidden", "missing required permission: workspaces:manage")
			return
		}

		var rows pgx.Rows
		if isGlobalOwner {
			rows, err = h.pool.Query(r.Context(), `
				SELECT w.id, w.slug, w.name, w.is_default, w.custom_domain, w.solomux_config, a.id, w.created_at
				FROM workspaces w
				JOIN apps a ON a.workspace_id = w.id AND a.is_default = true
				ORDER BY w.is_default DESC, w.created_at ASC
			`)
		} else {
			rows, err = h.pool.Query(r.Context(), `
				SELECT w.id, w.slug, w.name, w.is_default, w.custom_domain, w.solomux_config, a.id, w.created_at
				FROM workspaces w
				JOIN apps a ON a.workspace_id = w.id AND a.is_default = true
				WHERE w.id = ANY($1::uuid[])
				ORDER BY w.is_default DESC, w.created_at ASC
			`, allowedIDs)
		}
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		defer rows.Close()

		items := []workspaceItem{}
		for rows.Next() {
			var item workspaceItem
			if err := rows.Scan(&item.ID, &item.Slug, &item.Name, &item.IsDefault, &item.CustomDomain, &item.SoloMuxConfig, &item.SoloMuxAppID, &item.CreatedAt); err != nil {
				httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			items = append(items, item)
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"workspaces": items})
	}
}

func (h *Handler) handleCreateWorkspace(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var body struct {
		Slug          string         `json:"slug"`
		Name          string         `json:"name"`
		CustomDomain  string         `json:"custom_domain"`
		SoloMuxConfig map[string]any `json:"solomux_config"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	slug := strings.ToLower(strings.TrimSpace(body.Slug))
	name := strings.TrimSpace(body.Name)
	if slug == "" || name == "" {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "slug and name are required")
		return
	}
	var customDomain *string
	if d := strings.ToLower(strings.TrimSpace(body.CustomDomain)); d != "" {
		customDomain = &d
	}
	cfgBytes := []byte(`{"brand_name":"SoloMux"}`)
	if len(body.SoloMuxConfig) > 0 {
		if b, err := json.Marshal(body.SoloMuxConfig); err == nil {
			cfgBytes = b
		}
	}

	wsID := uuid.New()
	appID := uuid.New()
	err := db.WithTx(r.Context(), h.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(r.Context(), `
			INSERT INTO workspaces (id, slug, name, is_default, custom_domain, solomux_config)
			VALUES ($1, $2, $3, false, $4, $5)
		`, wsID, slug, name, customDomain, cfgBytes); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `
			INSERT INTO apps (id, workspace_id, slug, name, kind, is_default, status)
			VALUES ($1, $2, 'solomux', $3, 'solomux', true, 'active')
		`, appID, wsID, name+" SoloMux"); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `
			INSERT INTO workspace_members (workspace_id, user_id, role, permissions)
			VALUES ($1, $2, 'owner', $3)
		`, wsID, p.UserID, auth.WorkspaceRolePermissions(auth.WorkspaceRoleOwner)); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "create_workspace_failed", err.Error())
		return
	}

	httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"id":             wsID,
		"slug":           slug,
		"name":           name,
		"is_default":     false,
		"custom_domain":  customDomain,
		"solomux_app_id": appID,
	})
}

func (h *Handler) handleUpdateWorkspace(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		wsID, err := uuid.Parse(chi.URLParam(r, "workspaceId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspaceId")
			return
		}
		if exists, err := h.workspaceExists(r.Context(), wsID); err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		} else if !exists {
			httpx.WriteError(w, http.StatusNotFound, "not_found", "workspace not found")
			return
		}
		if _, ok := h.requireWorkspaceAccess(w, r, authSvc, wsID, auth.WorkspaceActionManage); !ok {
			return
		}

		var body struct {
			Name          *string        `json:"name"`
			CustomDomain  *string        `json:"custom_domain"`
			SoloMuxConfig map[string]any `json:"solomux_config"`
		}
		if err := httpx.DecodeJSON(w, r, &body); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}

		var cfgBytes []byte
		if body.SoloMuxConfig != nil {
			cfgBytes, err = json.Marshal(body.SoloMuxConfig)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid solomux_config")
				return
			}
		}

		tag, err := h.pool.Exec(r.Context(), `
			UPDATE workspaces
			SET
				name = COALESCE($2, name),
				custom_domain = COALESCE(NULLIF(LOWER(TRIM($3)), ''), custom_domain),
				solomux_config = CASE WHEN $4::jsonb IS NULL THEN solomux_config ELSE COALESCE(solomux_config, '{}'::jsonb) || $4::jsonb END,
				updated_at = NOW()
			WHERE id = $1
		`, wsID, body.Name, body.CustomDomain, cfgBytes)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "update_failed", err.Error())
			return
		}
		if tag.RowsAffected() == 0 {
			httpx.WriteError(w, http.StatusNotFound, "not_found", "workspace not found")
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

type appItem struct {
	ID          uuid.UUID       `json:"id"`
	WorkspaceID uuid.UUID       `json:"workspace_id"`
	Slug        string          `json:"slug"`
	Name        string          `json:"name"`
	Kind        string          `json:"kind"`
	IsDefault   bool            `json:"is_default"`
	Settings    json.RawMessage `json:"settings"`
	Status      string          `json:"status"`
	CreatedAt   time.Time       `json:"created_at"`
}

func (h *Handler) handleListApps(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		wsID, err := uuid.Parse(chi.URLParam(r, "workspaceId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspaceId")
			return
		}
		if exists, err := h.workspaceExists(r.Context(), wsID); err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		} else if !exists {
			httpx.WriteError(w, http.StatusNotFound, "not_found", "workspace not found")
			return
		}
		p, _ := auth.PrincipalFromContext(r.Context())
		allowed := false
		for _, perm := range []string{auth.WorkspaceActionManage, "deploy:manage", "users:manage", "billing:manage", "analytics:read", "providers:manage"} {
			ok, err := authSvc.CanAccessWorkspace(r.Context(), p, wsID, perm)
			if err != nil {
				httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			if ok {
				allowed = true
				break
			}
		}
		if !allowed {
			httpx.WriteError(w, http.StatusForbidden, "forbidden", "workspace permission denied")
			return
		}

		rows, err := h.pool.Query(r.Context(), `
			SELECT id, workspace_id, slug, name, kind, is_default, settings, status, created_at
			FROM apps WHERE workspace_id = $1
			ORDER BY is_default DESC, created_at ASC
		`, wsID)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		defer rows.Close()

		apps := []appItem{}
		for rows.Next() {
			var a appItem
			if err := rows.Scan(&a.ID, &a.WorkspaceID, &a.Slug, &a.Name, &a.Kind, &a.IsDefault, &a.Settings, &a.Status, &a.CreatedAt); err != nil {
				httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			apps = append(apps, a)
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"apps": apps})
	}
}

func (h *Handler) handleCreateApp(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		wsID, err := uuid.Parse(chi.URLParam(r, "workspaceId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspaceId")
			return
		}
		if exists, err := h.workspaceExists(r.Context(), wsID); err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		} else if !exists {
			httpx.WriteError(w, http.StatusNotFound, "not_found", "workspace not found")
			return
		}
		if _, ok := h.requireWorkspaceAccess(w, r, authSvc, wsID, auth.WorkspaceActionManage); !ok {
			return
		}

		var body struct {
			Slug     string         `json:"slug"`
			Name     string         `json:"name"`
			Settings map[string]any `json:"settings"`
		}
		if err := httpx.DecodeJSON(w, r, &body); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		slug := strings.ToLower(strings.TrimSpace(body.Slug))
		name := strings.TrimSpace(body.Name)
		if slug == "" || name == "" {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "slug and name are required")
			return
		}
		settingsBytes := []byte("{}")
		if len(body.Settings) > 0 {
			settingsBytes, _ = json.Marshal(body.Settings)
		}

		rawSuffix, err := crypto.RandomHex(24)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		rawToken := "rt-solo-" + rawSuffix
		appID := uuid.New()
		_, err = h.pool.Exec(r.Context(), `
			INSERT INTO apps (id, workspace_id, slug, name, kind, is_default, runtime_token_hash, settings, status)
			VALUES ($1, $2, $3, $4, 'app', false, $5, $6, 'active')
		`, appID, wsID, slug, name, crypto.HashToken(rawToken), settingsBytes)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "create_app_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusCreated, map[string]any{
			"id":            appID,
			"workspace_id":  wsID,
			"slug":          slug,
			"name":          name,
			"kind":          "app",
			"is_default":    false,
			"status":        "active",
			"runtime_token": rawToken,
		})
	}
}

func (h *Handler) handleUpdateApp(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		wsID, err := uuid.Parse(chi.URLParam(r, "workspaceId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspaceId")
			return
		}
		appID, err := uuid.Parse(chi.URLParam(r, "appId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid appId")
			return
		}
		if _, ok := h.requireWorkspaceAccess(w, r, authSvc, wsID, auth.WorkspaceActionManage); !ok {
			return
		}

		var body struct {
			Name     *string        `json:"name"`
			Settings map[string]any `json:"settings"`
			Status   *string        `json:"status"`
		}
		if err := httpx.DecodeJSON(w, r, &body); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}

		var isDefault bool
		if err := h.pool.QueryRow(r.Context(), `SELECT is_default FROM apps WHERE id = $1 AND workspace_id = $2`, appID, wsID).Scan(&isDefault); err != nil {
			if err == pgx.ErrNoRows {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "app not found")
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}

		var statusArg *string
		if body.Status != nil {
			st := strings.ToLower(strings.TrimSpace(*body.Status))
			if st != "active" && st != "disabled" {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "status must be active or disabled")
				return
			}
			if isDefault && st == "disabled" {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "cannot disable default SoloMux app")
				return
			}
			statusArg = &st
		}

		var settingsBytes []byte
		if body.Settings != nil {
			settingsBytes, err = json.Marshal(body.Settings)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid settings")
				return
			}
		}

		var item appItem
		err = h.pool.QueryRow(r.Context(), `
			UPDATE apps
			SET
				name = COALESCE(NULLIF(TRIM($3), ''), name),
				settings = CASE WHEN $4::jsonb IS NULL THEN settings ELSE COALESCE(settings, '{}'::jsonb) || $4::jsonb END,
				status = COALESCE($5, status),
				updated_at = NOW()
			WHERE id = $1 AND workspace_id = $2
			RETURNING id, workspace_id, slug, name, kind, is_default, settings, status, created_at
		`, appID, wsID, body.Name, settingsBytes, statusArg).Scan(
			&item.ID, &item.WorkspaceID, &item.Slug, &item.Name, &item.Kind,
			&item.IsDefault, &item.Settings, &item.Status, &item.CreatedAt,
		)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "update_app_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, item)
	}
}

func (h *Handler) handleRotateAppRuntimeToken(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		wsID, err := uuid.Parse(chi.URLParam(r, "workspaceId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspaceId")
			return
		}
		appID, err := uuid.Parse(chi.URLParam(r, "appId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid appId")
			return
		}
		if _, ok := h.requireWorkspaceAccess(w, r, authSvc, wsID, auth.WorkspaceActionManage); !ok {
			return
		}

		rawSuffix, err := crypto.RandomHex(24)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		rawToken := "rt-solo-" + rawSuffix
		tag, err := h.pool.Exec(r.Context(), `
			UPDATE apps
			SET runtime_token_hash = $3, updated_at = NOW()
			WHERE id = $1 AND workspace_id = $2
		`, appID, wsID, crypto.HashToken(rawToken))
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "rotate_runtime_token_failed", err.Error())
			return
		}
		if tag.RowsAffected() == 0 {
			httpx.WriteError(w, http.StatusNotFound, "not_found", "app not found")
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"app_id":        appID,
			"workspace_id":  wsID,
			"runtime_token": rawToken,
		})
	}
}

type userSummary struct {
	ID                uuid.UUID  `json:"id"`
	WorkspaceID       uuid.UUID  `json:"workspace_id"`
	AppID             uuid.UUID  `json:"app_id"`
	AppName           string     `json:"app_name"`
	Email             string     `json:"email"`
	DisplayName       string     `json:"display_name"`
	EmailVerifiedAt   *time.Time `json:"email_verified_at,omitempty"`
	Status            string     `json:"status"`
	SystemRole        string     `json:"system_role"`
	SystemPermissions []string   `json:"system_permissions"`
	BalanceNanoUSD    int64      `json:"balance_nano_usd"`
	CreatedAt         time.Time  `json:"created_at"`
}

func (h *Handler) handleListUsers(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		wsParam := strings.TrimSpace(r.URL.Query().Get("workspace_id"))
		appParam := strings.TrimSpace(r.URL.Query().Get("app_id"))

		var (
			allowedIDs    []uuid.UUID
			isGlobalOwner bool
			err           error
		)
		if wsParam != "" {
			id, err := uuid.Parse(wsParam)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
				return
			}
			if _, ok := h.requireWorkspaceAccess(w, r, authSvc, id, "users:manage"); !ok {
				return
			}
			allowedIDs = []uuid.UUID{id}
		} else {
			allowedIDs, isGlobalOwner, err = authSvc.AllowedWorkspaces(r.Context(), p, "users:manage")
			if err != nil {
				httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			if !isGlobalOwner && len(allowedIDs) == 0 {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", "missing required permission: users:manage")
				return
			}
		}

		var appFilter *uuid.UUID
		if appParam != "" {
			id, err := uuid.Parse(appParam)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid app_id")
				return
			}
			appFilter = &id
		}

		var allowedArg any
		if !isGlobalOwner || wsParam != "" {
			allowedArg = allowedIDs
		}

		rows, err := h.pool.Query(r.Context(), `
			SELECT u.id, u.workspace_id, u.app_id, a.name, u.email, u.display_name, u.email_verified_at, u.status,
				u.system_role, u.system_permissions, COALESCE(w.balance_nano_usd, 0), u.created_at
			FROM users u
			JOIN apps a ON a.id = u.app_id
			LEFT JOIN wallets w ON w.workspace_id = u.workspace_id AND w.app_id = u.app_id AND w.user_id = u.id
			WHERE ($1::uuid[] IS NULL OR u.workspace_id = ANY($1))
			  AND ($2::uuid IS NULL OR u.app_id = $2)
			ORDER BY u.created_at DESC
			LIMIT 200
		`, allowedArg, appFilter)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		defer rows.Close()

		users := []userSummary{}
		for rows.Next() {
			var u userSummary
			if err := rows.Scan(&u.ID, &u.WorkspaceID, &u.AppID, &u.AppName, &u.Email, &u.DisplayName, &u.EmailVerifiedAt, &u.Status, &u.SystemRole, &u.SystemPermissions, &u.BalanceNanoUSD, &u.CreatedAt); err != nil {
				httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			users = append(users, u)
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"users": users})
	}
}

func (h *Handler) handleUpdateUserPermissions(w http.ResponseWriter, r *http.Request) {
	targetID, err := uuid.Parse(chi.URLParam(r, "userId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid userId")
		return
	}
	var body struct {
		SystemRole        string   `json:"system_role"`
		SystemPermissions []string `json:"system_permissions"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if body.SystemRole != "admin" && body.SystemRole != "user" {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "system_role must be 'admin' or 'user'")
		return
	}
	for _, perm := range body.SystemPermissions {
		if !slices.Contains(auth.ValidSystemPermissions, perm) {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "unknown permission: "+perm)
			return
		}
	}
	if body.SystemRole == "user" {
		body.SystemPermissions = []string{}
	}

	tag, err := h.pool.Exec(r.Context(), `
		UPDATE users
		SET system_role = $2, system_permissions = $3, updated_at = NOW()
		WHERE id = $1 AND system_role <> 'owner'
	`, targetID, body.SystemRole, body.SystemPermissions)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if tag.RowsAffected() == 0 {
		httpx.WriteError(w, http.StatusNotFound, "not_found", "user not found or cannot demote owner")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"user_id":            targetID,
		"system_role":        body.SystemRole,
		"system_permissions": body.SystemPermissions,
	})
}

func (h *Handler) handleUpdateUserStatus(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _ := auth.PrincipalFromContext(r.Context())
		targetID, err := uuid.Parse(chi.URLParam(r, "userId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid userId")
			return
		}
		var body struct {
			Status string `json:"status"`
		}
		if err := httpx.DecodeJSON(w, r, &body); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		nextStatus := strings.ToLower(strings.TrimSpace(body.Status))
		if nextStatus != "active" && nextStatus != "disabled" {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "status must be 'active' or 'disabled'")
			return
		}

		var (
			targetWS   uuid.UUID
			systemRole string
		)
		err = h.pool.QueryRow(r.Context(), `SELECT workspace_id, system_role FROM users WHERE id = $1`, targetID).Scan(&targetWS, &systemRole)
		if err != nil {
			if err == pgx.ErrNoRows {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "user not found")
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if _, ok := h.requireWorkspaceAccess(w, r, authSvc, targetWS, "users:manage"); !ok {
			return
		}
		if nextStatus == "disabled" && (systemRole == "owner" || actor.UserID == targetID) {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "cannot disable workspace owner or yourself")
			return
		}

		if err := db.WithTx(r.Context(), h.pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(r.Context(), `UPDATE users SET status = $2, updated_at = NOW() WHERE id = $1`, targetID, nextStatus); err != nil {
				return err
			}
			if nextStatus == "disabled" {
				if _, err := tx.Exec(r.Context(), `UPDATE auth_sessions SET revoked_at = NOW() WHERE user_id = $1 AND revoked_at IS NULL`, targetID); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "update_status_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"user_id": targetID, "status": nextStatus})
	}
}

func (h *Handler) handleAnalyticsOverview(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		wsParam := strings.TrimSpace(r.URL.Query().Get("workspace_id"))
		appParam := strings.TrimSpace(r.URL.Query().Get("app_id"))

		var (
			allowedIDs    []uuid.UUID
			isGlobalOwner bool
			err           error
		)
		if wsParam != "" {
			id, err := uuid.Parse(wsParam)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
				return
			}
			if _, ok := h.requireWorkspaceAccess(w, r, authSvc, id, "analytics:read"); !ok {
				return
			}
			allowedIDs = []uuid.UUID{id}
		} else {
			allowedIDs, isGlobalOwner, err = authSvc.AllowedWorkspaces(r.Context(), p, "analytics:read")
			if err != nil {
				httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			if !isGlobalOwner && len(allowedIDs) == 0 {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", "missing required permission: analytics:read")
				return
			}
		}

		var appFilter *uuid.UUID
		if appParam != "" {
			id, err := uuid.Parse(appParam)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid app_id")
				return
			}
			appFilter = &id
		}

		var allowedArg any
		if !isGlobalOwner || wsParam != "" {
			allowedArg = allowedIDs
		}

		type currencyRevenue struct {
			Currency          string `json:"currency"`
			PaidOrders        int64  `json:"paid_orders"`
			RefundCount       int64  `json:"refund_count"`
			GrossPaymentMinor int64  `json:"gross_payment_minor"`
			RefundedMinor     int64  `json:"refunded_minor"`
			NetRevenueMinor   int64  `json:"net_revenue_minor"`
		}

		var overview struct {
			TotalUsers              int64             `json:"total_users"`
			TotalBalanceNano        int64             `json:"total_balance_nano_usd"`
			PaidOrders              int64             `json:"paid_orders"`
			RevenueMinor            int64             `json:"revenue_minor"`
			CurrencyRevenues        []currencyRevenue `json:"currency_revenues"`
			TotalRequests           int64             `json:"total_requests"`
			TotalChargeNano         int64             `json:"total_charge_nano_usd"`
			TotalUndercollectedNano int64             `json:"total_undercollected_nano_usd"`
			TotalCostNano           int64             `json:"total_cost_nano_usd"`
			UnknownCostRequests     int64             `json:"unknown_cost_requests"`
			CostComplete            bool              `json:"cost_complete"`
			TotalProfitNano         int64             `json:"total_profit_nano_usd"`
			LedgerSettledNano       int64             `json:"ledger_settled_nano_usd"`
			Formulas                map[string]string `json:"formulas"`
		}

		err = h.pool.QueryRow(r.Context(), `
			SELECT
				(SELECT COUNT(*) FROM users WHERE ($1::uuid[] IS NULL OR workspace_id = ANY($1)) AND ($2::uuid IS NULL OR app_id = $2)),
				(SELECT COALESCE(SUM(balance_nano_usd), 0) FROM wallets WHERE ($1::uuid[] IS NULL OR workspace_id = ANY($1)) AND ($2::uuid IS NULL OR app_id = $2)),
				(SELECT COUNT(*) FROM recharge_orders WHERE status IN ('paid', 'refunded') AND ($1::uuid[] IS NULL OR workspace_id = ANY($1)) AND ($2::uuid IS NULL OR app_id = $2)),
				(SELECT COUNT(*) FROM request_logs WHERE ($1::uuid[] IS NULL OR workspace_id = ANY($1)) AND ($2::uuid IS NULL OR app_id = $2)),
				(SELECT COALESCE(SUM(charge_nano_usd), 0) FROM request_logs WHERE ($1::uuid[] IS NULL OR workspace_id = ANY($1)) AND ($2::uuid IS NULL OR app_id = $2)),
				(SELECT COALESCE(SUM(undercollected_nano_usd), 0) FROM request_logs WHERE ($1::uuid[] IS NULL OR workspace_id = ANY($1)) AND ($2::uuid IS NULL OR app_id = $2)),
				(SELECT COALESCE(SUM(cost_nano_usd), 0) FROM request_logs WHERE ($1::uuid[] IS NULL OR workspace_id = ANY($1)) AND ($2::uuid IS NULL OR app_id = $2)),
				(SELECT COUNT(*) FROM request_logs WHERE NOT cost_known AND ($1::uuid[] IS NULL OR workspace_id = ANY($1)) AND ($2::uuid IS NULL OR app_id = $2)),
				(SELECT COALESCE(SUM(profit_nano_usd), 0) FROM request_logs WHERE ($1::uuid[] IS NULL OR workspace_id = ANY($1)) AND ($2::uuid IS NULL OR app_id = $2)),
				(SELECT COALESCE(SUM(-amount_nano_usd), 0) FROM ledger_entries WHERE entry_type = 'settle' AND ($1::uuid[] IS NULL OR workspace_id = ANY($1)) AND ($2::uuid IS NULL OR app_id = $2))
		`, allowedArg, appFilter).Scan(
			&overview.TotalUsers,
			&overview.TotalBalanceNano,
			&overview.PaidOrders,
			&overview.TotalRequests,
			&overview.TotalChargeNano,
			&overview.TotalUndercollectedNano,
			&overview.TotalCostNano,
			&overview.UnknownCostRequests,
			&overview.TotalProfitNano,
			&overview.LedgerSettledNano,
		)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		overview.CostComplete = overview.UnknownCostRequests == 0

		cRows, err := h.pool.Query(r.Context(), `
			WITH order_agg AS (
				SELECT
					UPPER(COALESCE(NULLIF(currency, ''), 'USD')) AS currency,
					COUNT(*) AS paid_orders,
					COALESCE(SUM(price_minor), 0) AS gross_payment_minor,
					COALESCE(SUM(refunded_minor), 0) AS refunded_minor,
					COALESCE(SUM(price_minor - refunded_minor), 0) AS net_revenue_minor
				FROM recharge_orders
				WHERE status IN ('paid', 'refunded')
				  AND ($1::uuid[] IS NULL OR workspace_id = ANY($1))
				  AND ($2::uuid IS NULL OR app_id = $2)
				GROUP BY 1
			),
			refund_agg AS (
				SELECT
					UPPER(COALESCE(NULLIF(currency, ''), 'USD')) AS currency,
					COUNT(*) AS refund_count
				FROM payment_refunds
				WHERE status = 'confirmed'
				  AND ($1::uuid[] IS NULL OR workspace_id = ANY($1))
				  AND ($2::uuid IS NULL OR app_id = $2)
				GROUP BY 1
			)
			SELECT
				o.currency,
				o.paid_orders,
				COALESCE(rf.refund_count, 0),
				o.gross_payment_minor,
				o.refunded_minor,
				o.net_revenue_minor
			FROM order_agg o
			LEFT JOIN refund_agg rf ON rf.currency = o.currency
			ORDER BY o.currency ASC
		`, allowedArg, appFilter)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		defer cRows.Close()

		overview.CurrencyRevenues = []currencyRevenue{}
		for cRows.Next() {
			var cr currencyRevenue
			if err := cRows.Scan(
				&cr.Currency,
				&cr.PaidOrders,
				&cr.RefundCount,
				&cr.GrossPaymentMinor,
				&cr.RefundedMinor,
				&cr.NetRevenueMinor,
			); err != nil {
				httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			overview.CurrencyRevenues = append(overview.CurrencyRevenues, cr)
		}
		if err := cRows.Err(); err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if len(overview.CurrencyRevenues) == 1 {
			overview.RevenueMinor = overview.CurrencyRevenues[0].NetRevenueMinor
		}
		overview.Formulas = map[string]string{
			"net_revenue_minor":     "gross_payment_minor - refunded_minor per currency (revenue_minor is 0 when multiple currencies exist)",
			"total_profit_nano_usd": "total_charge_nano_usd - total_cost_nano_usd; cost is a lower bound when unknown_cost_requests > 0 (procurement price not configured)",
			"usage_reconciliation":  "total_charge_nano_usd (request_logs) reconciled against ledger_settled_nano_usd (ledger_entries WHERE entry_type = 'settle')",
		}
		httpx.WriteJSON(w, http.StatusOK, overview)
	}
}
