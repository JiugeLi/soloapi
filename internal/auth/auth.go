package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JiugeLi/soloapi/internal/crypto"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/internal/httpx"
)

const sessionTTL = 30 * 24 * time.Hour

// ValidSystemPermissions lists all delegatable system-level admin permissions.
var ValidSystemPermissions = []string{
	"workspaces:manage",
	"users:manage",
	"providers:manage",
	"billing:manage",
	"deploy:manage",
	"analytics:read",
}

var (
	ErrLoginLimited       = errors.New("too many login attempts, try again later")
	ErrAlreadyInitialized = errors.New("system is already initialized")
	ErrInvalidCredentials = errors.New("invalid email or password")
	ErrEmailExists        = errors.New("email already registered in this app")
	ErrUserDisabled       = errors.New("user account is disabled")
	ErrAppDisabled        = errors.New("app is disabled")
)

// WorkspaceContext represents the workspace + default SoloMux app resolved from the request Host.
type WorkspaceContext struct {
	WorkspaceID   uuid.UUID       `json:"workspace_id"`
	Slug          string          `json:"slug"`
	Name          string          `json:"name"`
	IsDefault     bool            `json:"is_default"`
	CustomDomain  *string         `json:"custom_domain,omitempty"`
	SoloMuxConfig json.RawMessage `json:"solomux_config"`
	SoloMuxAppID  uuid.UUID       `json:"solomux_app_id"`
}

// Principal represents the authenticated unified user from session or API key.
type Principal struct {
	UserID            uuid.UUID  `json:"user_id"`
	WorkspaceID       uuid.UUID  `json:"workspace_id"`
	AppID             uuid.UUID  `json:"app_id"`
	Email             string     `json:"email"`
	DisplayName       string     `json:"display_name"`
	EmailVerifiedAt   *time.Time `json:"email_verified_at,omitempty"`
	SystemRole        string     `json:"system_role"`
	SystemPermissions []string   `json:"system_permissions"`
	SessionID         uuid.UUID  `json:"session_id,omitempty"`
	APIKeyID          uuid.UUID  `json:"api_key_id,omitempty"`
	Scopes            []string   `json:"scopes,omitempty"`
	AllowedModels     []string   `json:"allowed_models,omitempty"`
	DailyLimitNanoUSD *int64     `json:"daily_limit_nano_usd,omitempty"`
	RPMLimit          *int       `json:"rpm_limit,omitempty"`
}

// AllowsModel reports whether the API key permits invoking slug (empty allowed_models means unrestricted).
func (p Principal) AllowsModel(slug string) bool {
	if len(p.AllowedModels) == 0 {
		return true
	}
	target := strings.ToLower(strings.TrimSpace(slug))
	if target == "" {
		return false
	}
	for _, pat := range p.AllowedModels {
		pat = strings.ToLower(strings.TrimSpace(pat))
		if pat == "" {
			continue
		}
		if pat == "*" || pat == target {
			return true
		}
		if strings.HasSuffix(pat, "*") && strings.HasPrefix(target, strings.TrimSuffix(pat, "*")) {
			return true
		}
	}
	return false
}

// HasSystemPermission returns true if the principal is owner or holds perm as admin.
func (p Principal) HasSystemPermission(perm string) bool {
	if p.SystemRole == "owner" {
		return true
	}
	if p.SystemRole != "admin" {
		return false
	}
	return slices.Contains(p.SystemPermissions, perm)
}

type ctxKey string

const (
	ctxSelectedKey  ctxKey = "soloapi_selected_workspace"
	ctxWorkspaceKey ctxKey = "soloapi_workspace"
	ctxPrincipalKey ctxKey = "soloapi_principal"
)

// WorkspaceFromContext extracts the resolved WorkspaceContext from the request context.
func WorkspaceFromContext(ctx context.Context) (WorkspaceContext, bool) {
	v, ok := ctx.Value(ctxWorkspaceKey).(WorkspaceContext)
	return v, ok
}

