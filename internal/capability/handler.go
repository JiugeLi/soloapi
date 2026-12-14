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
		pr.Use(auth.RequireSystemPermission("providers:manage"))

		pr.Get("/api/v1/providers", s.handleListProviders)
		pr.Post("/api/v1/providers", s.handleCreateProvider)
		pr.Patch("/api/v1/providers/{providerId}", s.handleUpdateProvider)
		pr.Post("/api/v1/providers/{providerId}/test", s.handleTestProvider)
		pr.Delete("/api/v1/providers/{providerId}", s.handleDeleteProvider)

		pr.Get("/api/v1/capabilities", s.handleListCapabilities)
		pr.Post("/api/v1/capabilities", s.handleCreateCapability)
		pr.Post("/api/v1/capabilities/merge", s.handleMergeCapabilities)
		pr.Patch("/api/v1/capabilities/{capabilityId}", s.handleUpdateCapability)
		pr.Delete("/api/v1/capabilities/{capabilityId}", s.handleDeleteCapability)

		pr.Get("/api/v1/routes", s.handleListRoutes)
		pr.Post("/api/v1/capabilities/{capabilityId}/routes", s.handleCreateRoute)
		pr.Patch("/api/v1/routes/{routeId}", s.handleUpdateRoute)
		pr.Delete("/api/v1/routes/{routeId}", s.handleDeleteRoute)
		pr.Put("/api/v1/apps/{appId}/capabilities/{capabilityId}", s.handleSetAppBinding)
	})
}

func (s *Store) handleListProviders(w http.ResponseWriter, r *http.Request) {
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
	items, err := s.ListProviders(r.Context(), wsID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"providers": items})
}

func (s *Store) handleCreateProvider(w http.ResponseWriter, r *http.Request) {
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
	wsID := p.WorkspaceID
	if body.WorkspaceID != "" {
		parsed, err := uuid.Parse(body.WorkspaceID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}
		wsID = parsed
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

func (s *Store) handleListCapabilities(w http.ResponseWriter, r *http.Request) {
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
	items, err := s.ListCapabilities(r.Context(), wsID, r.URL.Query().Get("kind"))
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"capabilities": items})
}

