package capability

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/httpx"
)

// RegisterRoutes mounts provider, capability, route, app-binding, and portal catalog endpoints.
func (s *Store) RegisterRoutes(r chi.Router, authSvc *auth.Service) {
	r.Group(func(ur chi.Router) {
		ur.Use(authSvc.RequireAuth)
		ur.Get("/api/v1/portal/capabilities", s.handlePortalCapabilities)
	})

	r.Group(func(pr chi.Router) {
		pr.Use(authSvc.RequireAuth)

		pr.Get("/api/v1/providers", s.handleListProviders(authSvc))
		pr.Post("/api/v1/providers", s.handleCreateProvider(authSvc))
		pr.Patch("/api/v1/providers/{providerId}", s.handleUpdateProvider(authSvc))
		pr.Post("/api/v1/providers/{providerId}/test", s.handleTestProvider(authSvc))
		pr.Post("/api/v1/providers/{providerId}/reset-cooldown", s.handleResetProviderCooldown(authSvc))
		pr.Delete("/api/v1/providers/{providerId}", s.handleDeleteProvider(authSvc))

		pr.Get("/api/v1/capabilities", s.handleListCapabilities(authSvc))
		pr.Post("/api/v1/capabilities", s.handleCreateCapability(authSvc))
		pr.Post("/api/v1/capabilities/merge", s.handleMergeCapabilities(authSvc))
		pr.Patch("/api/v1/capabilities/{capabilityId}", s.handleUpdateCapability(authSvc))
		pr.Delete("/api/v1/capabilities/{capabilityId}", s.handleDeleteCapability(authSvc))

		pr.Get("/api/v1/routes", s.handleListRoutes(authSvc))
		pr.Post("/api/v1/capabilities/{capabilityId}/routes", s.handleCreateRoute(authSvc))
		pr.Patch("/api/v1/routes/{routeId}", s.handleUpdateRoute(authSvc))
		pr.Delete("/api/v1/routes/{routeId}", s.handleDeleteRoute(authSvc))
		pr.Get("/api/v1/apps/{appId}/capabilities", s.handleListAppBindings(authSvc))
		pr.Put("/api/v1/apps/{appId}/capabilities/{capabilityId}", s.handleSetAppBinding(authSvc))
	})
}

func (s *Store) requireProvidersAccess(w http.ResponseWriter, r *http.Request, authSvc *auth.Service, wsID uuid.UUID) (auth.Principal, bool) {
	p, _ := auth.PrincipalFromContext(r.Context())
	allowed, err := authSvc.CanAccessWorkspace(r.Context(), p, wsID, "providers:manage")
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return auth.Principal{}, false
	}
	if !allowed {
		httpx.WriteError(w, http.StatusForbidden, "forbidden", "missing required workspace permission: providers:manage")
		return auth.Principal{}, false
	}
	return p, true
}

func (s *Store) workspaceForTableID(w http.ResponseWriter, r *http.Request, query string, id uuid.UUID, notFoundMsg string) (uuid.UUID, bool) {
	var wsID uuid.UUID
	err := s.pool.QueryRow(r.Context(), query, id).Scan(&wsID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.WriteError(w, http.StatusNotFound, "not_found", notFoundMsg)
			return uuid.Nil, false
		}
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return uuid.Nil, false
	}
	return wsID, true
}

func (s *Store) handleListProviders(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		wsID, err := auth.ResolveTargetWorkspace(r, p, r.URL.Query().Get("workspace_id"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		if _, ok := s.requireProvidersAccess(w, r, authSvc, wsID); !ok {
			return
		}
		items, err := s.ListProviders(r.Context(), wsID)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"providers": items})
	}
}

