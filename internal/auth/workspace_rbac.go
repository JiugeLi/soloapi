package auth

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	WorkspaceRoleOwner  = "owner"
	WorkspaceRoleAdmin  = "admin"
	WorkspaceRoleMember = "member"
)

const (
	WorkspaceActionRead          = "workspace:read"
	WorkspaceActionManage        = "workspaces:manage"
	WorkspaceActionMembersManage = "members:manage"
	WorkspaceActionTransferOwner = "members:transfer_owner"
)

// WorkspaceRolePermissions returns the canonical workspace-level permissions for a workspace role.
// Note that system ownership (users.system_role='owner') remains distinct from workspace membership roles.
func WorkspaceRolePermissions(role string) []string {
	switch role {
	case WorkspaceRoleOwner:
		return []string{
			WorkspaceActionRead,
			WorkspaceActionManage,
			WorkspaceActionMembersManage,
			WorkspaceActionTransferOwner,
			"users:manage",
			"providers:manage",
			"billing:manage",
			"deploy:manage",
			"analytics:read",
		}
	case WorkspaceRoleAdmin:
		return []string{
			WorkspaceActionRead,
			WorkspaceActionManage,
			WorkspaceActionMembersManage,
			"users:manage",
			"providers:manage",
			"billing:manage",
			"deploy:manage",
			"analytics:read",
		}
	case WorkspaceRoleMember:
		return []string{WorkspaceActionRead}
	default:
		return []string{}
	}
}

// ValidWorkspaceRole reports whether role is an allowed workspace_members role.
func ValidWorkspaceRole(role string) bool {
	return role == WorkspaceRoleOwner || role == WorkspaceRoleAdmin || role == WorkspaceRoleMember
}

// WorkspaceRoleAllows checks whether a workspace member role and explicit permission list authorize action.
func WorkspaceRoleAllows(role string, perms []string, action string) bool {
	switch role {
	case WorkspaceRoleOwner:
		return true
	case WorkspaceRoleAdmin:
		if action == WorkspaceActionTransferOwner {
			return false
		}
		if len(perms) == 0 {
			return slices.Contains(WorkspaceRolePermissions(WorkspaceRoleAdmin), action)
		}
		return action == WorkspaceActionRead || slices.Contains(perms, action)
	case WorkspaceRoleMember:
		return action == WorkspaceActionRead || slices.Contains(perms, action)
	default:
		return false
	}
}

// WorkspaceMembership describes a user's membership and effective permissions inside one workspace.
type WorkspaceMembership struct {
	WorkspaceID   uuid.UUID `json:"workspace_id"`
	WorkspaceSlug string    `json:"workspace_slug"`
	WorkspaceName string    `json:"workspace_name"`
	IsDefault     bool      `json:"is_default"`
	Role          string    `json:"role"`
	Permissions   []string  `json:"permissions"`
}

// GetWorkspaceRole fetches the user's membership role and permissions for workspaceID.
func (s *Service) GetWorkspaceRole(ctx context.Context, userID, workspaceID uuid.UUID) (string, []string, bool, error) {
	var (
		role  string
		perms []string
	)
	err := s.pool.QueryRow(ctx, `
		SELECT role, permissions
		FROM workspace_members
		WHERE workspace_id = $1 AND user_id = $2
	`, workspaceID, userID).Scan(&role, &perms)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil, false, nil
		}
		return "", nil, false, err
	}
	if perms == nil {
		perms = []string{}
	}
	return role, perms, true, nil
}

// ListUserMemberships returns all workspace memberships held by userID.
func (s *Service) ListUserMemberships(ctx context.Context, userID uuid.UUID) ([]WorkspaceMembership, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT w.id, w.slug, w.name, w.is_default, wm.role, wm.permissions
		FROM workspace_members wm
		JOIN workspaces w ON w.id = wm.workspace_id
		WHERE wm.user_id = $1
		ORDER BY w.is_default DESC, w.created_at ASC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []WorkspaceMembership{}
	for rows.Next() {
		var m WorkspaceMembership
		if err := rows.Scan(&m.WorkspaceID, &m.WorkspaceSlug, &m.WorkspaceName, &m.IsDefault, &m.Role, &m.Permissions); err != nil {
			return nil, err
		}
		if m.Permissions == nil {
			m.Permissions = WorkspaceRolePermissions(m.Role)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// CanAccessWorkspace checks whether p may perform action inside workspaceID.
// System owners have access across all workspaces; workspace members use their role/action matrix;
// system admins without an explicit membership row retain access only within their home p.WorkspaceID.
func (s *Service) CanAccessWorkspace(ctx context.Context, p Principal, workspaceID uuid.UUID, action string) (bool, error) {
	if p.SystemRole == "owner" {
		return true, nil
	}
	role, perms, ok, err := s.GetWorkspaceRole(ctx, p.UserID, workspaceID)
	if err != nil {
		return false, err
	}
	if ok {
		return WorkspaceRoleAllows(role, perms, action), nil
	}
	if p.SystemRole == "admin" && p.WorkspaceID == workspaceID && p.HasSystemPermission(action) {
		return true, nil
	}
	return false, nil
}

// AllowedWorkspaces returns the workspace IDs where p is permitted to perform action,
// along with isGlobalOwner=true if p.SystemRole == "owner".
func (s *Service) AllowedWorkspaces(ctx context.Context, p Principal, action string) ([]uuid.UUID, bool, error) {
	if p.SystemRole == "owner" {
		return nil, true, nil
	}
	memberships, err := s.ListUserMemberships(ctx, p.UserID)
	if err != nil {
		return nil, false, err
	}
	seen := make(map[uuid.UUID]struct{})
	ids := make([]uuid.UUID, 0, len(memberships)+1)
	for _, m := range memberships {
		if WorkspaceRoleAllows(m.Role, m.Permissions, action) {
			if _, exists := seen[m.WorkspaceID]; !exists {
				seen[m.WorkspaceID] = struct{}{}
				ids = append(ids, m.WorkspaceID)
			}
		}
	}
	if p.SystemRole == "admin" && p.HasSystemPermission(action) {
		// Include home workspace only if user has no contradicting lower-privilege membership row there.
		if _, _, hasRow, err := s.GetWorkspaceRole(ctx, p.UserID, p.WorkspaceID); err == nil && !hasRow {
			if _, exists := seen[p.WorkspaceID]; !exists {
				ids = append(ids, p.WorkspaceID)
			}
		}
	}
	return ids, false, nil
}

// ResolveTargetWorkspace resolves the target workspace UUID from an explicit parameter if non-empty,
// then explicit X-SoloAPI-Workspace-Slug header or matching custom domain, falling back to p.WorkspaceID.
func ResolveTargetWorkspace(r *http.Request, p Principal, explicitWorkspaceID string) (uuid.UUID, error) {
	if q := strings.TrimSpace(explicitWorkspaceID); q != "" {
		return uuid.Parse(q)
	}
	if ws, ok := WorkspaceFromContext(r.Context()); ok && ws.WorkspaceID != uuid.Nil {
		if strings.TrimSpace(r.Header.Get("X-SoloAPI-Workspace-Slug")) != "" {
			return ws.WorkspaceID, nil
		}
		if ws.CustomDomain != nil && *ws.CustomDomain != "" && *ws.CustomDomain == normalizeHost(r.Host) {
			return ws.WorkspaceID, nil
		}
	}
	return p.WorkspaceID, nil
}