func (s *Store) handleCreateCapability(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var body struct {
		WorkspaceID            string         `json:"workspace_id"`
		Kind                   string         `json:"kind"`
		Slug                   string         `json:"slug"`
		Name                   string         `json:"name"`
		Description            string         `json:"description"`
		PricingUnit            string         `json:"pricing_unit"`
		InputPriceNanoUSD      int64          `json:"input_price_nano_usd"`
		OutputPriceNanoUSD     int64          `json:"output_price_nano_usd"`
		CacheReadPriceNanoUSD  int64          `json:"cache_read_price_nano_usd"`
		CacheWritePriceNanoUSD int64          `json:"cache_write_price_nano_usd"`
		UnitPriceNanoUSD       int64          `json:"unit_price_nano_usd"`
		ProcurementNanoUSD     int64          `json:"procurement_nano_usd"`
		RoutingStrategy        string         `json:"routing_strategy"`
		SoloAutoTier           *int           `json:"solo_auto_tier"`
		SoloAutoTiers          []int          `json:"solo_auto_tiers"`
		Metadata               map[string]any `json:"metadata"`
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
	item, err := s.CreateCapability(r.Context(), CreateCapabilityInput{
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

func (s *Store) handleCreateRoute(w http.ResponseWriter, r *http.Request) {
	capID, err := uuid.Parse(chi.URLParam(r, "capabilityId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid capabilityId")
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

func (s *Store) handleUpdateRoute(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	routeID, err := uuid.Parse(chi.URLParam(r, "routeId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid routeId")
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
	if err := s.UpdateRoute(r.Context(), p.WorkspaceID, routeID, UpdateRouteInput{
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

func (s *Store) handleDeleteRoute(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	routeID, err := uuid.Parse(chi.URLParam(r, "routeId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid routeId")
		return
	}
	if err := s.DeleteRoute(r.Context(), p.WorkspaceID, routeID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.WriteError(w, http.StatusNotFound, "not_found", "route not found")
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "delete_route_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Store) handleSetAppBinding(w http.ResponseWriter, r *http.Request) {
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
	var body struct {
		IsAllowed bool `json:"is_allowed"`
		RPMLimit  *int `json:"rpm_limit"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.SetAppBinding(r.Context(), appID, capID, body.IsAllowed, body.RPMLimit); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "binding_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Store) handleTestProvider(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	provID, err := uuid.Parse(chi.URLParam(r, "providerId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid providerId")
		return
	}
	res, err := s.TestProvider(r.Context(), p.WorkspaceID, provID)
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

func (s *Store) handleDeleteProvider(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	provID, err := uuid.Parse(chi.URLParam(r, "providerId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid providerId")
		return
	}
	if err := s.DeleteProvider(r.Context(), p.WorkspaceID, provID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.WriteError(w, http.StatusNotFound, "not_found", "provider not found")
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "delete_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Store) handleDeleteCapability(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	capID, err := uuid.Parse(chi.URLParam(r, "capabilityId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid capabilityId")
		return
	}
	if err := s.DeleteCapability(r.Context(), p.WorkspaceID, capID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.WriteError(w, http.StatusNotFound, "not_found", "capability not found")
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "delete_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Store) handleMergeCapabilities(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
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
	moved, err := s.MergeCapabilities(r.Context(), p.WorkspaceID, srcID, tgtID)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "merge_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "moved_routes": moved})
}

func (s *Store) handleListRoutes(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	items, err := s.ListRoutes(r.Context(), p.WorkspaceID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"routes": items})
}

func (s *Store) handleUpdateProvider(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	provID, err := uuid.Parse(chi.URLParam(r, "providerId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid providerId")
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
	item, err := s.UpdateProvider(r.Context(), p.WorkspaceID, provID, UpdateProviderInput{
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

func (s *Store) handleUpdateCapability(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	capID, err := uuid.Parse(chi.URLParam(r, "capabilityId"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "bad_request", "invalid capabilityId")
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

	item, err := s.UpdateCapability(r.Context(), p.WorkspaceID, capID, UpdateCapabilityInput{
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

func (s *Store) handlePortalCapabilities(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	rows, err := s.pool.Query(r.Context(), `
		SELECT c.id, c.kind, c.slug, c.name, c.description, c.pricing_unit,
			c.input_price_nano_usd, c.output_price_nano_usd, c.cache_read_price_nano_usd, c.cache_write_price_nano_usd,
			c.unit_price_nano_usd, c.solo_auto_tier, c.solo_auto_tiers
		FROM capabilities c
		LEFT JOIN app_capability_bindings b ON b.capability_id = c.id AND b.app_id = $2
		WHERE c.workspace_id = $1
		  AND c.is_enabled = true
		  AND COALESCE(b.is_allowed, true) = true
		  AND EXISTS (
			SELECT 1 FROM capability_routes r
			JOIN providers pv ON pv.id = r.provider_id
			WHERE r.capability_id = c.id AND r.is_enabled = true AND pv.is_enabled = true
		  )
		ORDER BY c.kind ASC, c.solo_auto_tier ASC NULLS LAST, c.slug ASC
	`, p.WorkspaceID, p.AppID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	defer rows.Close()

	type portalCap struct {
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
		var item portalCap
		var tiersDB []int32
		if err := rows.Scan(
			&item.ID, &item.Kind, &item.Slug, &item.Name, &item.Description, &item.PricingUnit,
			&item.InputPriceNanoUSD, &item.OutputPriceNanoUSD, &item.CacheReadPriceNanoUSD, &item.CacheWritePriceNanoUSD,
			&item.UnitPriceNanoUSD, &item.SoloAutoTier, &tiersDB,
		); err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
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
