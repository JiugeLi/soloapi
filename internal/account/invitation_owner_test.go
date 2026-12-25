package account_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestInvitationAcceptanceCannotBypassOwnerGuards verifies that accepting a pending
// workspace invitation cannot perform owner role changes that the direct member
// endpoints reject: demoting the last workspace owner, or changing an existing
// owner's role through an invitation created without owner-transfer authority.
func TestInvitationAcceptanceCannotBypassOwnerGuards(t *testing.T) {
	h, pool := setupFullTenantRouter(t)
	ctx := context.Background()

	rec := doJSON(t, h, http.MethodPost, "/api/v1/setup/init", "main.soloapi.test", "", map[string]any{
		"workspace_name": "Main Workspace",
		"workspace_slug": "main",
		"email":          "sysowner@soloapi.test",
		"password":       "StrongPass123!",
		"display_name":   "System Owner",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup init: %d %s", rec.Code, rec.Body.String())
	}
	var initRes struct {
		WorkspaceID string `json:"workspace_id"`
		UserID      string `json:"user_id"`
		Token       string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &initRes); err != nil {
		t.Fatalf("decode setup: %v", err)
	}

	register := func(email string) (string, string) {
		t.Helper()
		r := doJSON(t, h, http.MethodPost, "/api/v1/auth/register", "main.soloapi.test", "", map[string]any{
			"email":    email,
			"password": "UserPass123!",
		})
		if r.Code != http.StatusCreated {
			t.Fatalf("register %s: %d %s", email, r.Code, r.Body.String())
		}
		var out struct {
			User struct {
				UserID string `json:"user_id"`
			} `json:"user"`
			Token string `json:"token"`
		}
		if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode register: %v", err)
		}
		return out.User.UserID, out.Token
	}
	invite := func(inviterToken, email, role string) string {
		t.Helper()
		r := doJSON(t, h, http.MethodPost, "/api/v1/workspaces/"+initRes.WorkspaceID+"/invitations", "main.soloapi.test", inviterToken, map[string]any{
			"email": email,
			"role":  role,
		})
		if r.Code != http.StatusCreated {
			t.Fatalf("invite %s as %s: %d %s", email, role, r.Code, r.Body.String())
		}
		var out struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode invite: %v", err)
		}
		return out.Token
	}
	accept := func(userToken, invToken string) *httptest.ResponseRecorder {
		t.Helper()
		return doJSON(t, h, http.MethodPost, "/api/v1/workspace-invitations/accept", "main.soloapi.test", userToken, map[string]any{"token": invToken})
	}
	memberRole := func(userID string) (string, bool) {
		t.Helper()
		var role string
		err := pool.QueryRow(ctx, `SELECT role FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, initRes.WorkspaceID, userID).Scan(&role)
		if err != nil {
			return "", false
		}
		return role, true
	}
	ownerRows := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM workspace_members WHERE workspace_id = $1 AND role = 'owner'`, initRes.WorkspaceID).Scan(&n); err != nil {
			t.Fatalf("count owners: %v", err)
		}
		return n
	}

	ownerID, ownerTok := register("owner@test.dev")
	if r := accept(ownerTok, invite(initRes.Token, "owner@test.dev", "owner")); r.Code != http.StatusOK {
		t.Fatalf("accept initial owner invite: %d %s", r.Code, r.Body.String())
	}
	_, adminTok := register("admin@test.dev")
	if r := accept(adminTok, invite(ownerTok, "admin@test.dev", "admin")); r.Code != http.StatusOK {
		t.Fatalf("accept admin invite: %d %s", r.Code, r.Body.String())
	}
	// Drop the system owner's membership so owner@test.dev is the only workspace owner.
	if r := doJSON(t, h, http.MethodDelete, "/api/v1/workspaces/"+initRes.WorkspaceID+"/members/"+initRes.UserID, "main.soloapi.test", initRes.Token, nil); r.Code != http.StatusOK {
		t.Fatalf("remove system owner membership: %d %s", r.Code, r.Body.String())
	}
	if owners := ownerRows(); owners != 1 {
		t.Fatalf("expected sole workspace owner, got %d", owners)
	}

	// A member-role invitation created by an admin and accepted by the sole owner must not
	// remove the last owner, mirroring the direct member endpoint's last-owner guard.
	rec = accept(ownerTok, invite(adminTok, "owner@test.dev", "member"))
	if rec.Code != http.StatusConflict {
		t.Fatalf("sole owner accepting member invite: expected 409 last_owner_protected, got %d %s", rec.Code, rec.Body.String())
	}
	if role, ok := memberRole(ownerID); !ok || role != "owner" {
		t.Fatalf("sole owner role changed after rejected invitation: role=%q found=%v", role, ok)
	}
	if owners := ownerRows(); owners != 1 {
		t.Fatalf("expected 1 workspace owner after rejected invitation, got %d", owners)
	}

	// With a second owner present, an invitation created by a workspace admin (which lacks
	// owner-transfer authority) must not demote an existing owner.
	secondOwnerID, secondOwnerTok := register("owner2@test.dev")
	if r := accept(secondOwnerTok, invite(ownerTok, "owner2@test.dev", "owner")); r.Code != http.StatusOK {
		t.Fatalf("accept second owner invite: %d %s", r.Code, r.Body.String())
	}
	rec = accept(secondOwnerTok, invite(adminTok, "owner2@test.dev", "member"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("admin-created invite demoting existing owner: expected 403 owner_privilege, got %d %s", rec.Code, rec.Body.String())
	}
	if role, ok := memberRole(secondOwnerID); !ok || role != "owner" {
		t.Fatalf("second owner role changed after rejected invitation: role=%q found=%v", role, ok)
	}

	// Valid flows still work: a new user accepts an admin invitation, and an owner
	// invitation created by an owner adds another owner.
	newAdminID, newAdminTok := register("newadmin@test.dev")
	if r := accept(newAdminTok, invite(adminTok, "newadmin@test.dev", "admin")); r.Code != http.StatusOK {
		t.Fatalf("accept valid admin invite: %d %s", r.Code, r.Body.String())
	}
	if role, ok := memberRole(newAdminID); !ok || role != "admin" {
		t.Fatalf("new admin role: role=%q found=%v", role, ok)
	}
	thirdOwnerID, thirdOwnerTok := register("owner3@test.dev")
	if r := accept(thirdOwnerTok, invite(ownerTok, "owner3@test.dev", "owner")); r.Code != http.StatusOK {
		t.Fatalf("accept valid owner invite: %d %s", r.Code, r.Body.String())
	}
	if role, ok := memberRole(thirdOwnerID); !ok || role != "owner" {
		t.Fatalf("third owner role: role=%q found=%v", role, ok)
	}

	// Recheck authority even when the recipient has never joined the workspace.
	newID, newTok := register("newowner@test.dev")
	pending := invite(secondOwnerTok, "newowner@test.dev", "owner")
	if r := doJSON(t, h, http.MethodDelete, "/api/v1/workspaces/"+initRes.WorkspaceID+"/members/"+secondOwnerID, "main.soloapi.test", ownerTok, nil); r.Code != http.StatusOK {
		t.Fatalf("remove inviter: %d %s", r.Code, r.Body.String())
	}
	if r := accept(newTok, pending); r.Code != http.StatusForbidden {
		t.Fatalf("owner invite after inviter removal: got %d, want 403", r.Code)
	}
	if _, ok := memberRole(newID); ok || ownerRows() != 2 {
		t.Fatal("rejected invitation changed workspace membership")
	}
}