func (s *Store) handleCreateProvider(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		var body struct {
			WorkspaceID string                    `json:"workspace_id"`
			Slug        string                    `json:"slug"`
			Name        string                    `json:"name"`
			Protocol    string                    `json:"protocol"`
			BaseURL     string                    `json:"base_url"`
			APIKey      string                    `json:"api_key"`
			Credentials []ProviderCredentialInput `json:"credentials"`
			Config      map[string]any            `json:"config"`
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
		if _, ok := s.requireProvidersAccess(w, r, authSvc, wsID); !ok {
			return
		}
		item, err := s.CreateProvider(r.Context(), CreateProviderInput{
			WorkspaceID: wsID,
			Slug:        body.Slug,
			Name:        body.Name,
			Protocol:    body.Protocol,
			BaseURL:     body.BaseURL,
			APIKey:      body.APIKey,
			Credentials: body.Credentials,
			Config:      body.Config,
		})
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "create_provider_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusCreated, item)
	}
}

func (s *Store) handleListCapabilities(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		wsID, err := auth.ResolveTargetWorkspace(r, p, r.URL.Query().Get("workspace_id"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		if _, ok := s.requireProvidersAccess(w, r, authSvc, wsID); !ok {
			return
		}
		items, err := s.ListCapabilities(r.Context(), wsID, r.URL.Query().Get("kind"))
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"capabilities": items})
	}
}

func (s *Store) handleCreateCapability(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		var body struct {
			Upstream               *InitialUpstream `json:"upstream"`
			WorkspaceID            string           `json:"workspace_id"`
			Kind                   string           `json:"kind"`
			Slug                   string           `json:"slug"`
			Name                   string           `json:"name"`
			Description            string           `json:"description"`
			PricingUnit            string           `json:"pricing_unit"`
			InputPriceNanoUSD      int64            `json:"input_price_nano_usd"`
			OutputPriceNanoUSD     int64            `json:"output_price_nano_usd"`
			CacheReadPriceNanoUSD  int64            `json:"cache_read_price_nano_usd"`
			CacheWritePriceNanoUSD int64            `json:"cache_write_price_nano_usd"`
			UnitPriceNanoUSD       int64            `json:"unit_price_nano_usd"`
			ProcurementNanoUSD     int64            `json:"procurement_nano_usd"`
			RoutingStrategy        string           `json:"routing_strategy"`
			SoloAutoTier           *int             `json:"solo_auto_tier"`
			SoloAutoTiers          []int            `json:"solo_auto_tiers"`
			Metadata               map[string]any   `json:"metadata"`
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
		if _, ok := s.requireProvidersAccess(w, r, authSvc, wsID); !ok {
			return
		}
		item, err := s.CreateCapability(r.Context(), CreateCapabilityInput{
			Upstream:               body.Upstream,
			WorkspaceID:            wsID,
			Kind:                   body.Kind,
			Slug:                   body.Slug,
			Name:                   body.Name,
			Description:            body.Description,
			PricingUnit:            body.PricingUnit,
			InputPriceNanoUSD:      body.InputPriceNanoUSD,
			OutputPriceNanoUSD:     body.OutputPriceNanoUSD,
			CacheReadPriceNanoUSD:  body.CacheReadPriceNanoUSD,
			CacheWritePriceNanoUSD: body.CacheWritePriceNanoUSD,
			UnitPriceNanoUSD:       body.UnitPriceNanoUSD,
			ProcurementNanoUSD:     body.ProcurementNanoUSD,
			RoutingStrategy:        body.RoutingStrategy,
			SoloAutoTier:           body.SoloAutoTier,
			SoloAutoTiers:          body.SoloAutoTiers,
			Metadata:               body.Metadata,
		})
		if err != nil {
			if errors.Is(err, ErrInvalidKind) {
				httpx.WriteError(w, http.StatusBadRequest, "invalid_kind", err.Error())
				return
			}
			httpx.WriteError(w, http.StatusBadRequest, "create_capability_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusCreated, item)
	}
}

func (s *Store) handleCreateRoute(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		capID, err := uuid.Parse(chi.URLParam(r, "capabilityId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid capabilityId")
			return
		}
		wsID, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM capabilities WHERE id = $1`, capID, "capability not found")
		if !ok {
			return
		}
		if _, ok := s.requireProvidersAccess(w, r, authSvc, wsID); !ok {
			return
		}
		var body struct {
			ProviderID                   string `json:"provider_id"`
			UpstreamModel                string `json:"upstream_model"`
			UpstreamPath                 string `json:"upstream_path"`
			UpstreamProtocol             string `json:"upstream_protocol"`
			ProcurementInputNanoUSD      int64  `json:"procurement_input_nano_usd"`
			ProcurementOutputNanoUSD     int64  `json:"procurement_output_nano_usd"`
			ProcurementCacheReadNanoUSD  int64  `json:"procurement_cache_read_nano_usd"`
			ProcurementCacheWriteNanoUSD int64  `json:"procurement_cache_write_nano_usd"`
			Priority                     int    `json:"priority"`
			Weight                       int    `json:"weight"`
		}
		if err := httpx.DecodeJSON(w, r, &body); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		provID, err := uuid.Parse(body.ProviderID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid provider_id")
			return
		}
		provWS, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM providers WHERE id = $1`, provID, "provider not found")
		if !ok {
			return
		}
		if provWS != wsID {
			httpx.WriteError(w, http.StatusForbidden, "forbidden", "provider belongs to another workspace")
			return
		}
		id, err := s.CreateRouteWithOptions(r.Context(), CreateRouteInput{
			CapabilityID:                 capID,
			ProviderID:                   provID,
			UpstreamModel:                body.UpstreamModel,
			UpstreamPath:                 body.UpstreamPath,
			UpstreamProtocol:             body.UpstreamProtocol,
			ProcurementInputNanoUSD:      body.ProcurementInputNanoUSD,
			ProcurementOutputNanoUSD:     body.ProcurementOutputNanoUSD,
			ProcurementCacheReadNanoUSD:  body.ProcurementCacheReadNanoUSD,
			ProcurementCacheWriteNanoUSD: body.ProcurementCacheWriteNanoUSD,
			Priority:                     body.Priority,
			Weight:                       body.Weight,
		})
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "create_route_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id})
	}
}

