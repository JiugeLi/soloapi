package deploy

import (
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/httpx"
)

// RegisterRoutes mounts Cloudflare integration and App deployment endpoints.
func (s *Service) RegisterRoutes(r chi.Router, authSvc *auth.Service) {
	r.Group(func(pr chi.Router) {
		pr.Use(authSvc.RequireAuth)
		pr.Use(auth.RequireSystemPermission("deploy:manage"))

		pr.Get("/api/v1/deploy/integrations", s.handleListIntegrations)
		pr.Post("/api/v1/deploy/integrations", s.handleCreateIntegration)

		pr.Get("/api/v1/apps/{appId}/deployments", s.handleListDeployments)
		pr.Post("/api/v1/apps/{appId}/deployments", s.handleDeployApp)
		pr.Post("/api/v1/deployments/{deploymentId}/rollback", s.handleRollback)
	})
}

func (s *Service) handleListIntegrations(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	wsID := p.WorkspaceID
	if q := strings.TrimSpace(r.URL.Query().Get("workspace_id")); q != "" {
		parsed, err := uuid.Parse(q)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		wsID = parsed
	}
	items, err := s.ListIntegrations(r.Context(), wsID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"integrations": items})
}

func (s *Service) handleCreateIntegration(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var body struct {
		WorkspaceID string `json:"workspace_id"`
		AccountID   string `json:"account_id"`
		APIToken    string `json:"api_token"`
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
	item, err := s.CreateIntegration(r.Context(), wsID, body.AccountID, body.APIToken)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "integration_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, item)
}

func (s *Service) handleListDeployments(w http.ResponseWriter, r *http.Request) {
	appID, err := uuid.Parse(chi.URLParam(r, "appId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid appId")
		return
	}
	items, err := s.ListAppDeployments(r.Context(), appID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deployments": items})
}

func (s *Service) handleDeployApp(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	appID, err := uuid.Parse(chi.URLParam(r, "appId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid appId")
		return
	}
	var body struct {
		WorkspaceID   string `json:"workspace_id"`
		IntegrationID string `json:"integration_id"`
		WorkerName    string `json:"worker_name"`
		CustomDomain  string `json:"custom_domain"`
		VersionTag    string `json:"version_tag"`
		WorkerScript  string `json:"worker_script"`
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
	intID, err := uuid.Parse(body.IntegrationID)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid integration_id")
		return
	}

	dep, err := s.DeployApp(r.Context(), DeployAppInput{
		WorkspaceID:   wsID,
		AppID:         appID,
		IntegrationID: intID,
		CreatedBy:     p.UserID,
		WorkerName:    body.WorkerName,
		CustomDomain:  body.CustomDomain,
		VersionTag:    body.VersionTag,
		WorkerScript:  body.WorkerScript,
	})
	if err != nil {
		if errors.Is(err, ErrAppNotFound) || errors.Is(err, ErrIntegrationNotFound) {
			httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusBadGateway, map[string]any{
			"error":      err.Error(),
			"deployment": dep,
		})
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, dep)
}

func (s *Service) handleRollback(w http.ResponseWriter, r *http.Request) {
	depID, err := uuid.Parse(chi.URLParam(r, "deploymentId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid deploymentId")
		return
	}
	dep, err := s.RollbackDeployment(r.Context(), depID)
	if err != nil {
		if errors.Is(err, ErrDeploymentNotFound) {
			httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "rollback_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, dep)
}