// PrincipalFromContext extracts the authenticated Principal from the request context.
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	v, ok := ctx.Value(ctxPrincipalKey).(Principal)
	return v, ok
}

// Service handles bootstrap, host resolution, authentication, sessions, RBAC, and API keys.
type Service struct {
	pool   *pgxpool.Pool
	mailer Mailer
	// devWorkspaceHeader enables X-SoloAPI-Workspace-Slug host override. It exists for
	// local development and tests: in production a Workspace must resolve from Host or
	// custom_domain, otherwise an anonymous client can address another tenant.
	devWorkspaceHeader bool
}

// NewService constructs an auth Service. The development Workspace header is enabled
// until SetDevWorkspaceHeaderEnabled(false) is called.
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool, mailer: NoopMailer{}, devWorkspaceHeader: true}
}

// SetDevWorkspaceHeaderEnabled controls whether X-SoloAPI-Workspace-Slug may override
// Host-based Workspace resolution. Call it with false for production deployments.
func (s *Service) SetDevWorkspaceHeaderEnabled(enabled bool) {
	s.devWorkspaceHeader = enabled
}

// SetMailer configures the transactional mailer used for verification and password recovery codes.
func (s *Service) SetMailer(m Mailer) {
	if m != nil {
		s.mailer = m
	}
}

// IsInitialized returns true if at least one user exists in the database.
func (s *Service) IsInitialized(ctx context.Context) (bool, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users LIMIT 1)`).Scan(&exists); err != nil {
		return false, fmt.Errorf("check initialized: %w", err)
	}
	return exists, nil
}

// SetupInitInput configures the initial owner, default workspace, and built-in SoloMux app.
type SetupInitInput struct {
	WorkspaceName string
	WorkspaceSlug string
	CustomDomain  string
	Email         string
	Password      string
	DisplayName   string
}

// SetupInitResult returns the created IDs and initial session bearer token.
type SetupInitResult struct {
	WorkspaceID uuid.UUID `json:"workspace_id"`
	AppID       uuid.UUID `json:"app_id"`
	UserID      uuid.UUID `json:"user_id"`
	Token       string    `json:"token"`
}

// SetupInit atomically bootstraps the default workspace, SoloMux app, and owner user.
func (s *Service) SetupInit(ctx context.Context, in SetupInitInput) (SetupInitResult, error) {
	email := strings.ToLower(strings.TrimSpace(in.Email))
	if email == "" || len(in.Password) < 8 {
		return SetupInitResult{}, errors.New("valid email and password (>= 8 chars) are required")
	}
	wsName := strings.TrimSpace(in.WorkspaceName)
	if wsName == "" {
		wsName = "Default Workspace"
	}
	wsSlug := strings.ToLower(strings.TrimSpace(in.WorkspaceSlug))
	if wsSlug == "" {
		wsSlug = "default"
	}
	displayName := strings.TrimSpace(in.DisplayName)
	if displayName == "" {
		displayName = "Owner"
	}

	pwHash, err := crypto.HashPassword(in.Password)
	if err != nil {
		return SetupInitResult{}, err
	}
	rawToken, err := crypto.RandomHex(32)
	if err != nil {
		return SetupInitResult{}, err
	}

	var customDomain *string
	if d := normalizeHost(in.CustomDomain); d != "" {
		customDomain = &d
	}

	var res SetupInitResult
	err = db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		// Serialize concurrent bootstrap attempts via advisory transaction lock.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(730101)`); err != nil {
			return fmt.Errorf("acquire bootstrap lock: %w", err)
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users LIMIT 1)`).Scan(&exists); err != nil {
			return fmt.Errorf("check users: %w", err)
		}
		if exists {
			return ErrAlreadyInitialized
		}

		wsID := uuid.New()
		appID := uuid.New()
		userID := uuid.New()

		if _, err := tx.Exec(ctx, `
			INSERT INTO workspaces (id, slug, name, is_default, custom_domain, solomux_config)
			VALUES ($1, $2, $3, true, $4, $5)
		`, wsID, wsSlug, wsName, customDomain, []byte(`{"brand_name":"SoloMux"}`)); err != nil {
			return fmt.Errorf("insert default workspace: %w", err)
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO apps (id, workspace_id, slug, name, kind, is_default, status)
			VALUES ($1, $2, 'solomux', 'SoloMux', 'solomux', true, 'active')
		`, appID, wsID); err != nil {
			return fmt.Errorf("insert default solomux app: %w", err)
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO users (id, workspace_id, app_id, email, password_hash, display_name, status, system_role, system_permissions)
			VALUES ($1, $2, $3, $4, $5, $6, 'active', 'owner', $7)
		`, userID, wsID, appID, email, pwHash, displayName, ValidSystemPermissions); err != nil {
			return fmt.Errorf("insert owner user: %w", err)
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO workspace_members (workspace_id, user_id, role, permissions)
			VALUES ($1, $2, 'owner', $3)
		`, wsID, userID, ValidSystemPermissions); err != nil {
			return fmt.Errorf("insert workspace member: %w", err)
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO wallets (id, workspace_id, app_id, user_id)
			VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING
		`, uuid.New(), wsID, appID, userID); err != nil {
			return fmt.Errorf("insert owner wallet: %w", err)
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO auth_sessions (id, token_hash, user_id, workspace_id, app_id, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6)
		`, uuid.New(), crypto.HashToken(rawToken), userID, wsID, appID, time.Now().UTC().Add(sessionTTL)); err != nil {
			return fmt.Errorf("insert session: %w", err)
		}

		res = SetupInitResult{
			WorkspaceID: wsID,
			AppID:       appID,
			UserID:      userID,
			Token:       rawToken,
		}
		return nil
	})
	return res, err
}

