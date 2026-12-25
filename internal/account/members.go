package account

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/crypto"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/internal/httpx"
)

type workspaceMemberItem struct {
	WorkspaceID uuid.UUID `json:"workspace_id"`
	UserID      uuid.UUID `json:"user_id"`
	Email       string    `json:"email"`
	DisplayName string    `json:"display_name"`
	SystemRole  string    `json:"system_role"`
	Role        string    `json:"role"`
	Permissions []string  `json:"permissions"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type workspaceInvitationItem struct {
	ID          uuid.UUID  `json:"id"`
	WorkspaceID uuid.UUID  `json:"workspace_id"`
	Email       string     `json:"email"`
	Role        string     `json:"role"`
	TokenHint   string     `json:"token_hint"`
	Status      string     `json:"status"`
	InvitedBy   *uuid.UUID `json:"invited_by,omitempty"`
	AcceptedBy  *uuid.UUID `json:"accepted_by,omitempty"`
	ExpiresAt   time.Time  `json:"expires_at"`
	AcceptedAt  *time.Time `json:"accepted_at,omitempty"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
}

var (
	errInvitationNotFound = errors.New("workspace invitation not found")
	errInvitationConflict = errors.New("workspace invitation is no longer pending")
	errInvitationExpired  = errors.New("workspace invitation has expired")
	errEmailMismatch      = errors.New("signed-in account email does not match invitation email")
	errMemberNotFound     = errors.New("workspace member not found")
	errLastOwnerProtected = errors.New("cannot demote or remove the last workspace owner")
	errOwnerPrivilege     = errors.New("only workspace owner or system owner can grant or modify owner role")
)

func (h *Handler) requireWorkspaceAccess(w http.ResponseWriter, r *http.Request, authSvc *auth.Service, wsID uuid.UUID, action string) (auth.Principal, bool) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "missing principal")
		return auth.Principal{}, false
	}
	allowed, err := authSvc.CanAccessWorkspace(r.Context(), p, wsID, action)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return auth.Principal{}, false
	}
	if !allowed {
		httpx.WriteError(w, http.StatusForbidden, "forbidden", "workspace permission denied: "+action)
		return auth.Principal{}, false
	}
	return p, true
}