func (s *Store) handleUpdateRoute(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		routeID, err := uuid.Parse(chi.URLParam(r, "routeId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid routeId")
			return
		}
		wsID, ok := s.workspaceForTableID(w, r, `SELECT c.workspace_id FROM capability_routes r JOIN capabilities c ON c.id = r.capability_id WHERE r.id = $1`, routeID, "route not found")
		if !ok {
			return
		}
		if _, ok := s.requireProvidersAccess(w, r, authSvc, wsID); !ok {
			return
		}
		var body struct {
			CapabilityID                 *string `json:"capability_id"`
			UpstreamModel                *string `json:"upstream_model"`
			UpstreamPath                 *string `json:"upstream_path"`
			UpstreamProtocol             *string `json:"upstream_protocol"`
			ProcurementInputNanoUSD      *int64  `json:"procurement_input_nano_usd"`
			ProcurementOutputNanoUSD     *int64  `json:"procurement_output_nano_usd"`
			ProcurementCacheReadNanoUSD  *int64  `json:"procurement_cache_read_nano_usd"`
			ProcurementCacheWriteNanoUSD *int64  `json:"procurement_cache_write_nano_usd"`
			Priority                     *int    `json:"priority"`
			Weight                       *int    `json:"weight"`
			IsEnabled                    *bool   `json:"is_enabled"`
		}
		if err := httpx.DecodeJSON(w, r, &body); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		var capIDPtr *uuid.UUID
		if body.CapabilityID != nil && strings.TrimSpace(*body.CapabilityID) != "" {
			parsed, err := uuid.Parse(strings.TrimSpace(*body.CapabilityID))
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid capability_id")
				return
			}
			capIDPtr = &parsed
		}
		if err := s.UpdateRoute(r.Context(), wsID, routeID, UpdateRouteInput{
			CapabilityID:                 capIDPtr,
			UpstreamModel:                body.UpstreamModel,
			UpstreamPath:                 body.UpstreamPath,
			UpstreamProtocol:             body.UpstreamProtocol,
			ProcurementInputNanoUSD:      body.ProcurementInputNanoUSD,
			ProcurementOutputNanoUSD:     body.ProcurementOutputNanoUSD,
			ProcurementCacheReadNanoUSD:  body.ProcurementCacheReadNanoUSD,
			ProcurementCacheWriteNanoUSD: body.ProcurementCacheWriteNanoUSD,
			Priority:                     body.Priority,
			Weight:                       body.Weight,
			IsEnabled:                    body.IsEnabled,
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "route not found")
				return
			}
			httpx.WriteError(w, http.StatusBadRequest, "update_route_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

func (s *Store) handleDeleteRoute(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		routeID, err := uuid.Parse(chi.URLParam(r, "routeId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid routeId")
			return
		}
		wsID, ok := s.workspaceForTableID(w, r, `SELECT c.workspace_id FROM capability_routes r JOIN capabilities c ON c.id = r.capability_id WHERE r.id = $1`, routeID, "route not found")
		if !ok {
			return
		}
		if _, ok := s.requireProvidersAccess(w, r, authSvc, wsID); !ok {
			return
		}
		if err := s.DeleteRoute(r.Context(), wsID, routeID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "route not found")
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, "delete_route_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

func (s *Store) handleListAppBindings(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		appID, err := uuid.Parse(chi.URLParam(r, "appId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid appId")
			return
		}
		wsID, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM apps WHERE id = $1`, appID, "app not found")
		if !ok {
			return
		}
		if _, ok := s.requireProvidersAccess(w, r, authSvc, wsID); !ok {
			return
		}
		items, err := s.ListAppBindings(r.Context(), wsID, appID)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"bindings": items})
	}
}

func (s *Store) handleSetAppBinding(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		appID, err := uuid.Parse(chi.URLParam(r, "appId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid appId")
			return
		}
		capID, err := uuid.Parse(chi.URLParam(r, "capabilityId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid capabilityId")
			return
		}
		wsID, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM apps WHERE id = $1`, appID, "app not found")
		if !ok {
			return
		}
		if _, ok := s.requireProvidersAccess(w, r, authSvc, wsID); !ok {
			return
		}
		capWS, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM capabilities WHERE id = $1`, capID, "capability not found")
		if !ok {
			return
		}
		if capWS != wsID {
			httpx.WriteError(w, http.StatusForbidden, "forbidden", "capability belongs to another workspace")
			return
		}
		var body struct {
			IsAllowed     bool              `json:"is_allowed"`
			RPMLimit      *int              `json:"rpm_limit"`
			PriceOverride *AppPriceOverride `json:"price_override"`
		}
		if err := httpx.DecodeJSON(w, r, &body); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		if err := s.SetAppBindingWithOverride(r.Context(), appID, capID, body.IsAllowed, body.RPMLimit, body.PriceOverride); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "binding_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

func (s *Store) handleResetProviderCooldown(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		provID, err := uuid.Parse(chi.URLParam(r, "providerId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid providerId")
			return
		}
		wsID, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM providers WHERE id = $1`, provID, "provider not found")
		if !ok {
			return
		}
		if _, ok := s.requireProvidersAccess(w, r, authSvc, wsID); !ok {
			return
		}
		if err := s.ResetProviderCooldown(r.Context(), wsID, provID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "provider not found")
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, "reset_cooldown_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "health_status": "healthy"})
	}
}