// ResolveWorkspace resolves the active workspace by Host (custom_domain) or dev slug header,
// falling back to the single default workspace (is_default = true).
func (s *Service) ResolveWorkspace(ctx context.Context, hostHeader, slugHeader string) (WorkspaceContext, error) {
	host := normalizeHost(hostHeader)
	slug := strings.ToLower(strings.TrimSpace(slugHeader))

	var ws WorkspaceContext
	var err error
	if slug != "" {
		err = s.pool.QueryRow(ctx, `
			SELECT w.id, w.slug, w.name, w.is_default, w.custom_domain, w.solomux_config, a.id
			FROM workspaces w
			JOIN apps a ON a.workspace_id = w.id AND a.is_default = true
			WHERE w.slug = $1
		`, slug).Scan(&ws.WorkspaceID, &ws.Slug, &ws.Name, &ws.IsDefault, &ws.CustomDomain, &ws.SoloMuxConfig, &ws.SoloMuxAppID)
	} else if host != "" {
		err = s.pool.QueryRow(ctx, `
			SELECT w.id, w.slug, w.name, w.is_default, w.custom_domain, w.solomux_config, a.id
			FROM workspaces w
			JOIN apps a ON a.workspace_id = w.id AND a.is_default = true
			WHERE w.custom_domain = $1
		`, host).Scan(&ws.WorkspaceID, &ws.Slug, &ws.Name, &ws.IsDefault, &ws.CustomDomain, &ws.SoloMuxConfig, &ws.SoloMuxAppID)
	} else {
		err = pgx.ErrNoRows
	}

	if errors.Is(err, pgx.ErrNoRows) {
		err = s.pool.QueryRow(ctx, `
			SELECT w.id, w.slug, w.name, w.is_default, w.custom_domain, w.solomux_config, a.id
			FROM workspaces w
			JOIN apps a ON a.workspace_id = w.id AND a.is_default = true
			WHERE w.is_default = true
		`).Scan(&ws.WorkspaceID, &ws.Slug, &ws.Name, &ws.IsDefault, &ws.CustomDomain, &ws.SoloMuxConfig, &ws.SoloMuxAppID)
	}
	if err != nil {
		return WorkspaceContext{}, err
	}
	return ws, nil
}