func (h *Handler) workspaceExists(ctx context.Context, wsID uuid.UUID) (bool, error) {
	var exists bool
	err := h.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workspaces WHERE id = $1)`, wsID).Scan(&exists)
	return exists, err
}

func (h *Handler) handleListMembers(authSvc *auth.Service) http.HandlerFunc {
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
		if _, ok := h.requireWorkspaceAccess(w, r, authSvc, wsID, auth.WorkspaceActionRead); !ok {
			return
		}

		rows, err := h.pool.Query(r.Context(), `
			SELECT wm.workspace_id, wm.user_id, u.email, u.display_name, u.system_role,
				wm.role, wm.permissions, wm.created_at, wm.updated_at
			FROM workspace_members wm
			JOIN users u ON u.id = wm.user_id
			WHERE wm.workspace_id = $1
			ORDER BY CASE wm.role WHEN 'owner' THEN 0 WHEN 'admin' THEN 1 ELSE 2 END, wm.created_at ASC
		`, wsID)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		defer rows.Close()

		items := []workspaceMemberItem{}
		for rows.Next() {
			var m workspaceMemberItem
			if err := rows.Scan(&m.WorkspaceID, &m.UserID, &m.Email, &m.DisplayName, &m.SystemRole, &m.Role, &m.Permissions, &m.CreatedAt, &m.UpdatedAt); err != nil {
				httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			items = append(items, m)
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"members": items})
	}
}

func (h *Handler) handleListInvitations(authSvc *auth.Service) http.HandlerFunc {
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
		if _, ok := h.requireWorkspaceAccess(w, r, authSvc, wsID, auth.WorkspaceActionMembersManage); !ok {
			return
		}

		_, _ = h.pool.Exec(r.Context(), `
			UPDATE workspace_invitations
			SET status = 'expired'
			WHERE workspace_id = $1 AND status = 'pending' AND expires_at <= NOW()
		`, wsID)

		rows, err := h.pool.Query(r.Context(), `
			SELECT id, workspace_id, email, role, token_hint, status, invited_by, accepted_by,
				expires_at, accepted_at, revoked_at, created_at
			FROM workspace_invitations
			WHERE workspace_id = $1
			ORDER BY created_at DESC
			LIMIT 100
		`, wsID)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		defer rows.Close()

		items := []workspaceInvitationItem{}
		for rows.Next() {
			var inv workspaceInvitationItem
			if err := rows.Scan(
				&inv.ID, &inv.WorkspaceID, &inv.Email, &inv.Role, &inv.TokenHint, &inv.Status,
				&inv.InvitedBy, &inv.AcceptedBy, &inv.ExpiresAt, &inv.AcceptedAt, &inv.RevokedAt, &inv.CreatedAt,
			); err != nil {
				httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			items = append(items, inv)
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"invitations": items})
	}
}

func (h *Handler) handleCreateInvitation(authSvc *auth.Service) http.HandlerFunc {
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
		p, ok := h.requireWorkspaceAccess(w, r, authSvc, wsID, auth.WorkspaceActionMembersManage)
		if !ok {
			return
		}

		var body struct {
			Email            string `json:"email"`
			Role             string `json:"role"`
			ExpiresInHours   int    `json:"expires_in_hours"`
			ExpiresInSeconds int    `json:"expires_in_seconds"`
		}
		if err := httpx.DecodeJSON(w, r, &body); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		email := strings.ToLower(strings.TrimSpace(body.Email))
		if email == "" || !strings.Contains(email, "@") {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "valid email is required")
			return
		}
		role := strings.ToLower(strings.TrimSpace(body.Role))
		if role == "" {
			role = auth.WorkspaceRoleMember
		}
		if !auth.ValidWorkspaceRole(role) {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "role must be owner, admin, or member")
			return
		}
		if role == auth.WorkspaceRoleOwner {
			canOwner, err := authSvc.CanAccessWorkspace(r.Context(), p, wsID, auth.WorkspaceActionTransferOwner)
			if err != nil {
				httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			if !canOwner {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", errOwnerPrivilege.Error())
				return
			}
		}

		ttl := 7 * 24 * time.Hour
		if body.ExpiresInSeconds > 0 {
			ttl = time.Duration(body.ExpiresInSeconds) * time.Second
		} else if body.ExpiresInHours > 0 {
			ttl = time.Duration(body.ExpiresInHours) * time.Hour
		}

		secret, err := crypto.RandomHex(24)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		rawToken := "wsinv_" + secret
		tokenHash := crypto.HashToken(rawToken)
		tokenHint := rawToken[:12] + "..." + rawToken[len(rawToken)-4:]
		invID := uuid.New()
		expiresAt := time.Now().UTC().Add(ttl)

		var inv workspaceInvitationItem
		err = h.pool.QueryRow(r.Context(), `
			INSERT INTO workspace_invitations (
				id, workspace_id, email, role, token_hash, token_hint, status, invited_by, expires_at
			) VALUES ($1,$2,$3,$4,$5,$6,'pending',$7,$8)
			RETURNING id, workspace_id, email, role, token_hint, status, invited_by, accepted_by,
				expires_at, accepted_at, revoked_at, created_at
		`, invID, wsID, email, role, tokenHash, tokenHint, p.UserID, expiresAt).Scan(
			&inv.ID, &inv.WorkspaceID, &inv.Email, &inv.Role, &inv.TokenHint, &inv.Status,
			&inv.InvitedBy, &inv.AcceptedBy, &inv.ExpiresAt, &inv.AcceptedAt, &inv.RevokedAt, &inv.CreatedAt,
		)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "create_invitation_failed", err.Error())
			return
		}

		httpx.WriteJSON(w, http.StatusCreated, map[string]any{
			"invitation": inv,
			"token":      rawToken,
		})
	}
}

func (h *Handler) handleRevokeInvitation(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		wsID, err := uuid.Parse(chi.URLParam(r, "workspaceId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspaceId")
			return
		}
		invID, err := uuid.Parse(chi.URLParam(r, "invitationId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid invitationId")
			return
		}
		if _, ok := h.requireWorkspaceAccess(w, r, authSvc, wsID, auth.WorkspaceActionMembersManage); !ok {
			return
		}

		tag, err := h.pool.Exec(r.Context(), `
			UPDATE workspace_invitations
			SET status = 'revoked', revoked_at = NOW()
			WHERE id = $1 AND workspace_id = $2 AND status = 'pending'
		`, invID, wsID)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if tag.RowsAffected() == 0 {
			httpx.WriteError(w, http.StatusNotFound, "not_found", "pending invitation not found")
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

func (h *Handler) handleAcceptInvitation(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, http.StatusUnauthorized, "unauthorized", "missing principal")
		return
	}
	var body struct {
		Token string `json:"token"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	rawToken := strings.TrimSpace(body.Token)
	if rawToken == "" {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "token is required")
		return
	}
	tokenHash := crypto.HashToken(rawToken)

	var (
		inv     workspaceInvitationItem
		expired bool
	)
	err := db.WithTx(r.Context(), h.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(r.Context(), `
			SELECT id, workspace_id, email, role, token_hint, status, invited_by, accepted_by,
				expires_at, accepted_at, revoked_at, created_at
			FROM workspace_invitations
			WHERE token_hash = $1
			FOR UPDATE
		`, tokenHash).Scan(
			&inv.ID, &inv.WorkspaceID, &inv.Email, &inv.Role, &inv.TokenHint, &inv.Status,
			&inv.InvitedBy, &inv.AcceptedBy, &inv.ExpiresAt, &inv.AcceptedAt, &inv.RevokedAt, &inv.CreatedAt,
		)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errInvitationNotFound
			}
			return err
		}
		if inv.Status == "accepted" || inv.Status == "revoked" {
			return errInvitationConflict
		}
		if inv.Status == "expired" || time.Now().UTC().After(inv.ExpiresAt) {
			expired = true
			return nil
		}
		if !strings.EqualFold(p.Email, inv.Email) {
			return errEmailMismatch
		}

		// Accepting an invitation must not bypass the owner-role guards enforced on direct
		// member updates: an existing member's role may only change through an invitation
		// whose creator still holds owner-transfer authority, and the last remaining owner
		// cannot be demoted.
		rows, err := tx.Query(r.Context(), `
			SELECT user_id, role
			FROM workspace_members
			WHERE workspace_id = $1
			FOR UPDATE
		`, inv.WorkspaceID)
		if err != nil {
			return err
		}
		var (
			existingRole  string
			hasMembership bool
			ownerCount    int
		)
		for rows.Next() {
			var (
				uid  uuid.UUID
				role string
			)
			if err := rows.Scan(&uid, &role); err != nil {
				rows.Close()
				return err
			}
			if role == auth.WorkspaceRoleOwner {
				ownerCount++
			}
			if uid == p.UserID {
				hasMembership = true
				existingRole = role
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if hasMembership && (existingRole == auth.WorkspaceRoleOwner || inv.Role == auth.WorkspaceRoleOwner) {
			if existingRole == auth.WorkspaceRoleOwner && inv.Role != auth.WorkspaceRoleOwner && ownerCount <= 1 {
				return errLastOwnerProtected
			}
			canOwner := false
			if inv.InvitedBy != nil {
				canOwner, err = canGrantOwnerRoleTx(r.Context(), tx, inv.WorkspaceID, *inv.InvitedBy)
				if err != nil {
					return err
				}
			}
			if !canOwner {
				return errOwnerPrivilege
			}
		}

		perms := auth.WorkspaceRolePermissions(inv.Role)
		if _, err := tx.Exec(r.Context(), `
			INSERT INTO workspace_members (workspace_id, user_id, role, permissions, updated_at)
			VALUES ($1, $2, $3, $4, NOW())
			ON CONFLICT (workspace_id, user_id) DO UPDATE
			SET role = EXCLUDED.role, permissions = EXCLUDED.permissions, updated_at = NOW()
		`, inv.WorkspaceID, p.UserID, inv.Role, perms); err != nil {
			return err
		}

		if err := tx.QueryRow(r.Context(), `
			UPDATE workspace_invitations
			SET status = 'accepted', accepted_by = $2, accepted_at = NOW()
			WHERE id = $1
			RETURNING status, accepted_by, accepted_at
		`, inv.ID, p.UserID).Scan(&inv.Status, &inv.AcceptedBy, &inv.AcceptedAt); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		switch {
		case errors.Is(err, errInvitationNotFound):
			httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
		case errors.Is(err, errInvitationConflict):
			httpx.WriteError(w, http.StatusConflict, "invitation_conflict", err.Error())
		case errors.Is(err, errEmailMismatch):
			httpx.WriteError(w, http.StatusForbidden, "email_mismatch", err.Error())
		case errors.Is(err, errOwnerPrivilege):
			httpx.WriteError(w, http.StatusForbidden, "forbidden", err.Error())
		case errors.Is(err, errLastOwnerProtected):
			httpx.WriteError(w, http.StatusConflict, "last_owner_protected", err.Error())
		default:
			httpx.WriteError(w, http.StatusInternalServerError, "accept_failed", err.Error())
		}
		return
	}
	if expired {
		_, _ = h.pool.Exec(r.Context(), `UPDATE workspace_invitations SET status = 'expired' WHERE id = $1 AND status = 'pending'`, inv.ID)
		httpx.WriteError(w, http.StatusGone, "invitation_expired", errInvitationExpired.Error())
		return
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"invitation": inv,
	})
}