func (s *Store) handleTestProvider(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		provID, err := uuid.Parse(chi.URLParam(r, "providerId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid providerId")
			return
		}
		wsID, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM providers WHERE id = $1`, provID, "provider not found")
		if !ok {
			return
		}
		if _, ok := s.requireProvidersAccess(w, r, authSvc, wsID); !ok {
			return
		}
		res, err := s.TestProvider(r.Context(), wsID, provID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "provider not found")
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, "test_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, res)
	}
}

func (s *Store) handleDeleteProvider(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		provID, err := uuid.Parse(chi.URLParam(r, "providerId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid providerId")
			return
		}
		wsID, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM providers WHERE id = $1`, provID, "provider not found")
		if !ok {
			return
		}
		if _, ok := s.requireProvidersAccess(w, r, authSvc, wsID); !ok {
			return
		}
		if err := s.DeleteProvider(r.Context(), wsID, provID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "provider not found")
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, "delete_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

func (s *Store) handleDeleteCapability(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		capID, err := uuid.Parse(chi.URLParam(r, "capabilityId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid capabilityId")
			return
		}
		wsID, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM capabilities WHERE id = $1`, capID, "capability not found")
		if !ok {
			return
		}
		if _, ok := s.requireProvidersAccess(w, r, authSvc, wsID); !ok {
			return
		}
		if err := s.DeleteCapability(r.Context(), wsID, capID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "capability not found")
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, "delete_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

func (s *Store) handleMergeCapabilities(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			SourceCapabilityID string `json:"source_capability_id"`
			TargetCapabilityID string `json:"target_capability_id"`
		}
		if err := httpx.DecodeJSON(w, r, &body); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		srcID, err := uuid.Parse(body.SourceCapabilityID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid source_capability_id")
			return
		}
		tgtID, err := uuid.Parse(body.TargetCapabilityID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid target_capability_id")
			return
		}
		wsID, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM capabilities WHERE id = $1`, srcID, "source capability not found")
		if !ok {
			return
		}
		if _, ok := s.requireProvidersAccess(w, r, authSvc, wsID); !ok {
			return
		}
		tgtWS, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM capabilities WHERE id = $1`, tgtID, "target capability not found")
		if !ok {
			return
		}
		if tgtWS != wsID {
			httpx.WriteError(w, http.StatusForbidden, "forbidden", "capabilities belong to different workspaces")
			return
		}
		moved, err := s.MergeCapabilities(r.Context(), wsID, srcID, tgtID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "merge_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "moved_routes": moved})
	}
}

func (s *Store) handleListRoutes(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		wsID, err := auth.ResolveTargetWorkspace(r, p, r.URL.Query().Get("workspace_id"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		if _, ok := s.requireProvidersAccess(w, r, authSvc, wsID); !ok {
			return
		}
		items, err := s.ListRoutes(r.Context(), wsID)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"routes": items})
	}
}

func (s *Store) handleUpdateProvider(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		provID, err := uuid.Parse(chi.URLParam(r, "providerId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid providerId")
			return
		}
		wsID, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM providers WHERE id = $1`, provID, "provider not found")
		if !ok {
			return
		}
		if _, ok := s.requireProvidersAccess(w, r, authSvc, wsID); !ok {
			return
		}
		var body struct {
			Slug                *string                   `json:"slug"`
			Name                *string                   `json:"name"`
			BaseURL             *string                   `json:"base_url"`
			IsEnabled           *bool                     `json:"is_enabled"`
			APIKey              *string                   `json:"api_key"`
			AddCredentials      []ProviderCredentialInput `json:"add_credentials"`
			RemoveCredentialIDs []uuid.UUID               `json:"remove_credential_ids"`
		}
		if err := httpx.DecodeJSON(w, r, &body); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		item, err := s.UpdateProvider(r.Context(), wsID, provID, UpdateProviderInput{
			Slug:                body.Slug,
			Name:                body.Name,
			BaseURL:             body.BaseURL,
			IsEnabled:           body.IsEnabled,
			APIKey:              body.APIKey,
			AddCredentials:      body.AddCredentials,
			RemoveCredentialIDs: body.RemoveCredentialIDs,
		})
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "providers_workspace_id_slug_key" {
				httpx.WriteError(w, http.StatusConflict, "provider_slug_conflict", "this supplier slug is already in use")
				return
			}
			if errors.Is(err, pgx.ErrNoRows) {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "provider not found")
				return
			}
			httpx.WriteError(w, http.StatusBadRequest, "update_provider_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, item)
	}
}