// AppBelongsToWorkspace reports whether appID exists inside workspaceID. Public
// registration and login accept an App selector from the request body, so the pair
// must be verified before a Principal is created from it.
func (s *Service) AppBelongsToWorkspace(ctx context.Context, workspaceID, appID uuid.UUID) (bool, error) {
	var ok bool
	if err := s.pool.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM apps WHERE id = $1 AND workspace_id = $2)
	`, appID, workspaceID).Scan(&ok); err != nil {
		return false, fmt.Errorf("check app workspace: %w", err)
	}
	return ok, nil
}

// checkAppActive requires the App to exist in the Workspace and be active.
// Disabling an App must block new portal sessions and sign-ups, not only API-key
// and runtime-token traffic.
func (s *Service) checkAppActive(ctx context.Context, workspaceID, appID uuid.UUID) error {
	var status string
	err := s.pool.QueryRow(ctx, `
		SELECT status FROM apps WHERE id = $1 AND workspace_id = $2
	`, appID, workspaceID).Scan(&status)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("app not found: %w", pgx.ErrNoRows)
		}
		return fmt.Errorf("check app status: %w", err)
	}
	if status != "active" {
		return ErrAppDisabled
	}
	return nil
}

// Register creates a unified product user inside the given workspace + app (defaults to SoloMux app).
func (s *Service) Register(ctx context.Context, workspaceID, appID uuid.UUID, email, password, displayName string) (Principal, string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || len(password) < 8 {
		return Principal{}, "", errors.New("valid email and password (>= 8 chars) are required")
	}
	if err := s.checkAppActive(ctx, workspaceID, appID); err != nil {
		return Principal{}, "", err
	}
	if displayName = strings.TrimSpace(displayName); displayName == "" {
		displayName = strings.Split(email, "@")[0]
	}
	pwHash, err := crypto.HashPassword(password)
	if err != nil {
		return Principal{}, "", err
	}
	rawToken, err := crypto.RandomHex(32)
	if err != nil {
		return Principal{}, "", err
	}

	var p Principal
	err = db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM users WHERE workspace_id = $1 AND app_id = $2 AND email = $3)
		`, workspaceID, appID, email).Scan(&exists); err != nil {
			return fmt.Errorf("check duplicate email: %w", err)
		}
		if exists {
			return ErrEmailExists
		}

		userID := uuid.New()
		sessionID := uuid.New()
		if _, err := tx.Exec(ctx, `
			INSERT INTO users (id, workspace_id, app_id, email, password_hash, display_name, status, system_role, system_permissions)
			VALUES ($1, $2, $3, $4, $5, $6, 'active', 'user', '{}'::text[])
		`, userID, workspaceID, appID, email, pwHash, displayName); err != nil {
			return fmt.Errorf("insert user: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO wallets (id, workspace_id, app_id, user_id)
			VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING
		`, uuid.New(), workspaceID, appID, userID); err != nil {
			return fmt.Errorf("insert wallet: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO auth_sessions (id, token_hash, user_id, workspace_id, app_id, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6)
		`, sessionID, crypto.HashToken(rawToken), userID, workspaceID, appID, time.Now().UTC().Add(sessionTTL)); err != nil {
			return fmt.Errorf("insert session: %w", err)
		}

		p = Principal{
			UserID:            userID,
			WorkspaceID:       workspaceID,
			AppID:             appID,
			Email:             email,
			DisplayName:       displayName,
			SystemRole:        "user",
			SystemPermissions: []string{},
			SessionID:         sessionID,
		}
		return nil
	})
	return p, rawToken, err
}