// canGrantOwnerRoleTx reports whether userID currently holds owner-transfer authority in
// workspaceID: the system owner, or a workspace member whose role allows transferring ownership.
func canGrantOwnerRoleTx(ctx context.Context, tx pgx.Tx, workspaceID, userID uuid.UUID) (bool, error) {
	var systemRole string
	err := tx.QueryRow(ctx, `SELECT system_role FROM users WHERE id = $1`, userID).Scan(&systemRole)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if systemRole == "owner" {
		return true, nil
	}
	var (
		role  string
		perms []string
	)
	err = tx.QueryRow(ctx, `
		SELECT role, permissions
		FROM workspace_members
		WHERE workspace_id = $1 AND user_id = $2
	`, workspaceID, userID).Scan(&role, &perms)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return auth.WorkspaceRoleAllows(role, perms, auth.WorkspaceActionTransferOwner), nil
}

func (h *Handler) handleUpdateMemberRole(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		wsID, err := uuid.Parse(chi.URLParam(r, "workspaceId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspaceId")
			return
		}
		targetUserID, err := uuid.Parse(chi.URLParam(r, "userId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid userId")
			return
		}
		p, ok := h.requireWorkspaceAccess(w, r, authSvc, wsID, auth.WorkspaceActionMembersManage)
		if !ok {
			return
		}

		var body struct {
			Role string `json:"role"`
		}
		if err := httpx.DecodeJSON(w, r, &body); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		newRole := strings.ToLower(strings.TrimSpace(body.Role))
		if !auth.ValidWorkspaceRole(newRole) {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "role must be owner, admin, or member")
			return
		}

		canOwnerPerm, err := authSvc.CanAccessWorkspace(r.Context(), p, wsID, auth.WorkspaceActionTransferOwner)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}

		var updated workspaceMemberItem
		err = db.WithTx(r.Context(), h.pool, func(tx pgx.Tx) error {
			rows, err := tx.Query(r.Context(), `
				SELECT user_id, role
				FROM workspace_members
				WHERE workspace_id = $1
				FOR UPDATE
			`, wsID)
			if err != nil {
				return err
			}
			var (
				found      bool
				curRole    string
				ownerCount int
			)
			for rows.Next() {
				var uid uuid.UUID
				var rName string
				if err := rows.Scan(&uid, &rName); err != nil {
					rows.Close()
					return err
				}
				if rName == auth.WorkspaceRoleOwner {
					ownerCount++
				}
				if uid == targetUserID {
					found = true
					curRole = rName
				}
			}
			rows.Close()
			if !found {
				return errMemberNotFound
			}
			if (curRole == auth.WorkspaceRoleOwner || newRole == auth.WorkspaceRoleOwner) && !canOwnerPerm {
				return errOwnerPrivilege
			}
			if curRole == auth.WorkspaceRoleOwner && newRole != auth.WorkspaceRoleOwner && ownerCount <= 1 {
				return errLastOwnerProtected
			}

			perms := auth.WorkspaceRolePermissions(newRole)
			return tx.QueryRow(r.Context(), `
				UPDATE workspace_members
				SET role = $3, permissions = $4, updated_at = NOW()
				WHERE workspace_id = $1 AND user_id = $2
				RETURNING workspace_id, user_id, role, permissions, created_at, updated_at
			`, wsID, targetUserID, newRole, perms).Scan(
				&updated.WorkspaceID, &updated.UserID, &updated.Role, &updated.Permissions, &updated.CreatedAt, &updated.UpdatedAt,
			)
		})
		if err != nil {
			switch {
			case errors.Is(err, errMemberNotFound):
				httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
			case errors.Is(err, errOwnerPrivilege):
				httpx.WriteError(w, http.StatusForbidden, "forbidden", err.Error())
			case errors.Is(err, errLastOwnerProtected):
				httpx.WriteError(w, http.StatusConflict, "last_owner_protected", err.Error())
			default:
				httpx.WriteError(w, http.StatusInternalServerError, "update_member_failed", err.Error())
			}
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"member": updated})
	}
}