func (s *Store) handleUpdateCapability(authSvc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		capID, err := uuid.Parse(chi.URLParam(r, "capabilityId"))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid capabilityId")
			return
		}
		wsID, ok := s.workspaceForTableID(w, r, `SELECT workspace_id FROM capabilities WHERE id = $1`, capID, "capability not found")
		if !ok {
			return
		}
		if _, ok := s.requireProvidersAccess(w, r, authSvc, wsID); !ok {
			return
		}
		rawBytes, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		var rawMap map[string]json.RawMessage
		if err := json.Unmarshal(rawBytes, &rawMap); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		var body struct {
			Slug                   *string `json:"slug"`
			Name                   *string `json:"name"`
			Description            *string `json:"description"`
			InputPriceNanoUSD      *int64  `json:"input_price_nano_usd"`
			OutputPriceNanoUSD     *int64  `json:"output_price_nano_usd"`
			CacheReadPriceNanoUSD  *int64  `json:"cache_read_price_nano_usd"`
			CacheWritePriceNanoUSD *int64  `json:"cache_write_price_nano_usd"`
			HTTPMethod             *string `json:"http_method"`
			UnitPriceNanoUSD       *int64  `json:"unit_price_nano_usd"`
			ProcurementNanoUSD     *int64  `json:"procurement_nano_usd"`
			RoutingStrategy        *string `json:"routing_strategy"`
			SoloAutoTier           *int    `json:"solo_auto_tier"`
			SoloAutoTiers          []int   `json:"solo_auto_tiers"`
			IsEnabled              *bool   `json:"is_enabled"`
		}
		if err := json.Unmarshal(rawBytes, &body); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}

		clearTier := false
		if rawTier, has := rawMap["solo_auto_tier"]; has && string(rawTier) == "null" {
			clearTier = true
		}
		_, setTiers := rawMap["solo_auto_tiers"]

		item, err := s.UpdateCapability(r.Context(), wsID, capID, UpdateCapabilityInput{
			HTTPMethod:             body.HTTPMethod,
			Slug:                   body.Slug,
			Name:                   body.Name,
			Description:            body.Description,
			InputPriceNanoUSD:      body.InputPriceNanoUSD,
			OutputPriceNanoUSD:     body.OutputPriceNanoUSD,
			CacheReadPriceNanoUSD:  body.CacheReadPriceNanoUSD,
			CacheWritePriceNanoUSD: body.CacheWritePriceNanoUSD,
			UnitPriceNanoUSD:       body.UnitPriceNanoUSD,
			ProcurementNanoUSD:     body.ProcurementNanoUSD,
			RoutingStrategy:        body.RoutingStrategy,
			SoloAutoTier:           body.SoloAutoTier,
			ClearSoloAutoTier:      clearTier,
			SoloAutoTiers:          body.SoloAutoTiers,
			SetSoloAutoTiers:       setTiers,
			IsEnabled:              body.IsEnabled,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "capability not found")
				return
			}
			httpx.WriteError(w, http.StatusBadRequest, "update_capability_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, item)
	}
}

