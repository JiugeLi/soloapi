package deploy

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/httpx"
)

// RegisterRoutes mounts Cloudflare integration and App deployment endpoints.
func (s *Service) RegisterRoutes(r chi.Router, authSvc *auth.Service) {
	r.Group(func(pr chi.Router) {
		pr.Use(authSvc.RequireAuth)

		pr.Get("/api/v1/deploy/integrations", s.handleListIntegrations(authSvc))
		pr.Post("/api/v1/deploy/integrations", s.handleCreateIntegration(authSvc))

		pr.Get("/api/v1/apps/{appId}/deployments", s.handleListDeployments(authSvc))
		pr.Post("/api/v1/apps/{appId}/deployments", s.handleDeployApp(authSvc))
		pr.Post("/api/v1/deployments/{deploymentId}/rollback", s.handleRollback(authSvc))
	})
}

func (s *Service) requireDeployAccess(w http.ResponseWriter, r *http.Request, authSvc *auth.Service, wsID uuid.UUID) (auth.Principal, bool) {
	p, _ := auth.PrincipalFromContext(r.Context())
	allowed, err := authSvc.CanAccessWorkspace(r.Context(), p, wsID, "deploy:manage")
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return auth.Principal{}, false
	}
	if !allowed {
		httpx.WriteError(w, http.StatusForbidden, "forbidden", "missing required workspace permission: deploy:manage")
		return auth.Principal{}, false
	}
	return p, true
}

func (s *Service) handleListIntegrations(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		wsID, err := auth.ResolveTargetWorkspace(r, p, r.URL.Query().Get("workspace_id"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		if _, ok := s.requireDeployAccess(w, r, authSvc, wsID); !ok {
			return
		}
		items, err := s.ListIntegrations(r.Context(), wsID)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"integrations": items})
	}
}

func (s *Service) handleCreateIntegration(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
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
		wsID, err := auth.ResolveTargetWorkspace(r, p, body.WorkspaceID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		if _, ok := s.requireDeployAccess(w, r, authSvc, wsID); !ok {
			return
		}
		item, err := s.CreateIntegration(r.Context(), wsID, body.AccountID, body.APIToken)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "integration_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusCreated, item)
	}
}

func (s *Service) handleListDeployments(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		appID, err := uuid.Parse(chi.URLParam(r, "appId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid appId")
			return
		}
		var wsID uuid.UUID
		if err := s.pool.QueryRow(r.Context(), `SELECT workspace_id FROM apps WHERE id = $1`, appID).Scan(&wsID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "app not found")
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if _, ok := s.requireDeployAccess(w, r, authSvc, wsID); !ok {
			return
		}
		items, err := s.ListAppDeployments(r.Context(), appID)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"deployments": items})
	}
}

func (s *Service) handleDeployApp(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		appID, err := uuid.Parse(chi.URLParam(r, "appId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid appId")
			return
		}
		var appWS uuid.UUID
		if err := s.pool.QueryRow(r.Context(), `SELECT workspace_id FROM apps WHERE id = $1`, appID).Scan(&appWS); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "app not found")
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		p, ok := s.requireDeployAccess(w, r, authSvc, appWS)
		if !ok {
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
		if body.WorkspaceID != "" {
			parsed, err := uuid.Parse(body.WorkspaceID)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
				return
			}
			if parsed != appWS {
				httpx.WriteError(w, http.StatusForbidden, "forbidden", "app belongs to another workspace")
				return
			}
		}
		intID, err := uuid.Parse(body.IntegrationID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid integration_id")
			return
		}

		dep, err := s.DeployApp(r.Context(), DeployAppInput{
			WorkspaceID:   appWS,
			AppID:         appID,
			IntegrationID: intID,
			CreatedBy:     p.UserID,
			WorkerName:    body.WorkerName,
			CustomDomain:  body.CustomDomain,
			VersionTag:    body.VersionTag,
			WorkerScript:  body.WorkerScript,
		})
		if err != nil {
			switch {
			case errors.Is(err, ErrAppNotFound), errors.Is(err, ErrIntegrationNotFound):
				httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
			case errors.Is(err, ErrDeploymentInProgress):
				httpx.WriteError(w, http.StatusConflict, "deployment_in_progress", err.Error())
			default:
				httpx.WriteJSON(w, http.StatusBadGateway, map[string]any{
					"error":      err.Error(),
					"deployment": dep,
				})
			}
			return
		}
		httpx.WriteJSON(w, http.StatusCreated, dep)
	}
}

func (s *Service) handleRollback(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		depID, err := uuid.Parse(chi.URLParam(r, "deploymentId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid deploymentId")
			return
		}
		var wsID uuid.UUID
		if err := s.pool.QueryRow(r.Context(), `SELECT workspace_id FROM app_deployments WHERE id = $1`, depID).Scan(&wsID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				httpx.WriteError(w, http.StatusNotFound, "not_found", ErrDeploymentNotFound.Error())
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if _, ok := s.requireDeployAccess(w, r, authSvc, wsID); !ok {
			return
		}

		dep, err := s.RollbackDeployment(r.Context(), wsID, depID)
		if err != nil {
			switch {
			case errors.Is(err, ErrDeploymentNotFound), errors.Is(err, ErrIntegrationNotFound):
				httpx.WriteError(w, http.StatusNotFound, "not_found", err.Error())
			case errors.Is(err, ErrInvalidRollbackTarget):
				httpx.WriteError(w, http.StatusBadRequest, "invalid_rollback_target", err.Error())
			case errors.Is(err, ErrAlreadyActive):
				httpx.WriteError(w, http.StatusConflict, "already_active", err.Error())
			case errors.Is(err, ErrDeploymentInProgress):
				httpx.WriteError(w, http.StatusConflict, "deployment_in_progress", err.Error())
			default:
				httpx.WriteJSON(w, http.StatusBadGateway, map[string]any{
					"error":      map[string]string{"code": "rollback_failed", "message": err.Error()},
					"deployment": dep,
				})
			}
			return
		}
		httpx.WriteJSON(w, http.StatusOK, dep)
	}
}
