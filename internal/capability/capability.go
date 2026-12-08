package capability

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JiugeLi/soloapi/internal/crypto"
	"github.com/JiugeLi/soloapi/internal/db"
)

var (
	ErrCapabilityNotFound = errors.New("capability not found")
	ErrAccessDenied       = errors.New("app is not authorized to invoke this capability")
	ErrNoAvailableRoutes  = errors.New("no healthy upstream routes available")
	ErrInvalidKind        = errors.New("capability kind must be model, tool, mcp, or agent")
)

const cacheTTL = 10 * time.Second

// ValidKinds lists supported capabilities (skill is deferred; workflow is managed by apps).
func IsValidKind(kind string) bool {
	switch kind {
	case "model", "tool", "mcp", "agent":
		return true
	default:
		return false
	}
}

// Provider represents an upstream provider (secret is never returned in public views).
type Provider struct {
	ID            uuid.UUID       `json:"id"`
	WorkspaceID   uuid.UUID       `json:"workspace_id"`
	Slug          string          `json:"slug"`
	Name          string          `json:"name"`
	Protocol      string          `json:"protocol"`
	BaseURL       string          `json:"base_url"`
	IsEnabled     bool            `json:"is_enabled"`
	HealthStatus  string          `json:"health_status"`
	CooldownUntil *time.Time      `json:"cooldown_until,omitempty"`
	Config        json.RawMessage `json:"config"`
	HasSecret     bool            `json:"has_secret"`
	CreatedAt     time.Time       `json:"created_at"`
}

// Capability represents a unified model, tool, mcp, or agent definition.
type Capability struct {
	ID                  uuid.UUID       `json:"id"`
	WorkspaceID         uuid.UUID       `json:"workspace_id"`
	Kind                string          `json:"kind"`
	Slug                string          `json:"slug"`
	Name                string          `json:"name"`
	Description         string          `json:"description"`
	PricingUnit         string          `json:"pricing_unit"`
	InputPriceNanoUSD   int64           `json:"input_price_nano_usd"`
	OutputPriceNanoUSD  int64           `json:"output_price_nano_usd"`
	UnitPriceNanoUSD    int64           `json:"unit_price_nano_usd"`
	ProcurementNanoUSD  int64           `json:"procurement_nano_usd"`
	SoloAutoTier        *int            `json:"solo_auto_tier,omitempty"`
	IsEnabled           bool            `json:"is_enabled"`
	Metadata            json.RawMessage `json:"metadata"`
	CreatedAt           time.Time       `json:"created_at"`
}

// RouteCandidate represents a prioritized upstream target with decrypted API credential.
type RouteCandidate struct {
	RouteID       uuid.UUID
	ProviderID    uuid.UUID
	ProviderSlug  string
	Protocol      string
	BaseURL       string
	UpstreamModel string
	UpstreamPath  string
	Priority      int
	Weight        int
	APIKey        string
}

// ResolvedTarget bundles capability pricing/binding limits with ordered healthy candidate routes.
type ResolvedTarget struct {
	Capability Capability
	RPMLimit   *int
	Candidates []RouteCandidate
}

type cachedTarget struct {
	target    ResolvedTarget
	expiresAt time.Time
}

type cachedModels struct {
	models    []Capability
	expiresAt time.Time
}

// Store manages providers, encrypted credentials, capabilities, routes, app bindings,
// L1 in-memory route caching, and provider cooldown state.
type Store struct {
	pool      *pgxpool.Pool
	masterKey []byte

	mu         sync.RWMutex
	routeCache map[string]cachedTarget
	modelCache map[uuid.UUID]cachedModels
	cooldowns  map[uuid.UUID]time.Time
}

// NewStore creates a capability Store.
func NewStore(pool *pgxpool.Pool, masterKey []byte) *Store {
	return &Store{
		pool:       pool,
		masterKey:  masterKey,
		routeCache: make(map[string]cachedTarget),
		modelCache: make(map[uuid.UUID]cachedModels),
		cooldowns:  make(map[uuid.UUID]time.Time),
	}
}