func (s *Store) handlePortalCapabilities(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	rows, err := s.pool.Query(r.Context(), `
		SELECT c.id, c.kind, c.slug, c.name, c.description, c.pricing_unit,
			c.input_price_nano_usd, c.output_price_nano_usd, c.cache_read_price_nano_usd, c.cache_write_price_nano_usd,
			c.unit_price_nano_usd, c.solo_auto_tier, c.solo_auto_tiers, b.price_override, COALESCE(c.metadata->'provider_service'->>'adapter','')
		FROM capabilities c
		LEFT JOIN app_capability_bindings b ON b.capability_id = c.id AND b.app_id = $2
		WHERE c.workspace_id = $1
		  AND c.is_enabled = true
          AND ($3::text='' OR c.kind=$3 OR ($3='non_model' AND c.kind IN ('tool','mcp','agent')))
		  AND COALESCE(b.is_allowed, true) = true
		  AND EXISTS (
			SELECT 1 FROM capability_routes r
			JOIN providers pv ON pv.id = r.provider_id
			WHERE r.capability_id = c.id AND r.is_enabled = true AND pv.is_enabled = true
		  )
		ORDER BY c.kind ASC, c.solo_auto_tier ASC NULLS LAST, c.slug ASC
	`, p.WorkspaceID, p.AppID, r.URL.Query().Get("kind"))
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	defer rows.Close()

	type portalCap struct {
		Adapter                string    `json:"adapter,omitempty"`
		ID                     uuid.UUID `json:"id"`
		Kind                   string    `json:"kind"`
		Slug                   string    `json:"slug"`
		Name                   string    `json:"name"`
		Description            string    `json:"description"`
		PricingUnit            string    `json:"pricing_unit"`
		InputPriceNanoUSD      int64     `json:"input_price_nano_usd"`
		OutputPriceNanoUSD     int64     `json:"output_price_nano_usd"`
		CacheReadPriceNanoUSD  int64     `json:"cache_read_price_nano_usd"`
		CacheWritePriceNanoUSD int64     `json:"cache_write_price_nano_usd"`
		UnitPriceNanoUSD       int64     `json:"unit_price_nano_usd"`
		SoloAutoTier           *int      `json:"solo_auto_tier,omitempty"`
		SoloAutoTiers          []int     `json:"solo_auto_tiers"`
	}
	items := []portalCap{}
	hasTiered := false
	for rows.Next() {
		var (
			item          portalCap
			tiersDB       []int32
			priceOverride json.RawMessage
		)
		if err := rows.Scan(
			&item.ID, &item.Kind, &item.Slug, &item.Name, &item.Description, &item.PricingUnit,
			&item.InputPriceNanoUSD, &item.OutputPriceNanoUSD, &item.CacheReadPriceNanoUSD, &item.CacheWritePriceNanoUSD,
			&item.UnitPriceNanoUSD, &item.SoloAutoTier, &tiersDB, &priceOverride, &item.Adapter,
		); err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		tmp := Capability{
			InputPriceNanoUSD:      item.InputPriceNanoUSD,
			OutputPriceNanoUSD:     item.OutputPriceNanoUSD,
			CacheReadPriceNanoUSD:  item.CacheReadPriceNanoUSD,
			CacheWritePriceNanoUSD: item.CacheWritePriceNanoUSD,
			UnitPriceNanoUSD:       item.UnitPriceNanoUSD,
		}
		applyAppPriceOverride(&tmp, priceOverride)
		item.InputPriceNanoUSD = tmp.InputPriceNanoUSD
		item.OutputPriceNanoUSD = tmp.OutputPriceNanoUSD
		item.CacheReadPriceNanoUSD = tmp.CacheReadPriceNanoUSD
		item.CacheWritePriceNanoUSD = tmp.CacheWritePriceNanoUSD
		item.UnitPriceNanoUSD = tmp.UnitPriceNanoUSD
		item.SoloAutoTiers = int32SliceToInts(tiersDB, item.SoloAutoTier)
		if item.Kind == "model" && (len(item.SoloAutoTiers) > 0 || item.SoloAutoTier != nil) {
			hasTiered = true
		}
		items = append(items, item)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"capabilities":  items,
		"has_solo_auto": hasTiered,
	})
}
