package account_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/auth"
)

func TestUserStatusToggleAndWorkspaceConfigMerge(t *testing.T) {
	r, pool := setupFullTenantRouter(t)
	ctx := context.Background()

	initRec := doJSON(t, r, http.MethodPost, "/api/v1/setup/init", "default.local", "", map[string]any{
		"workspace_name": "Ops02 WS",
		"workspace_slug": "default",
		"email":          "owner@soloapi.dev",
		"password":       "StrongPass123!",
		"display_name":   "Owner",
	})
	if initRec.Code != http.StatusCreated {
		t.Fatalf("setup init: %d %s", initRec.Code, initRec.Body.String())
	}
	var ownerAuth struct {
		UserID      uuid.UUID `json:"user_id"`
		WorkspaceID uuid.UUID `json:"workspace_id"`
		Token       string    `json:"token"`
	}
	_ = json.Unmarshal(initRec.Body.Bytes(), &ownerAuth)
	ownerID := ownerAuth.UserID
	wsID := ownerAuth.WorkspaceID

	// Register a regular user
	regRec := doJSON(t, r, http.MethodPost, "/api/v1/auth/register", "default.local", "", map[string]any{
		"email":        "member@soloapi.dev",
		"password":     "MemberPass123!",
		"display_name": "Member",
	})
	if regRec.Code != http.StatusCreated {
		t.Fatalf("register member: %d %s", regRec.Code, regRec.Body.String())
	}
	var regRes struct {
		User  auth.Principal `json:"user"`
		Token string         `json:"token"`
	}
	_ = json.Unmarshal(regRec.Body.Bytes(), &regRes)

	// 1. Owner cannot disable themselves or owner account
	selfDisable := doJSON(t, r, http.MethodPatch, "/api/v1/users/"+ownerID.String()+"/status", "default.local", ownerAuth.Token, map[string]any{
		"status": "disabled",
	})
	if selfDisable.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when disabling owner/self, got %d %s", selfDisable.Code, selfDisable.Body.String())
	}

	// 2. Owner disables member -> member session immediately fails & login blocked
	disableRec := doJSON(t, r, http.MethodPatch, "/api/v1/users/"+regRes.User.UserID.String()+"/status", "default.local", ownerAuth.Token, map[string]any{
		"status": "disabled",
	})
	if disableRec.Code != http.StatusOK {
		t.Fatalf("disable member: %d %s", disableRec.Code, disableRec.Body.String())
	}
	if meCheck := doJSON(t, r, http.MethodGet, "/api/v1/auth/me", "default.local", regRes.Token, nil); meCheck.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for disabled user session, got %d", meCheck.Code)
	}
	if loginCheck := doJSON(t, r, http.MethodPost, "/api/v1/auth/login", "default.local", "", map[string]any{
		"email":    "member@soloapi.dev",
		"password": "MemberPass123!",
	}); loginCheck.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on disabled user login, got %d", loginCheck.Code)
	}

	// Re-enable member -> login succeeds again
	enableRec := doJSON(t, r, http.MethodPatch, "/api/v1/users/"+regRes.User.UserID.String()+"/status", "default.local", ownerAuth.Token, map[string]any{
		"status": "active",
	})
	if enableRec.Code != http.StatusOK {
		t.Fatalf("enable member: %d %s", enableRec.Code, enableRec.Body.String())
	}
	if loginCheck := doJSON(t, r, http.MethodPost, "/api/v1/auth/login", "default.local", "", map[string]any{
		"email":    "member@soloapi.dev",
		"password": "MemberPass123!",
	}); loginCheck.Code != http.StatusOK {
		t.Fatalf("expected 200 after re-enabling user, got %d %s", loginCheck.Code, loginCheck.Body.String())
	}

	// 3. Cross-workspace admin cannot toggle status of user in ws1 (403)
	ws2Rec := doJSON(t, r, http.MethodPost, "/api/v1/workspaces", "default.local", ownerAuth.Token, map[string]any{
		"slug": "ws2-status",
		"name": "WS2 Status",
	})
	var ws2 struct {
		ID uuid.UUID `json:"id"`
	}
	_ = json.Unmarshal(ws2Rec.Body.Bytes(), &ws2)
	ws2Reg := doJSON(t, r, http.MethodPost, "/api/v1/auth/register", "default.local", "", map[string]any{
		"email":        "ws2admin@soloapi.dev",
		"password":     "AdminPass123!",
		"display_name": "WS2 Admin",
	})
	var ws2User struct {
		User  auth.Principal `json:"user"`
		Token string         `json:"token"`
	}
	_ = json.Unmarshal(ws2Reg.Body.Bytes(), &ws2User)
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role, permissions) VALUES ($1, $2, 'admin', ARRAY['users:manage']::text[])`, ws2.ID, ws2User.User.UserID); err != nil {
		t.Fatalf("insert ws2 member: %v", err)
	}
	crossDisable := doJSON(t, r, http.MethodPatch, "/api/v1/users/"+regRes.User.UserID.String()+"/status", "default.local", ws2User.Token, map[string]any{
		"status": "disabled",
	})
	if crossDisable.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-workspace user status toggle, got %d %s", crossDisable.Code, crossDisable.Body.String())
	}

	// 4. Non-destructive solomux_config merge preserves max_input_tokens when setting branding/default_model
	p1 := doJSON(t, r, http.MethodPatch, "/api/v1/workspaces/"+wsID.String(), "default.local", ownerAuth.Token, map[string]any{
		"solomux_config": map[string]any{
			"max_input_tokens": 50000,
		},
	})
	if p1.Code != http.StatusOK {
		t.Fatalf("patch solomux_config step 1: %d %s", p1.Code, p1.Body.String())
	}
	p2 := doJSON(t, r, http.MethodPatch, "/api/v1/workspaces/"+wsID.String(), "default.local", ownerAuth.Token, map[string]any{
		"solomux_config": map[string]any{
			"brand_name":    "AcmeAI",
			"announcement":  "Maintenance Sunday",
			"default_model": "gpt-4o-mini",
		},
	})
	if p2.Code != http.StatusOK {
		t.Fatalf("patch solomux_config step 2: %d %s", p2.Code, p2.Body.String())
	}
	ctxRec := doJSON(t, r, http.MethodGet, "/api/v1/portal/context", "default.local", ownerAuth.Token, nil)
	if ctxRec.Code != http.StatusOK {
		t.Fatalf("portal context: %d %s", ctxRec.Code, ctxRec.Body.String())
	}
	bodyStr := ctxRec.Body.String()
	for _, needle := range []string{"50000", "AcmeAI", "Maintenance Sunday", "gpt-4o-mini"} {
		if !strings.Contains(bodyStr, needle) {
			t.Fatalf("expected portal context to contain %q after merge, got %s", needle, bodyStr)
		}
	}
}