// Login authenticates a user inside workspace+app and issues a session bearer token.
func (s *Service) Login(ctx context.Context, workspaceID, appID uuid.UUID, email, password string) (Principal, string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	// Reserve before password verification so concurrent callers share the same cap.
	key := crypto.HashToken(email)
	var window time.Time
	err := s.pool.QueryRow(ctx, `
		INSERT INTO login_attempts AS a (workspace_id, app_id, email_hash, attempts, expires_at)
		VALUES ($1, $2, $3, 1, now() + interval '15 minutes')
		ON CONFLICT (workspace_id, app_id, email_hash) DO UPDATE SET
			attempts = CASE WHEN a.expires_at <= now() THEN 1 ELSE a.attempts + 1 END,
			expires_at = CASE WHEN a.expires_at <= now() THEN excluded.expires_at ELSE a.expires_at END
		WHERE a.expires_at <= now() OR a.attempts < 5
		RETURNING expires_at
	`, workspaceID, appID, key).Scan(&window)
	if errors.Is(err, pgx.ErrNoRows) {
		return Principal{}, "", ErrLoginLimited
	}
	if err != nil {
		return Principal{}, "", fmt.Errorf("reserve login attempt: %w", err)
	}
	// Bound cleanup work even after a long idle period.
	_, _ = s.pool.Exec(ctx, `DELETE FROM login_attempts WHERE ctid IN
		(SELECT ctid FROM login_attempts WHERE expires_at <= now() ORDER BY expires_at LIMIT 16 FOR UPDATE SKIP LOCKED)`)
	var (
		p         Principal
		pwHash    string
		status    string
		appStatus string
	)
	err = s.pool.QueryRow(ctx, `
		SELECT u.id, u.workspace_id, u.app_id, u.email, u.password_hash, u.display_name,
			u.email_verified_at, u.status, u.system_role, u.system_permissions, a.status
		FROM users u
		JOIN apps a ON a.id = u.app_id
		WHERE u.workspace_id = $1 AND u.app_id = $2 AND u.email = $3
	`, workspaceID, appID, email).Scan(
		&p.UserID, &p.WorkspaceID, &p.AppID, &p.Email, &pwHash, &p.DisplayName, &p.EmailVerifiedAt,
		&status, &p.SystemRole, &p.SystemPermissions, &appStatus,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Principal{}, "", ErrInvalidCredentials
		}
		return Principal{}, "", fmt.Errorf("query user: %w", err)
	}
	if !crypto.VerifyPassword(password, pwHash) {
		return Principal{}, "", ErrInvalidCredentials
	}
	if status != "active" {
		return Principal{}, "", ErrUserDisabled
	}
	if appStatus != "active" {
		return Principal{}, "", ErrAppDisabled
	}

	rawToken, err := crypto.RandomHex(32)
	if err != nil {
		return Principal{}, "", err
	}
	sessionID := uuid.New()
	if _, err := s.pool.Exec(ctx, `
		WITH reset_attempts AS (
			DELETE FROM login_attempts
			WHERE workspace_id=$4 AND app_id=$5 AND email_hash=$7 AND expires_at=$8
		)
		INSERT INTO auth_sessions (id, token_hash, user_id, workspace_id, app_id, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, sessionID, crypto.HashToken(rawToken), p.UserID, p.WorkspaceID, p.AppID, time.Now().UTC().Add(sessionTTL), key, window); err != nil {
		return Principal{}, "", fmt.Errorf("create session: %w", err)
	}
	p.SessionID = sessionID
	return p, rawToken, nil
}

// AuthenticateSession validates a bearer session token.
func (s *Service) AuthenticateSession(ctx context.Context, rawToken string) (Principal, error) {
	var (
		p         Principal
		status    string
		appStatus string
	)
	err := s.pool.QueryRow(ctx, `
		SELECT u.id, u.workspace_id, u.app_id, u.email, u.display_name, u.email_verified_at, u.status,
			u.system_role, u.system_permissions, s.id, a.status
		FROM auth_sessions s
		JOIN users u ON u.id = s.user_id
		JOIN apps a ON a.id = s.app_id
		WHERE s.token_hash = $1
		  AND s.revoked_at IS NULL
		  AND s.expires_at > NOW()
	`, crypto.HashToken(rawToken)).Scan(
		&p.UserID, &p.WorkspaceID, &p.AppID, &p.Email, &p.DisplayName, &p.EmailVerifiedAt, &status,
		&p.SystemRole, &p.SystemPermissions, &p.SessionID, &appStatus,
	)
	if err != nil {
		return Principal{}, err
	}
	if status != "active" {
		return Principal{}, ErrUserDisabled
	}
	if appStatus != "active" {
		return Principal{}, ErrAppDisabled
	}
	return p, nil
}

// AuthenticateAPIKey validates a gateway API key and checks active user/app state and expiration.
func (s *Service) AuthenticateAPIKey(ctx context.Context, rawKey string) (Principal, error) {
	var (
		p          Principal
		userStatus string
		appStatus  string
	)
	err := s.pool.QueryRow(ctx, `
		SELECT u.id, k.workspace_id, k.app_id, u.email, u.display_name,
			u.system_role, u.system_permissions, u.status, a.status,
			k.id, k.scopes, k.allowed_models, k.daily_limit_nano_usd, k.rpm_limit
		FROM api_keys k
		JOIN users u ON u.id = k.user_id
		JOIN apps a ON a.id = k.app_id
		WHERE k.key_hash = $1
		  AND k.is_active = true
		  AND k.revoked_at IS NULL
		  AND (k.expires_at IS NULL OR k.expires_at > NOW())
	`, crypto.HashToken(rawKey)).Scan(
		&p.UserID, &p.WorkspaceID, &p.AppID, &p.Email, &p.DisplayName,
		&p.SystemRole, &p.SystemPermissions, &userStatus, &appStatus,
		&p.APIKeyID, &p.Scopes, &p.AllowedModels, &p.DailyLimitNanoUSD, &p.RPMLimit,
	)
	if err != nil {
		return Principal{}, err
	}
	if userStatus != "active" || appStatus != "active" {
		return Principal{}, ErrUserDisabled
	}
	return p, nil
}

// RequireAPIKey validates Authorization: Bearer or x-api-key for /v1/* gateway endpoints.
func (s *Service) RequireAPIKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawKey := bearerToken(r)
		if rawKey == "" {
			rawKey = strings.TrimSpace(r.Header.Get("x-api-key"))
		}
		if rawKey == "" {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "missing api key")
			return
		}
		p, err := s.AuthenticateAPIKey(r.Context(), rawKey)
		if err != nil {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "invalid or inactive api key")
			return
		}
		if !slices.Contains(p.Scopes, "gateway:invoke") {
			httpx.WriteError(w, http.StatusForbidden, "forbidden", "api key lacks gateway:invoke scope")
			return
		}
		_, _ = s.pool.Exec(r.Context(), `UPDATE api_keys SET last_used_at = NOW() WHERE id = $1 AND (last_used_at IS NULL OR last_used_at < NOW() - INTERVAL '1 minute')`, p.APIKeyID)
		r = r.WithContext(context.WithValue(r.Context(), ctxPrincipalKey, p))
		next.ServeHTTP(w, r)
	})
}

// RevokeSession revokes the active session token.
func (s *Service) RevokeSession(ctx context.Context, sessionID uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `UPDATE auth_sessions SET revoked_at = NOW() WHERE id = $1`, sessionID)
	return err
}

// UpdateDisplayName updates the current user's display name.
func (s *Service) UpdateDisplayName(ctx context.Context, userID uuid.UUID, displayName string) error {
	displayName = strings.TrimSpace(displayName)
	if displayName == "" {
		return errors.New("display_name is required")
	}
	_, err := s.pool.Exec(ctx, `UPDATE users SET display_name = $2, updated_at = NOW() WHERE id = $1`, userID, displayName)
	return err
}

// ChangePassword verifies currentPassword and stores a new scrypt password hash.
func (s *Service) ChangePassword(ctx context.Context, userID uuid.UUID, currentPassword, newPassword string) error {
	if len(newPassword) < 8 {
		return errors.New("new password must be at least 8 characters")
	}
	var currentHash string
	if err := s.pool.QueryRow(ctx, `SELECT password_hash FROM users WHERE id = $1`, userID).Scan(&currentHash); err != nil {
		return err
	}
	if !crypto.VerifyPassword(currentPassword, currentHash) {
		return ErrInvalidCredentials
	}
	newHash, err := crypto.HashPassword(newPassword)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `UPDATE users SET password_hash = $2, updated_at = NOW() WHERE id = $1`, userID, newHash)
	return err
}

// WorkspaceMiddleware resolves the target Workspace from Host or X-SoloAPI-Workspace-Slug
// before handlers execute, skipping if the database has not been initialized yet.
func (s *Service) WorkspaceMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slugHeader := ""
		if s.devWorkspaceHeader {
			slugHeader = r.Header.Get("X-SoloAPI-Workspace-Slug")
		}
		ws, err := s.ResolveWorkspace(r.Context(), r.Host, slugHeader)
		if err == nil {
			ctx := context.WithValue(r.Context(), ctxWorkspaceKey, ws)
			if slugHeader != "" && strings.EqualFold(strings.TrimSpace(slugHeader), ws.Slug) {
				ctx = context.WithValue(ctx, ctxSelectedKey, true)
			}
			r = r.WithContext(ctx)
		}
		next.ServeHTTP(w, r)
	})
}

// RequireAuth validates the session token from an Authorization bearer header or
// the HttpOnly session cookie and stores Principal in context. Cookie-authenticated
// state-changing requests must also send the CSRF header.
func (s *Service) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, fromCookie := sessionTokenFromRequest(r)
		if token == "" {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "missing bearer token or session cookie")
			return
		}
		p, err := s.AuthenticateSession(r.Context(), token)
		if err != nil {
			if errors.Is(err, ErrAppDisabled) {
				httpx.WriteError(w, http.StatusForbidden, "app_disabled", err.Error())
				return
			}
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "invalid or expired session")
			return
		}
		if fromCookie && !isSafeMethod(r.Method) && !hasCSRFHeader(r) {
			httpx.WriteError(w, http.StatusForbidden, "csrf_required", "cookie-authenticated writes require the "+CSRFHeader+": "+CSRFHeaderValue+" header")
			return
		}
		ctx := context.WithValue(r.Context(), ctxPrincipalKey, p)
		if slug := strings.ToLower(strings.TrimSpace(r.Header.Get("X-SoloAPI-Admin-Workspace"))); slug != "" {
			ws, err := s.ResolveWorkspace(ctx, "", slug)
			// Unknown slugs must never silently select the default.
			if err != nil || ws.Slug != slug {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", "workspace unavailable")
				return
			}
			if ws.WorkspaceID != p.WorkspaceID {
				allowed, err := s.CanAccessWorkspace(ctx, p, ws.WorkspaceID, WorkspaceActionRead)
				if err != nil || !allowed {
					httpx.WriteError(w, http.StatusForbidden, "forbidden", "workspace unavailable")
					return
				}
			}
			ctx = context.WithValue(ctx, ctxWorkspaceKey, ws)
			ctx = context.WithValue(ctx, ctxSelectedKey, true)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequireSystemPermission enforces owner or explicit delegated admin permission.
func RequireSystemPermission(perm string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := PrincipalFromContext(r.Context())
			if !ok {
				httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "missing principal")
				return
			}
			if !p.HasSystemPermission(perm) {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", "missing required permission: "+perm)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequireOwner restricts an endpoint exclusively to system_role == 'owner'.
func RequireOwner(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := PrincipalFromContext(r.Context())
		if !ok {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "missing principal")
			return
		}
		if p.SystemRole != "owner" {
			httpx.WriteError(w, http.StatusForbidden, "forbidden", "owner role required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func bearerToken(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(h) > 7 && strings.EqualFold(h[:7], "Bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

func normalizeHost(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if idx := strings.IndexByte(raw, ':'); idx >= 0 {
		raw = raw[:idx]
	}
	return raw
}