func (h *Handler) handleRemoveMember(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		wsID, err := uuid.Parse(chi.URLParam(r, "workspaceId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspaceId")
			return
		}
		targetUserID, err := uuid.Parse(chi.URLParam(r, "userId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid userId")
			return
		}
		p, ok := h.requireWorkspaceAccess(w, r, authSvc, wsID, auth.WorkspaceActionMembersManage)
		if !ok {
			return
		}
		canOwnerPerm, err := authSvc.CanAccessWorkspace(r.Context(), p, wsID, auth.WorkspaceActionTransferOwner)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}

		err = db.WithTx(r.Context(), h.pool, func(tx pgx.Tx) error {
			rows, err := tx.Query(r.Context(), `
				SELECT user_id, role
				FROM workspace_members
				WHERE workspace_id = $1
				FOR UPDATE
			`, wsID)
			if err != nil {
				return err
			}
			var (
				found      bool
				curRole    string
				ownerCount int
			)
			for rows.Next() {
				var uid uuid.UUID
				var rName string
				if err := rows.Scan(&uid, &rName); err != nil {
					rows.Close()
					return err
				}
				if rName == auth.WorkspaceRoleOwner {
					ownerCount++
				}
				if uid == targetUserID {
					found = true
					curRole = rName
				}
			}
			rows.Close()
			if !found {
				return errMemberNotFound
			}
			if curRole == auth.WorkspaceRoleOwner {
				if !canOwnerPerm {
					return errOwnerPrivilege
				}
				if ownerCount <= 1 {
					return errLastOwnerProtected
				}
			}
			_, err = tx.Exec(r.Context(), `DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, wsID, targetUserID)
			return err
		})
		if err != nil {
			switch {
			case errors.Is(err, errMemberNotFound):
				httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
			case errors.Is(err, errOwnerPrivilege):
				httpx.WriteError(w, http.StatusForbidden, "forbidden", err.Error())
			case errors.Is(err, errLastOwnerProtected):
				httpx.WriteError(w, http.StatusConflict, "last_owner_protected", err.Error())
			default:
				httpx.WriteError(w, http.StatusInternalServerError, "remove_member_failed", err.Error())
			}
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

func (h *Handler) handleTransferOwnership(authSvc *auth.Service) http.HandlerFunc {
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
		if _, ok := h.requireWorkspaceAccess(w, r, authSvc, wsID, auth.WorkspaceActionTransferOwner); !ok {
			return
		}

		var body struct {
			TargetUserID string `json:"target_user_id"`
		}
		if err := httpx.DecodeJSON(w, r, &body); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		targetUserID, err := uuid.Parse(strings.TrimSpace(body.TargetUserID))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid target_user_id")
			return
		}

		err = db.WithTx(r.Context(), h.pool, func(tx pgx.Tx) error {
			rows, err := tx.Query(r.Context(), `
				SELECT user_id
				FROM workspace_members
				WHERE workspace_id = $1
				FOR UPDATE
			`, wsID)
			if err != nil {
				return err
			}
			found := false
			for rows.Next() {
				var uid uuid.UUID
				if err := rows.Scan(&uid); err != nil {
					rows.Close()
					return err
				}
				if uid == targetUserID {
					found = true
				}
			}
			rows.Close()
			if !found {
				return errMemberNotFound
			}

			if _, err := tx.Exec(r.Context(), `
				UPDATE workspace_members
				SET role = 'admin', permissions = $3, updated_at = NOW()
				WHERE workspace_id = $1 AND role = 'owner' AND user_id <> $2
			`, wsID, targetUserID, auth.WorkspaceRolePermissions(auth.WorkspaceRoleAdmin)); err != nil {
				return err
			}

			_, err = tx.Exec(r.Context(), `
				UPDATE workspace_members
				SET role = 'owner', permissions = $3, updated_at = NOW()
				WHERE workspace_id = $1 AND user_id = $2
			`, wsID, targetUserID, auth.WorkspaceRolePermissions(auth.WorkspaceRoleOwner))
			return err
		})
		if err != nil {
			if errors.Is(err, errMemberNotFound) {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "target user must already be a member of the workspace")
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, "transfer_owner_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"workspace_id":  wsID,
			"owner_user_id": targetUserID,
		})
	}
}