func (s *Store) invalidateCache() {
	s.mu.Lock()
	s.routeCache = make(map[string]cachedTarget)
	s.modelCache = make(map[uuid.UUID]cachedModels)
	s.mu.Unlock()
}

// CreateProviderInput defines parameters to register an upstream provider and optional secret.
type CreateProviderInput struct {
	WorkspaceID uuid.UUID
	Slug        string
	Name        string
	Protocol    string
	BaseURL     string
	APIKey      string
	Config      map[string]any
}

// CreateProvider creates a provider and encrypts its API credential with AES-256-GCM.
func (s *Store) CreateProvider(ctx context.Context, in CreateProviderInput) (Provider, error) {
	slug := strings.ToLower(strings.TrimSpace(in.Slug))
	name := strings.TrimSpace(in.Name)
	proto := strings.ToLower(strings.TrimSpace(in.Protocol))
	baseURL := strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
	if slug == "" || name == "" || proto == "" || baseURL == "" {
		return Provider{}, errors.New("slug, name, protocol, and base_url are required")
	}

	cfgBytes := []byte("{}")
	if len(in.Config) > 0 {
		b, err := json.Marshal(in.Config)
		if err != nil {
			return Provider{}, fmt.Errorf("marshal config: %w", err)
		}
		cfgBytes = b
	}

	var p Provider
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		providerID := uuid.New()
		err := tx.QueryRow(ctx, `
			INSERT INTO providers (id, workspace_id, slug, name, protocol, base_url, config)
			VALUES ($1,$2,$3,$4,$5,$6,$7)
			RETURNING id, workspace_id, slug, name, protocol, base_url, is_enabled, health_status, cooldown_until, config, created_at
		`, providerID, in.WorkspaceID, slug, name, proto, baseURL, cfgBytes).Scan(
			&p.ID, &p.WorkspaceID, &p.Slug, &p.Name, &p.Protocol, &p.BaseURL,
			&p.IsEnabled, &p.HealthStatus, &p.CooldownUntil, &p.Config, &p.CreatedAt,
		)
		if err != nil {
			return fmt.Errorf("insert provider: %w", err)
		}

		if in.APIKey != "" {
			aad := credentialAAD(in.WorkspaceID, providerID)
			ct, nonce, err := crypto.EncryptAESGCM(s.masterKey, []byte(in.APIKey), aad)
			if err != nil {
				return fmt.Errorf("encrypt credential: %w", err)
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO provider_credentials (id, provider_id, workspace_id, encrypted_secret, nonce)
				VALUES ($1,$2,$3,$4,$5)
			`, uuid.New(), providerID, in.WorkspaceID, ct, nonce); err != nil {
				return fmt.Errorf("insert credential: %w", err)
			}
			p.HasSecret = true
		}
		return nil
	})
	if err == nil {
		s.invalidateCache()
	}
	return p, err
}

// ListProviders returns providers in a workspace without exposing decrypted secrets.
func (s *Store) ListProviders(ctx context.Context, workspaceID uuid.UUID) ([]Provider, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT p.id, p.workspace_id, p.slug, p.name, p.protocol, p.base_url,
			p.is_enabled, p.health_status, p.cooldown_until, p.config, p.created_at,
			EXISTS(SELECT 1 FROM provider_credentials c WHERE c.provider_id = p.id AND c.is_active = true)
		FROM providers p
		WHERE p.workspace_id = $1
		ORDER BY p.created_at DESC
	`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list providers: %w", err)
	}
	defer rows.Close()

	out := []Provider{}
	for rows.Next() {
		var p Provider
		if err := rows.Scan(
			&p.ID, &p.WorkspaceID, &p.Slug, &p.Name, &p.Protocol, &p.BaseURL,
			&p.IsEnabled, &p.HealthStatus, &p.CooldownUntil, &p.Config, &p.CreatedAt, &p.HasSecret,
		); err != nil {
			return nil, fmt.Errorf("scan provider: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// CreateCapabilityInput creates a unified capability record.
type CreateCapabilityInput struct {
	WorkspaceID        uuid.UUID
	Kind               string
	Slug               string
	Name               string
	Description        string
	PricingUnit        string
	InputPriceNanoUSD  int64
	OutputPriceNanoUSD int64
	UnitPriceNanoUSD   int64
	ProcurementNanoUSD int64
	SoloAutoTier       *int
	Metadata           map[string]any
}

// CreateCapability inserts a capability definition (model/tool/mcp/agent).
func (s *Store) CreateCapability(ctx context.Context, in CreateCapabilityInput) (Capability, error) {
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	if !IsValidKind(kind) {
		return Capability{}, ErrInvalidKind
	}
	slug := strings.TrimSpace(in.Slug)
	name := strings.TrimSpace(in.Name)
	if slug == "" || name == "" {
		return Capability{}, errors.New("slug and name are required")
	}
	if in.PricingUnit == "" {
		if kind == "model" {
			in.PricingUnit = "token"
		} else {
			in.PricingUnit = "request"
		}
	}
	metaBytes := []byte("{}")
	if len(in.Metadata) > 0 {
		b, err := json.Marshal(in.Metadata)
		if err != nil {
			return Capability{}, err
		}
		metaBytes = b
	}

	var capItem Capability
	err := s.pool.QueryRow(ctx, `
		INSERT INTO capabilities (
			id, workspace_id, kind, slug, name, description, pricing_unit,
			input_price_nano_usd, output_price_nano_usd, unit_price_nano_usd,
			procurement_nano_usd, solo_auto_tier, metadata
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		RETURNING id, workspace_id, kind, slug, name, description, pricing_unit,
			input_price_nano_usd, output_price_nano_usd, unit_price_nano_usd,
			procurement_nano_usd, solo_auto_tier, is_enabled, metadata, created_at
	`, uuid.New(), in.WorkspaceID, kind, slug, name, in.Description, in.PricingUnit,
		in.InputPriceNanoUSD, in.OutputPriceNanoUSD, in.UnitPriceNanoUSD,
		in.ProcurementNanoUSD, in.SoloAutoTier, metaBytes,
	).Scan(
		&capItem.ID, &capItem.WorkspaceID, &capItem.Kind, &capItem.Slug, &capItem.Name,
		&capItem.Description, &capItem.PricingUnit, &capItem.InputPriceNanoUSD,
		&capItem.OutputPriceNanoUSD, &capItem.UnitPriceNanoUSD, &capItem.ProcurementNanoUSD,
		&capItem.SoloAutoTier, &capItem.IsEnabled, &capItem.Metadata, &capItem.CreatedAt,
	)
	if err == nil {
		s.invalidateCache()
	}
	return capItem, err
}

// ListCapabilities returns capabilities in a workspace, optionally filtered by kind.
func (s *Store) ListCapabilities(ctx context.Context, workspaceID uuid.UUID, kind string) ([]Capability, error) {
	var kindPtr *string
	if kind != "" {
		k := strings.ToLower(strings.TrimSpace(kind))
		kindPtr = &k
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, workspace_id, kind, slug, name, description, pricing_unit,
			input_price_nano_usd, output_price_nano_usd, unit_price_nano_usd,
			procurement_nano_usd, solo_auto_tier, is_enabled, metadata, created_at
		FROM capabilities
		WHERE workspace_id = $1 AND ($2::text IS NULL OR kind = $2)
		ORDER BY kind ASC, slug ASC
	`, workspaceID, kindPtr)
	if err != nil {
		return nil, fmt.Errorf("list capabilities: %w", err)
	}
	defer rows.Close()

	out := []Capability{}
	for rows.Next() {
		var c Capability
		if err := rows.Scan(
			&c.ID, &c.WorkspaceID, &c.Kind, &c.Slug, &c.Name, &c.Description,
			&c.PricingUnit, &c.InputPriceNanoUSD, &c.OutputPriceNanoUSD,
			&c.UnitPriceNanoUSD, &c.ProcurementNanoUSD, &c.SoloAutoTier,
			&c.IsEnabled, &c.Metadata, &c.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan capability: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CreateRoute binds a capability to an upstream provider with priority and weight.
func (s *Store) CreateRoute(ctx context.Context, capabilityID, providerID uuid.UUID, upstreamModel, upstreamPath string, priority, weight int) (uuid.UUID, error) {
	if priority <= 0 {
		priority = 100
	}
	if weight <= 0 {
		weight = 100
	}
	id := uuid.New()
	_, err := s.pool.Exec(ctx, `
		INSERT INTO capability_routes (id, capability_id, provider_id, upstream_model, upstream_path, priority, weight)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
	`, id, capabilityID, providerID, upstreamModel, upstreamPath, priority, weight)
	if err == nil {
		s.invalidateCache()
	}
	return id, err
}

// SetAppBinding configures allow/deny and RPM overrides for an App + Capability pair.
func (s *Store) SetAppBinding(ctx context.Context, appID, capabilityID uuid.UUID, isAllowed bool, rpmLimit *int) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO app_capability_bindings (id, app_id, capability_id, is_allowed, rpm_limit)
		VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (app_id, capability_id) DO UPDATE
		SET is_allowed = EXCLUDED.is_allowed, rpm_limit = EXCLUDED.rpm_limit
	`, uuid.New(), appID, capabilityID, isAllowed, rpmLimit)
	if err == nil {
		s.invalidateCache()
	}
	return err
}

// ListSoloAutoModels returns enabled model capabilities for an app that have a solo_auto_tier assigned.
func (s *Store) ListSoloAutoModels(ctx context.Context, workspaceID, appID uuid.UUID) ([]Capability, error) {
	s.mu.RLock()
	if cached, ok := s.modelCache[appID]; ok && time.Now().Before(cached.expiresAt) {
		s.mu.RUnlock()
		return cached.models, nil
	}
	s.mu.RUnlock()

	rows, err := s.pool.Query(ctx, `
		SELECT c.id, c.workspace_id, c.kind, c.slug, c.name, c.description, c.pricing_unit,
			c.input_price_nano_usd, c.output_price_nano_usd, c.unit_price_nano_usd,
			c.procurement_nano_usd, c.solo_auto_tier, c.is_enabled, c.metadata, c.created_at
		FROM capabilities c
		LEFT JOIN app_capability_bindings b ON b.capability_id = c.id AND b.app_id = $2
		WHERE c.workspace_id = $1
		  AND c.kind = 'model'
		  AND c.is_enabled = true
		  AND COALESCE(b.is_allowed, true) = true
		  AND EXISTS (
			SELECT 1 FROM capability_routes r
			JOIN providers p ON p.id = r.provider_id
			WHERE r.capability_id = c.id AND r.is_enabled = true AND p.is_enabled = true
		  )
		ORDER BY c.solo_auto_tier ASC NULLS LAST, c.slug ASC
	`, workspaceID, appID)
	if err != nil {
		return nil, fmt.Errorf("list app models: %w", err)
	}
	defer rows.Close()

	models := []Capability{}
	for rows.Next() {
		var c Capability
		if err := rows.Scan(
			&c.ID, &c.WorkspaceID, &c.Kind, &c.Slug, &c.Name, &c.Description,
			&c.PricingUnit, &c.InputPriceNanoUSD, &c.OutputPriceNanoUSD,
			&c.UnitPriceNanoUSD, &c.ProcurementNanoUSD, &c.SoloAutoTier,
			&c.IsEnabled, &c.Metadata, &c.CreatedAt,
		); err != nil {
			return nil, err
		}
		models = append(models, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	s.mu.Lock()
	s.modelCache[appID] = cachedModels{models: models, expiresAt: time.Now().Add(cacheTTL)}
	s.mu.Unlock()
	return models, nil
}

// ResolveRoutes loads the capability, checks app access binding, and returns healthy upstream routes.
// Uses L1 cache for DB lookups and filters out providers in active cooldown.
func (s *Store) ResolveRoutes(ctx context.Context, workspaceID, appID uuid.UUID, kind, slug string) (ResolvedTarget, error) {
	cacheKey := fmt.Sprintf("%s:%s:%s:%s", workspaceID, appID, kind, slug)

	var target ResolvedTarget
	s.mu.RLock()
	cached, ok := s.routeCache[cacheKey]
	s.mu.RUnlock()

	if ok && time.Now().Before(cached.expiresAt) {
		target = cached.target
	} else {
		var err error
		target, err = s.loadTargetFromDB(ctx, workspaceID, appID, kind, slug)
		if err != nil {
			return ResolvedTarget{}, err
		}
		s.mu.Lock()
		s.routeCache[cacheKey] = cachedTarget{target: target, expiresAt: time.Now().Add(cacheTTL)}
		s.mu.Unlock()
	}

	// Filter out providers currently in cooldown.
	now := time.Now()
	s.mu.RLock()
	healthy := make([]RouteCandidate, 0, len(target.Candidates))
	for _, c := range target.Candidates {
		if until, cooling := s.cooldowns[c.ProviderID]; cooling && now.Before(until) {
			continue
		}
		healthy = append(healthy, c)
	}
	s.mu.RUnlock()

	if len(healthy) == 0 {
		return ResolvedTarget{}, ErrNoAvailableRoutes
	}
	target.Candidates = healthy
	return target, nil
}

func (s *Store) loadTargetFromDB(ctx context.Context, workspaceID, appID uuid.UUID, kind, slug string) (ResolvedTarget, error) {
	var (
		c         Capability
		isAllowed *bool
		rpmLimit  *int
	)
	var kindArg *string
	if kind != "" {
		kindArg = &kind
	}

	err := s.pool.QueryRow(ctx, `
		SELECT c.id, c.workspace_id, c.kind, c.slug, c.name, c.description, c.pricing_unit,
			c.input_price_nano_usd, c.output_price_nano_usd, c.unit_price_nano_usd,
			c.procurement_nano_usd, c.solo_auto_tier, c.is_enabled, c.metadata, c.created_at,
			b.is_allowed, b.rpm_limit
		FROM capabilities c
		LEFT JOIN app_capability_bindings b ON b.capability_id = c.id AND b.app_id = $3
		WHERE c.workspace_id = $1
		  AND c.slug = $2
		  AND ($4::text IS NULL OR c.kind = $4)
		  AND c.is_enabled = true
		ORDER BY c.created_at ASC
		LIMIT 1
	`, workspaceID, slug, appID, kindArg).Scan(
		&c.ID, &c.WorkspaceID, &c.Kind, &c.Slug, &c.Name, &c.Description,
		&c.PricingUnit, &c.InputPriceNanoUSD, &c.OutputPriceNanoUSD,
		&c.UnitPriceNanoUSD, &c.ProcurementNanoUSD, &c.SoloAutoTier,
		&c.IsEnabled, &c.Metadata, &c.CreatedAt, &isAllowed, &rpmLimit,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ResolvedTarget{}, ErrCapabilityNotFound
		}
		return ResolvedTarget{}, fmt.Errorf("load capability: %w", err)
	}
	if isAllowed != nil && !*isAllowed {
		return ResolvedTarget{}, ErrAccessDenied
	}

	rows, err := s.pool.Query(ctx, `
		SELECT r.id, p.id, p.slug, p.protocol, p.base_url, r.upstream_model, r.upstream_path,
			r.priority, r.weight, pc.encrypted_secret, pc.nonce
		FROM capability_routes r
		JOIN providers p ON p.id = r.provider_id
		LEFT JOIN LATERAL (
			SELECT encrypted_secret, nonce
			FROM provider_credentials
			WHERE provider_id = p.id AND is_active = true
			ORDER BY weight DESC, created_at ASC
			LIMIT 1
		) pc ON true
		WHERE r.capability_id = $1
		  AND r.is_enabled = true
		  AND p.is_enabled = true
		  AND (p.cooldown_until IS NULL OR p.cooldown_until <= NOW())
		ORDER BY r.priority ASC, r.weight DESC
	`, c.ID)
	if err != nil {
		return ResolvedTarget{}, fmt.Errorf("load capability routes: %w", err)
	}
	defer rows.Close()

	candidates := []RouteCandidate{}
	for rows.Next() {
		var (
			rc    RouteCandidate
			enc   []byte
			nonce []byte
		)
		if err := rows.Scan(
			&rc.RouteID, &rc.ProviderID, &rc.ProviderSlug, &rc.Protocol, &rc.BaseURL,
			&rc.UpstreamModel, &rc.UpstreamPath, &rc.Priority, &rc.Weight, &enc, &nonce,
		); err != nil {
			return ResolvedTarget{}, fmt.Errorf("scan route: %w", err)
		}
		if len(enc) > 0 {
			plain, err := crypto.DecryptAESGCM(s.masterKey, enc, nonce, credentialAAD(workspaceID, rc.ProviderID))
			if err != nil {
				return ResolvedTarget{}, fmt.Errorf("decrypt provider credential: %w", err)
			}
			rc.APIKey = string(plain)
		}
		candidates = append(candidates, rc)
	}
	if err := rows.Err(); err != nil {
		return ResolvedTarget{}, err
	}
	if len(candidates) == 0 {
		return ResolvedTarget{}, ErrNoAvailableRoutes
	}

	return ResolvedTarget{
		Capability: c,
		RPMLimit:   rpmLimit,
		Candidates: candidates,
	}, nil
}

// MarkProviderCooldown places a failing provider into cooldown in memory and persists health status.
func (s *Store) MarkProviderCooldown(ctx context.Context, providerID uuid.UUID, d time.Duration) {
	until := time.Now().Add(d)
	s.mu.Lock()
	s.cooldowns[providerID] = until
	s.mu.Unlock()

	_, _ = s.pool.Exec(ctx, `
		UPDATE providers SET health_status = 'cooldown', cooldown_until = $2, updated_at = NOW()
		WHERE id = $1
	`, providerID, until)
}

// DeleteProvider removes a provider (cascading its credentials and routes) from a workspace.
func (s *Store) DeleteProvider(ctx context.Context, workspaceID, providerID uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM providers WHERE id = $1 AND workspace_id = $2`, providerID, workspaceID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	s.invalidateCache()
	return nil
}

// DeleteCapability removes a capability and its routes from a workspace.
func (s *Store) DeleteCapability(ctx context.Context, workspaceID, capID uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM capabilities WHERE id = $1 AND workspace_id = $2`, capID, workspaceID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	s.invalidateCache()
	return nil
}

// RouteView summarizes a capability-to-provider route binding for the admin console.
type RouteView struct {
	ID             uuid.UUID `json:"id"`
	CapabilityID   uuid.UUID `json:"capability_id"`
	CapabilityKind string    `json:"capability_kind"`
	CapabilitySlug string    `json:"capability_slug"`
	ProviderID     uuid.UUID `json:"provider_id"`
	ProviderSlug   string    `json:"provider_slug"`
	ProviderName   string    `json:"provider_name"`
	UpstreamModel  string    `json:"upstream_model"`
	UpstreamPath   string    `json:"upstream_path"`
	Priority       int       `json:"priority"`
	Weight         int       `json:"weight"`
	IsEnabled      bool      `json:"is_enabled"`
}

// ListRoutes returns all capability routes in a workspace.
func (s *Store) ListRoutes(ctx context.Context, workspaceID uuid.UUID) ([]RouteView, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT r.id, r.capability_id, c.kind, c.slug, r.provider_id, p.slug, p.name,
			r.upstream_model, r.upstream_path, r.priority, r.weight, r.is_enabled
		FROM capability_routes r
		JOIN capabilities c ON c.id = r.capability_id
		JOIN providers p ON p.id = r.provider_id
		WHERE c.workspace_id = $1
		ORDER BY c.kind ASC, c.slug ASC, r.priority ASC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []RouteView{}
	for rows.Next() {
		var rv RouteView
		if err := rows.Scan(
			&rv.ID, &rv.CapabilityID, &rv.CapabilityKind, &rv.CapabilitySlug,
			&rv.ProviderID, &rv.ProviderSlug, &rv.ProviderName,
			&rv.UpstreamModel, &rv.UpstreamPath, &rv.Priority, &rv.Weight, &rv.IsEnabled,
		); err != nil {
			return nil, err
		}
		out = append(out, rv)
	}
	return out, rows.Err()
}

// ProviderTestResult holds the outcome of probing an upstream provider.
type ProviderTestResult struct {
	OK         bool     `json:"ok"`
	StatusCode int      `json:"status_code"`
	LatencyMS  int64    `json:"latency_ms"`
	Models     []string `json:"models"`
	Error      string   `json:"error,omitempty"`
}

// TestProvider decrypts the provider credential, probes upstream models/health, and resets cooldown if healthy.
func (s *Store) TestProvider(ctx context.Context, workspaceID, providerID uuid.UUID) (ProviderTestResult, error) {
	var (
		protocol string
		baseURL  string
		enc      []byte
		nonce    []byte
	)
	err := s.pool.QueryRow(ctx, `
		SELECT p.protocol, p.base_url, pc.encrypted_secret, pc.nonce
		FROM providers p
		LEFT JOIN LATERAL (
			SELECT encrypted_secret, nonce
			FROM provider_credentials
			WHERE provider_id = p.id AND is_active = true
			ORDER BY weight DESC, created_at ASC
			LIMIT 1
		) pc ON true
		WHERE p.id = $1 AND p.workspace_id = $2
	`, providerID, workspaceID).Scan(&protocol, &baseURL, &enc, &nonce)
	if err != nil {
		return ProviderTestResult{}, err
	}

	var apiKey string
	if len(enc) > 0 {
		plain, err := crypto.DecryptAESGCM(s.masterKey, enc, nonce, credentialAAD(workspaceID, providerID))
		if err != nil {
			return ProviderTestResult{}, fmt.Errorf("decrypt credential: %w", err)
		}
		apiKey = string(plain)
	}

	probeURL := strings.TrimRight(baseURL, "/")
	if protocol == "openai" || protocol == "anthropic" {
		if strings.HasSuffix(probeURL, "/v1") {
			probeURL += "/models"
		} else {
			probeURL += "/v1/models"
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return ProviderTestResult{OK: false, Error: err.Error()}, nil
	}
	if apiKey != "" {
		if protocol == "anthropic" {
			req.Header.Set("x-api-key", apiKey)
			req.Header.Set("anthropic-version", "2023-06-01")
		} else {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
	}

	start := time.Now()
	client := &http.Client{Timeout: 12 * time.Second}
	resp, err := client.Do(req)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		return ProviderTestResult{OK: false, LatencyMS: latency, Models: []string{}, Error: err.Error()}, nil
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	res := ProviderTestResult{
		OK:         resp.StatusCode >= 200 && resp.StatusCode < 300,
		StatusCode: resp.StatusCode,
		LatencyMS:  latency,
		Models:     []string{},
	}

	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &parsed) == nil {
		for _, item := range parsed.Data {
			if item.ID != "" {
				res.Models = append(res.Models, item.ID)
			}
		}
	}

	if !res.OK {
		res.Error = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		if len(res.Error) > 300 {
			res.Error = res.Error[:300]
		}
		return res, nil
	}

	s.mu.Lock()
	delete(s.cooldowns, providerID)
	s.mu.Unlock()
	_, _ = s.pool.Exec(ctx, `UPDATE providers SET health_status = 'healthy', cooldown_until = NULL, updated_at = NOW() WHERE id = $1`, providerID)
	return res, nil
}

// UpdateProviderInput defines mutable fields on a provider (APIKey non-nil rotates credential).
type UpdateProviderInput struct {
	Name      *string
	BaseURL   *string
	IsEnabled *bool
	APIKey    *string
}

// UpdateProvider updates provider metadata/status and optionally rotates its encrypted API key.
func (s *Store) UpdateProvider(ctx context.Context, workspaceID, providerID uuid.UUID, in UpdateProviderInput) (Provider, error) {
	var p Provider
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var baseURL *string
		if in.BaseURL != nil {
			trimmed := strings.TrimRight(strings.TrimSpace(*in.BaseURL), "/")
			baseURL = &trimmed
		}
		err := tx.QueryRow(ctx, `
			UPDATE providers
			SET
				name = COALESCE(NULLIF(TRIM($3), ''), name),
				base_url = COALESCE(NULLIF($4, ''), base_url),
				is_enabled = COALESCE($5, is_enabled),
				updated_at = NOW()
			WHERE id = $1 AND workspace_id = $2
			RETURNING id, workspace_id, slug, name, protocol, base_url, is_enabled, health_status, cooldown_until, config, created_at
		`, providerID, workspaceID, in.Name, baseURL, in.IsEnabled).Scan(
			&p.ID, &p.WorkspaceID, &p.Slug, &p.Name, &p.Protocol, &p.BaseURL,
			&p.IsEnabled, &p.HealthStatus, &p.CooldownUntil, &p.Config, &p.CreatedAt,
		)
		if err != nil {
			return err
		}

		if in.APIKey != nil && strings.TrimSpace(*in.APIKey) != "" {
			aad := credentialAAD(workspaceID, providerID)
			ct, nonce, err := crypto.EncryptAESGCM(s.masterKey, []byte(strings.TrimSpace(*in.APIKey)), aad)
			if err != nil {
				return fmt.Errorf("encrypt credential: %w", err)
			}
			if _, err := tx.Exec(ctx, `UPDATE provider_credentials SET is_active = false WHERE provider_id = $1`, providerID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO provider_credentials (id, provider_id, workspace_id, encrypted_secret, nonce)
				VALUES ($1,$2,$3,$4,$5)
			`, uuid.New(), providerID, workspaceID, ct, nonce); err != nil {
				return err
			}
			p.HasSecret = true
		} else {
			_ = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM provider_credentials WHERE provider_id = $1 AND is_active = true)`, providerID).Scan(&p.HasSecret)
		}
		return nil
	})
	if err == nil {
		s.invalidateCache()
	}
	return p, err
}

// UpdateCapabilityInput defines mutable capability pricing, routing tier, and status fields.
type UpdateCapabilityInput struct {
	Name               *string
	Description        *string
	InputPriceNanoUSD  *int64
	OutputPriceNanoUSD *int64
	UnitPriceNanoUSD   *int64
	ProcurementNanoUSD *int64
	SoloAutoTier       *int
	ClearSoloAutoTier  bool
	IsEnabled          *bool
}

// UpdateCapability updates capability pricing, solo-auto tier, and enable status.
func (s *Store) UpdateCapability(ctx context.Context, workspaceID, capID uuid.UUID, in UpdateCapabilityInput) (Capability, error) {
	var c Capability
	err := s.pool.QueryRow(ctx, `
		UPDATE capabilities
		SET
			name = COALESCE(NULLIF(TRIM($3), ''), name),
			description = COALESCE($4, description),
			input_price_nano_usd = COALESCE($5, input_price_nano_usd),
			output_price_nano_usd = COALESCE($6, output_price_nano_usd),
			unit_price_nano_usd = COALESCE($7, unit_price_nano_usd),
			procurement_nano_usd = COALESCE($8, procurement_nano_usd),
			solo_auto_tier = CASE WHEN $9::boolean THEN NULL ELSE COALESCE($10, solo_auto_tier) END,
			is_enabled = COALESCE($11, is_enabled),
			updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2
		RETURNING id, workspace_id, kind, slug, name, description, pricing_unit,
			input_price_nano_usd, output_price_nano_usd, unit_price_nano_usd,
			procurement_nano_usd, solo_auto_tier, is_enabled, metadata, created_at
	`, capID, workspaceID, in.Name, in.Description,
		in.InputPriceNanoUSD, in.OutputPriceNanoUSD, in.UnitPriceNanoUSD,
		in.ProcurementNanoUSD, in.ClearSoloAutoTier, in.SoloAutoTier, in.IsEnabled,
	).Scan(
		&c.ID, &c.WorkspaceID, &c.Kind, &c.Slug, &c.Name, &c.Description,
		&c.PricingUnit, &c.InputPriceNanoUSD, &c.OutputPriceNanoUSD,
		&c.UnitPriceNanoUSD, &c.ProcurementNanoUSD, &c.SoloAutoTier,
		&c.IsEnabled, &c.Metadata, &c.CreatedAt,
	)
	if err == nil {
		s.invalidateCache()
	}
	return c, err
}

func credentialAAD(workspaceID, providerID uuid.UUID) []byte {
	return []byte(workspaceID.String() + ":" + providerID.String())
}
