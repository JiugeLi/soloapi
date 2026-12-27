package capability

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/internal/httpx"
	"github.com/JiugeLi/soloapi/internal/redisx"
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

// IsValidRoutingStrategy reports whether s is a supported multi-provider routing strategy.
func IsValidRoutingStrategy(s string) bool {
	switch s {
	case "priority", "price_first", "latency_first", "weighted_rr":
		return true
	default:
		return false
	}
}

func supportedProviderProtocol(p string) bool {
	switch p {
	case "openai", "openai_chat", "openai_responses", "http", "mcp":
		return true
	default:
		return false
	}
}

// IsValidUpstreamProtocol reports whether p is a supported upstream protocol setting.
func IsValidUpstreamProtocol(p string) bool {
	switch p {
	case "auto", "openai_chat", "openai_responses":
		return true
	default:
		return false
	}
}

// Provider represents an upstream provider (secret is never returned in public views).
type Provider struct {
	ID            uuid.UUID            `json:"id"`
	WorkspaceID   uuid.UUID            `json:"workspace_id"`
	Slug          string               `json:"slug"`
	Name          string               `json:"name"`
	Protocol      string               `json:"protocol"`
	BaseURL       string               `json:"base_url"`
	IsEnabled     bool                 `json:"is_enabled"`
	HealthStatus  string               `json:"health_status"`
	CooldownUntil *time.Time           `json:"cooldown_until,omitempty"`
	Config        json.RawMessage      `json:"config"`
	HasSecret     bool                 `json:"has_secret"`
	Credentials   []ProviderCredential `json:"credentials"`
	CreatedAt     time.Time            `json:"created_at"`
}

// Capability represents a unified model, tool, mcp, or agent definition.
type Capability struct {
	ID                     uuid.UUID       `json:"id"`
	WorkspaceID            uuid.UUID       `json:"workspace_id"`
	Kind                   string          `json:"kind"`
	Slug                   string          `json:"slug"`
	Name                   string          `json:"name"`
	Description            string          `json:"description"`
	PricingUnit            string          `json:"pricing_unit"`
	InputPriceNanoUSD      int64           `json:"input_price_nano_usd"`
	OutputPriceNanoUSD     int64           `json:"output_price_nano_usd"`
	CacheReadPriceNanoUSD  int64           `json:"cache_read_price_nano_usd"`
	CacheWritePriceNanoUSD int64           `json:"cache_write_price_nano_usd"`
	UnitPriceNanoUSD       int64           `json:"unit_price_nano_usd"`
	ProcurementNanoUSD     int64           `json:"procurement_nano_usd"`
	RoutingStrategy        string          `json:"routing_strategy"`
	SoloAutoTier           *int            `json:"solo_auto_tier,omitempty"`
	SoloAutoTiers          []int           `json:"solo_auto_tiers"`
	IsEnabled              bool            `json:"is_enabled"`
	Metadata               json.RawMessage `json:"metadata"`
	CreatedAt              time.Time       `json:"created_at"`
}

// RouteCandidate represents an upstream target with decrypted API credential and procurement pricing.
type RouteCandidate struct {
	RouteID                      uuid.UUID
	ProviderID                   uuid.UUID
	ProviderSlug                 string
	Protocol                     string
	BaseURL                      string
	UpstreamModel                string
	UpstreamPath                 string
	UpstreamProtocol             string
	ProcurementInputNanoUSD      int64
	ProcurementOutputNanoUSD     int64
	ProcurementCacheReadNanoUSD  int64
	ProcurementCacheWriteNanoUSD int64
	Priority                     int
	Weight                       int
	Credentials                  []UpstreamCredential
	CooldownUntil                *time.Time
	IsCooldown                   bool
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
	redis     *redisx.Client

	mu                   sync.RWMutex
	routeCache           map[string]cachedTarget
	modelCache           map[uuid.UUID]cachedModels
	cooldowns            map[uuid.UUID]time.Time
	credentialRotation   map[uuid.UUID]*credentialRotation
	routeCacheGeneration uint64
	lastEpoch            string
}

// NewStore creates a capability Store.
func NewStore(pool *pgxpool.Pool, masterKey []byte) *Store {
	return &Store{
		pool:               pool,
		masterKey:          masterKey,
		routeCache:         make(map[string]cachedTarget),
		modelCache:         make(map[uuid.UUID]cachedModels),
		cooldowns:          make(map[uuid.UUID]time.Time),
		credentialRotation: make(map[uuid.UUID]*credentialRotation),
	}
}

// SetRedis configures optional Redis cache-epoch invalidation and cooldown sync.
func (s *Store) SetRedis(rc *redisx.Client) {
	s.mu.Lock()
	s.redis = rc
	s.mu.Unlock()
}

func (s *Store) invalidateCache() {
	s.mu.Lock()
	s.routeCache = make(map[string]cachedTarget)
	s.routeCacheGeneration++
	s.modelCache = make(map[uuid.UUID]cachedModels)
	rc := s.redis
	s.mu.Unlock()

	if rc != nil {
		rctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		epoch, err := rc.Incr(rctx, "soloapi:cap:v1:epoch")
		cancel()
		if err == nil {
			s.mu.Lock()
			s.lastEpoch = strconv.FormatInt(epoch, 10)
			s.mu.Unlock()
		}
	}
}

func (s *Store) syncCacheEpoch(ctx context.Context) {
	s.mu.RLock()
	rc := s.redis
	last := s.lastEpoch
	s.mu.RUnlock()
	if rc == nil {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	val, ok, err := rc.Get(rctx, "soloapi:cap:v1:epoch")
	cancel()
	if err != nil || !ok || val == "" || val == last {
		return
	}
	s.mu.Lock()
	if val != s.lastEpoch {
		s.routeCache = make(map[string]cachedTarget)
		s.routeCacheGeneration++
		s.modelCache = make(map[uuid.UUID]cachedModels)
		s.lastEpoch = val
	}
	s.mu.Unlock()
}

func (s *Store) redisCooldownUntil(ctx context.Context, providerID uuid.UUID) (time.Time, bool) {
	s.mu.RLock()
	rc := s.redis
	s.mu.RUnlock()
	if rc == nil {
		return time.Time{}, false
	}
	rctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	val, ok, err := rc.Get(rctx, "soloapi:cap:v1:cooldown:"+providerID.String())
	cancel()
	if err != nil || !ok {
		return time.Time{}, false
	}
	ns, err := strconv.ParseInt(val, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(0, ns), true
}

func (s *Store) setRedisCooldown(providerID uuid.UUID, until time.Time, d time.Duration) {
	s.mu.RLock()
	rc := s.redis
	s.mu.RUnlock()
	if rc == nil {
		return
	}
	rctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	_ = rc.SetEX(rctx, "soloapi:cap:v1:cooldown:"+providerID.String(), strconv.FormatInt(until.UnixNano(), 10), d+time.Second)
	cancel()
}

func (s *Store) clearRedisCooldown(providerID uuid.UUID) {
	s.mu.RLock()
	rc := s.redis
	s.mu.RUnlock()
	if rc == nil {
		return
	}
	rctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	_ = rc.Del(rctx, "soloapi:cap:v1:cooldown:"+providerID.String())
	cancel()
}

// CreateProviderInput defines parameters to register an upstream provider and optional secret.
type CreateProviderInput struct {
	WorkspaceID uuid.UUID
	Slug        string
	Name        string
	Protocol    string
	BaseURL     string
	APIKey      string
	Credentials []ProviderCredentialInput
	Config      map[string]any
}

// CreateProvider creates a provider and encrypts its API credential with AES-256-GCM.
func (s *Store) CreateProvider(ctx context.Context, in CreateProviderInput) (Provider, error) {
	var p Provider
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		p, err = s.insertProvider(ctx, tx, in)
		return err
	})
	if err == nil {
		s.invalidateCache()
	}
	return p, err
}

func (s *Store) insertProvider(ctx context.Context, tx pgx.Tx, in CreateProviderInput) (Provider, error) {
	slug := strings.ToLower(strings.TrimSpace(in.Slug))
	name := strings.TrimSpace(in.Name)
	proto := strings.ToLower(strings.TrimSpace(in.Protocol))
	if !supportedProviderProtocol(proto) {
		return Provider{}, errors.New("unsupported provider protocol")
	}
	baseURL := strings.TrimSpace(in.BaseURL)
	if proto != "mcp" {
		baseURL = strings.TrimRight(baseURL, "/")
	}
	if slug == "" || name == "" || proto == "" || baseURL == "" {
		return Provider{}, errors.New("slug, name, protocol, and base_url are required")
	}

	cfgBytes := []byte("{}")
	if _, reserved := in.Config["services"]; reserved {
		return Provider{}, errors.New("reserved provider config")
	}
	if len(in.Config) > 0 {
		b, err := json.Marshal(in.Config)
		if err != nil {
			return Provider{}, fmt.Errorf("marshal config: %w", err)
		}
		cfgBytes = b
	}

	var p Provider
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
		return Provider{}, fmt.Errorf("insert provider: %w", err)
	}

	keys := in.Credentials
	if in.APIKey != "" {
		keys = append([]ProviderCredentialInput{{APIKey: in.APIKey}}, keys...)
	}
	if err := s.addProviderCredentials(ctx, tx, in.WorkspaceID, providerID, keys); err != nil {
		return Provider{}, err
	}
	err = loadProviderCredentialsMetadata(ctx, tx, &p)
	return p, err
}

// ListProviders returns providers in a workspace without exposing decrypted secrets.
func (s *Store) ListProviders(ctx context.Context, workspaceID uuid.UUID) ([]Provider, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT p.id, p.workspace_id, p.slug, p.name, p.protocol, p.base_url,
			p.is_enabled, p.health_status, p.cooldown_until, p.config, p.created_at,
			`+activeCredentialMetadata+`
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
			&p.IsEnabled, &p.HealthStatus, &p.CooldownUntil, &p.Config, &p.CreatedAt, &p.Credentials,
		); err != nil {
			return nil, fmt.Errorf("scan provider: %w", err)
		}
		p.HasSecret = len(p.Credentials) > 0
		out = append(out, p)
	}
	return out, rows.Err()
}

// CreateCapabilityInput creates a unified capability record.
type CreateCapabilityInput struct {
	Upstream               *InitialUpstream
	WorkspaceID            uuid.UUID
	Kind                   string
	Slug                   string
	Name                   string
	Description            string
	PricingUnit            string
	InputPriceNanoUSD      int64
	OutputPriceNanoUSD     int64
	CacheReadPriceNanoUSD  int64
	CacheWritePriceNanoUSD int64
	UnitPriceNanoUSD       int64
	ProcurementNanoUSD     int64
	RoutingStrategy        string
	SoloAutoTier           *int
	SoloAutoTiers          []int
	Metadata               map[string]any
}

func normalizeSoloAutoTiers(tiers []int, single *int) ([]int32, *int, error) {
	seen := map[int]bool{}
	var merged []int
	for _, t := range tiers {
		if t < 0 || t > 3 {
			return nil, nil, errors.New("solo_auto_tiers entries must be between 0 and 3")
		}
		if !seen[t] {
			seen[t] = true
			merged = append(merged, t)
		}
	}
	if len(merged) == 0 && single != nil {
		if *single < 0 || *single > 3 {
			return nil, nil, errors.New("solo_auto_tier must be between 0 and 3")
		}
		merged = []int{*single}
	}
	sort.Ints(merged)
	arr := make([]int32, len(merged))
	for i, t := range merged {
		arr[i] = int32(t)
	}
	var primary *int
	if len(merged) > 0 {
		v := merged[0]
		primary = &v
	}
	return arr, primary, nil
}

func int32SliceToInts(src []int32, fallback *int) []int {
	if len(src) == 0 {
		if fallback != nil {
			return []int{*fallback}
		}
		return []int{}
	}
	out := make([]int, len(src))
	for i, v := range src {
		out[i] = int(v)
	}
	return out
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
	strategy := strings.ToLower(strings.TrimSpace(in.RoutingStrategy))
	if strategy == "" {
		strategy = "priority"
	}
	if !IsValidRoutingStrategy(strategy) {
		return Capability{}, errors.New("invalid routing_strategy")
	}
	tiersArr, primaryTier, err := normalizeSoloAutoTiers(in.SoloAutoTiers, in.SoloAutoTier)
	if err != nil {
		return Capability{}, err
	}
	if in.PricingUnit == "" {
		if kind == "model" {
			in.PricingUnit = "token"
		} else {
			in.PricingUnit = "request"
		}
	}
	if _, reserved := in.Metadata["provider_service"]; reserved {
		return Capability{}, errors.New("reserved capability metadata")
	}
	if value, ok := in.Metadata["http_method"]; ok {
		if kind != "tool" {
			return Capability{}, errors.New("http_method is only supported for tools")
		}
		method, err := ToolMethod(value)
		if err != nil {
			return Capability{}, err
		}
		in.Metadata["http_method"] = method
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
	var tiersDB []int32
	err = db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			INSERT INTO capabilities (
				id, workspace_id, kind, slug, name, description, pricing_unit,
				input_price_nano_usd, output_price_nano_usd, cache_read_price_nano_usd, cache_write_price_nano_usd,
				unit_price_nano_usd, procurement_nano_usd, routing_strategy, solo_auto_tier, solo_auto_tiers, metadata
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
			RETURNING id, workspace_id, kind, slug, name, description, pricing_unit,
				input_price_nano_usd, output_price_nano_usd, cache_read_price_nano_usd, cache_write_price_nano_usd,
				unit_price_nano_usd, procurement_nano_usd, routing_strategy, solo_auto_tier, solo_auto_tiers, is_enabled, metadata, created_at
		`, uuid.New(), in.WorkspaceID, kind, slug, name, in.Description, in.PricingUnit,
			in.InputPriceNanoUSD, in.OutputPriceNanoUSD, in.CacheReadPriceNanoUSD, in.CacheWritePriceNanoUSD,
			in.UnitPriceNanoUSD, in.ProcurementNanoUSD, strategy, primaryTier, tiersArr, metaBytes,
		).Scan(
			&capItem.ID, &capItem.WorkspaceID, &capItem.Kind, &capItem.Slug, &capItem.Name,
			&capItem.Description, &capItem.PricingUnit,
			&capItem.InputPriceNanoUSD, &capItem.OutputPriceNanoUSD, &capItem.CacheReadPriceNanoUSD, &capItem.CacheWritePriceNanoUSD,
			&capItem.UnitPriceNanoUSD, &capItem.ProcurementNanoUSD,
			&capItem.RoutingStrategy, &capItem.SoloAutoTier, &tiersDB, &capItem.IsEnabled, &capItem.Metadata, &capItem.CreatedAt,
		)
		if err != nil || in.Upstream == nil {
			return err
		}
		return s.bindInitialUpstream(ctx, tx, &capItem, *in.Upstream)
	})
	if err != nil {
		return Capability{}, err
	}
	capItem.SoloAutoTiers = int32SliceToInts(tiersDB, capItem.SoloAutoTier)
	s.invalidateCache()
	return capItem, nil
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
			input_price_nano_usd, output_price_nano_usd, cache_read_price_nano_usd, cache_write_price_nano_usd,
			unit_price_nano_usd, procurement_nano_usd, routing_strategy, solo_auto_tier, solo_auto_tiers, is_enabled, metadata, created_at
		FROM capabilities
		WHERE workspace_id = $1 AND ($2::text IS NULL OR kind = $2 OR ($2='non_model' AND kind IN ('tool','mcp','agent')))
		ORDER BY kind ASC, slug ASC
	`, workspaceID, kindPtr)
	if err != nil {
		return nil, fmt.Errorf("list capabilities: %w", err)
	}
	defer rows.Close()

	out := []Capability{}
	for rows.Next() {
		var c Capability
		var tiersDB []int32
		if err := rows.Scan(
			&c.ID, &c.WorkspaceID, &c.Kind, &c.Slug, &c.Name, &c.Description,
			&c.PricingUnit, &c.InputPriceNanoUSD, &c.OutputPriceNanoUSD, &c.CacheReadPriceNanoUSD, &c.CacheWritePriceNanoUSD,
			&c.UnitPriceNanoUSD, &c.ProcurementNanoUSD, &c.RoutingStrategy, &c.SoloAutoTier, &tiersDB,
			&c.IsEnabled, &c.Metadata, &c.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan capability: %w", err)
		}
		c.SoloAutoTiers = int32SliceToInts(tiersDB, c.SoloAutoTier)
		out = append(out, c)
	}
	return out, rows.Err()
}

// CreateRouteInput configures an upstream route binding for a capability.
type CreateRouteInput struct {
	CapabilityID                 uuid.UUID
	ProviderID                   uuid.UUID
	UpstreamModel                string
	UpstreamPath                 string
	UpstreamProtocol             string
	ProcurementInputNanoUSD      int64
	ProcurementOutputNanoUSD     int64
	ProcurementCacheReadNanoUSD  int64
	ProcurementCacheWriteNanoUSD int64
	Priority                     int
	Weight                       int
}

// CreateRouteWithOptions binds a capability to an upstream provider with protocol, 4-part procurement pricing, priority, and weight.
func (s *Store) CreateRouteWithOptions(ctx context.Context, in CreateRouteInput) (uuid.UUID, error) {
	if in.Priority <= 0 {
		in.Priority = 100
	}
	if in.Weight <= 0 {
		in.Weight = 100
	}
	upProto := strings.ToLower(strings.TrimSpace(in.UpstreamProtocol))
	if upProto == "" {
		upProto = "auto"
	}
	if !IsValidUpstreamProtocol(upProto) {
		return uuid.Nil, errors.New("invalid upstream_protocol")
	}
	if upProto != "auto" {
		var kind string
		if err := s.pool.QueryRow(ctx, "SELECT kind FROM capabilities WHERE id=$1", in.CapabilityID).Scan(&kind); err != nil {
			return uuid.Nil, err
		}
		if kind != "model" {
			return uuid.Nil, errors.New("text protocols require a model route")
		}
	}
	id := uuid.New()
	_, err := s.pool.Exec(ctx, `
		INSERT INTO capability_routes (
			id, capability_id, provider_id, upstream_model, upstream_path,
			upstream_protocol, procurement_input_nano_usd, procurement_output_nano_usd,
			procurement_cache_read_nano_usd, procurement_cache_write_nano_usd, priority, weight
		)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
	`, id, in.CapabilityID, in.ProviderID, in.UpstreamModel, in.UpstreamPath,
		upProto, in.ProcurementInputNanoUSD, in.ProcurementOutputNanoUSD,
		in.ProcurementCacheReadNanoUSD, in.ProcurementCacheWriteNanoUSD, in.Priority, in.Weight)
	if err == nil {
		s.invalidateCache()
	}
	return id, err
}

// CreateRoute binds a capability to an upstream provider with priority and weight.
func (s *Store) CreateRoute(ctx context.Context, capabilityID, providerID uuid.UUID, upstreamModel, upstreamPath string, priority, weight int) (uuid.UUID, error) {
	return s.CreateRouteWithOptions(ctx, CreateRouteInput{
		CapabilityID:  capabilityID,
		ProviderID:    providerID,
		UpstreamModel: upstreamModel,
		UpstreamPath:  upstreamPath,
		Priority:      priority,
		Weight:        weight,
	})
}

// UpdateRouteInput defines mutable fields on a capability route.
type UpdateRouteInput struct {
	CapabilityID                 *uuid.UUID
	UpstreamModel                *string
	UpstreamPath                 *string
	UpstreamProtocol             *string
	ProcurementInputNanoUSD      *int64
	ProcurementOutputNanoUSD     *int64
	ProcurementCacheReadNanoUSD  *int64
	ProcurementCacheWriteNanoUSD *int64
	Priority                     *int
	Weight                       *int
	IsEnabled                    *bool
}

// UpdateRoute updates an existing route within a workspace (including optional re-binding to another capability).
func (s *Store) UpdateRoute(ctx context.Context, workspaceID, routeID uuid.UUID, in UpdateRouteInput) error {
	if in.UpstreamProtocol != nil {
		p := strings.ToLower(strings.TrimSpace(*in.UpstreamProtocol))
		if !IsValidUpstreamProtocol(p) {
			return errors.New("invalid upstream_protocol")
		}
		in.UpstreamProtocol = &p
	}
	if in.CapabilityID != nil {
		var ok bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM capabilities WHERE id = $1 AND workspace_id = $2)`, *in.CapabilityID, workspaceID).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return errors.New("target capability not found in workspace")
		}
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE capability_routes r
		SET
			upstream_model = COALESCE($3, r.upstream_model),
			upstream_path = COALESCE($4, r.upstream_path),
			upstream_protocol = COALESCE($5, r.upstream_protocol),
			procurement_input_nano_usd = COALESCE($6, r.procurement_input_nano_usd),
			procurement_output_nano_usd = COALESCE($7, r.procurement_output_nano_usd),
			procurement_cache_read_nano_usd = COALESCE($8, r.procurement_cache_read_nano_usd),
			procurement_cache_write_nano_usd = COALESCE($9, r.procurement_cache_write_nano_usd),
			priority = COALESCE($10, r.priority),
			weight = COALESCE($11, r.weight),
			is_enabled = COALESCE($12, r.is_enabled),
			capability_id = COALESCE($13, r.capability_id)
		FROM capabilities c
		WHERE r.id = $1 AND r.capability_id = c.id AND c.workspace_id = $2
          AND ($13::uuid IS NULL OR EXISTS (SELECT 1 FROM capabilities dest WHERE dest.id=$13 AND dest.kind=c.kind AND dest.workspace_id=$2))
          AND (c.kind='model' OR $5::text IS NULL OR $5='auto')
		`, routeID, workspaceID, in.UpstreamModel, in.UpstreamPath, in.UpstreamProtocol,
		in.ProcurementInputNanoUSD, in.ProcurementOutputNanoUSD,
		in.ProcurementCacheReadNanoUSD, in.ProcurementCacheWriteNanoUSD,
		in.Priority, in.Weight, in.IsEnabled, in.CapabilityID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	s.invalidateCache()
	return nil
}

// DeleteRoute deletes a capability route within a workspace.
func (s *Store) DeleteRoute(ctx context.Context, workspaceID, routeID uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM capability_routes r
		USING capabilities c
		WHERE r.id = $1 AND r.capability_id = c.id AND c.workspace_id = $2
	`, routeID, workspaceID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	s.invalidateCache()
	return nil
}

// AppPriceOverride lets an app customize capability pricing without duplicating capability rows.
type AppPriceOverride struct {
	InputPriceNanoUSD      *int64 `json:"input_price_nano_usd,omitempty"`
	OutputPriceNanoUSD     *int64 `json:"output_price_nano_usd,omitempty"`
	CacheReadPriceNanoUSD  *int64 `json:"cache_read_price_nano_usd,omitempty"`
	CacheWritePriceNanoUSD *int64 `json:"cache_write_price_nano_usd,omitempty"`
	UnitPriceNanoUSD       *int64 `json:"unit_price_nano_usd,omitempty"`
}

func (o *AppPriceOverride) hasAny() bool {
	if o == nil {
		return false
	}
	return o.InputPriceNanoUSD != nil ||
		o.OutputPriceNanoUSD != nil ||
		o.CacheReadPriceNanoUSD != nil ||
		o.CacheWritePriceNanoUSD != nil ||
		o.UnitPriceNanoUSD != nil
}

func (o *AppPriceOverride) validate() error {
	if o == nil {
		return nil
	}
	for _, ptr := range []*int64{
		o.InputPriceNanoUSD,
		o.OutputPriceNanoUSD,
		o.CacheReadPriceNanoUSD,
		o.CacheWritePriceNanoUSD,
		o.UnitPriceNanoUSD,
	} {
		if ptr != nil && *ptr < 0 {
			return errors.New("price_override values must be non-negative")
		}
	}
	return nil
}

// applyAppPriceOverride overlays any per-app pricing overrides onto a capability copy.
func applyAppPriceOverride(c *Capability, raw json.RawMessage) {
	if c == nil || len(raw) == 0 || string(raw) == "null" {
		return
	}
	var ov AppPriceOverride
	if err := json.Unmarshal(raw, &ov); err != nil {
		return
	}
	if ov.InputPriceNanoUSD != nil {
		c.InputPriceNanoUSD = *ov.InputPriceNanoUSD
	}
	if ov.OutputPriceNanoUSD != nil {
		c.OutputPriceNanoUSD = *ov.OutputPriceNanoUSD
	}
	if ov.CacheReadPriceNanoUSD != nil {
		c.CacheReadPriceNanoUSD = *ov.CacheReadPriceNanoUSD
	}
	if ov.CacheWritePriceNanoUSD != nil {
		c.CacheWritePriceNanoUSD = *ov.CacheWritePriceNanoUSD
	}
	if ov.UnitPriceNanoUSD != nil {
		c.UnitPriceNanoUSD = *ov.UnitPriceNanoUSD
	}
}

// AppCapabilityBindingView describes an app's allow/deny, RPM, and price overrides for a capability.
type AppCapabilityBindingView struct {
	ID             uuid.UUID         `json:"id"`
	AppID          uuid.UUID         `json:"app_id"`
	CapabilityID   uuid.UUID         `json:"capability_id"`
	CapabilityKind string            `json:"capability_kind"`
	CapabilitySlug string            `json:"capability_slug"`
	IsAllowed      bool              `json:"is_allowed"`
	RPMLimit       *int              `json:"rpm_limit,omitempty"`
	PriceOverride  *AppPriceOverride `json:"price_override,omitempty"`
	CreatedAt      time.Time         `json:"created_at"`
}

// SetAppBinding configures allow/deny and RPM overrides for an App + Capability pair.
func (s *Store) SetAppBinding(ctx context.Context, appID, capabilityID uuid.UUID, isAllowed bool, rpmLimit *int) error {
	return s.SetAppBindingWithOverride(ctx, appID, capabilityID, isAllowed, rpmLimit, nil)
}

// SetAppBindingWithOverride configures allow/deny, RPM, and price overrides for an App + Capability pair.
func (s *Store) SetAppBindingWithOverride(ctx context.Context, appID, capabilityID uuid.UUID, isAllowed bool, rpmLimit *int, priceOverride *AppPriceOverride) error {
	if rpmLimit != nil && *rpmLimit <= 0 {
		return errors.New("rpm_limit must be positive")
	}
	if err := priceOverride.validate(); err != nil {
		return err
	}
	var overrideJSON []byte
	if priceOverride.hasAny() {
		var err error
		overrideJSON, err = json.Marshal(priceOverride)
		if err != nil {
			return fmt.Errorf("marshal price_override: %w", err)
		}
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO app_capability_bindings (id, app_id, capability_id, is_allowed, rpm_limit, price_override)
		VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (app_id, capability_id) DO UPDATE
		SET is_allowed = EXCLUDED.is_allowed,
		    rpm_limit = EXCLUDED.rpm_limit,
		    price_override = EXCLUDED.price_override
	`, uuid.New(), appID, capabilityID, isAllowed, rpmLimit, overrideJSON)
	if err == nil {
		s.invalidateCache()
	}
	return err
}

// ListAppBindings returns all capability bindings configured for appID inside workspaceID.
func (s *Store) ListAppBindings(ctx context.Context, workspaceID, appID uuid.UUID) ([]AppCapabilityBindingView, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT b.id, b.app_id, b.capability_id, c.kind, c.slug, b.is_allowed, b.rpm_limit, b.price_override, b.created_at
		FROM app_capability_bindings b
		JOIN capabilities c ON c.id = b.capability_id
		JOIN apps a ON a.id = b.app_id
		WHERE a.workspace_id = $1 AND c.workspace_id = $1 AND b.app_id = $2
		ORDER BY c.kind ASC, c.slug ASC
	`, workspaceID, appID)
	if err != nil {
		return nil, fmt.Errorf("list app bindings: %w", err)
	}
	defer rows.Close()

	out := []AppCapabilityBindingView{}
	for rows.Next() {
		var (
			item        AppCapabilityBindingView
			rawOverride json.RawMessage
		)
		if err := rows.Scan(
			&item.ID, &item.AppID, &item.CapabilityID, &item.CapabilityKind, &item.CapabilitySlug,
			&item.IsAllowed, &item.RPMLimit, &rawOverride, &item.CreatedAt,
		); err != nil {
			return nil, err
		}
		if len(rawOverride) > 0 && string(rawOverride) != "null" {
			var ov AppPriceOverride
			if err := json.Unmarshal(rawOverride, &ov); err == nil && ov.hasAny() {
				item.PriceOverride = &ov
			}
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// ListSoloAutoModels returns enabled model capabilities for an app that have a solo_auto_tier assigned.
func (s *Store) ListSoloAutoModels(ctx context.Context, workspaceID, appID uuid.UUID) ([]Capability, error) {
	s.syncCacheEpoch(ctx)
	s.mu.RLock()
	if cached, ok := s.modelCache[appID]; ok && time.Now().Before(cached.expiresAt) {
		s.mu.RUnlock()
		return cached.models, nil
	}
	s.mu.RUnlock()

	rows, err := s.pool.Query(ctx, `
		SELECT c.id, c.workspace_id, c.kind, c.slug, c.name, c.description, c.pricing_unit,
			c.input_price_nano_usd, c.output_price_nano_usd, c.cache_read_price_nano_usd, c.cache_write_price_nano_usd,
			c.unit_price_nano_usd, c.procurement_nano_usd, c.routing_strategy, c.solo_auto_tier, c.solo_auto_tiers, c.is_enabled, c.metadata, c.created_at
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
		var tiersDB []int32
		if err := rows.Scan(
			&c.ID, &c.WorkspaceID, &c.Kind, &c.Slug, &c.Name, &c.Description,
			&c.PricingUnit, &c.InputPriceNanoUSD, &c.OutputPriceNanoUSD, &c.CacheReadPriceNanoUSD, &c.CacheWritePriceNanoUSD,
			&c.UnitPriceNanoUSD, &c.ProcurementNanoUSD, &c.RoutingStrategy, &c.SoloAutoTier, &tiersDB,
			&c.IsEnabled, &c.Metadata, &c.CreatedAt,
		); err != nil {
			return nil, err
		}
		c.SoloAutoTiers = int32SliceToInts(tiersDB, c.SoloAutoTier)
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
	s.syncCacheEpoch(ctx)
	cacheKey := fmt.Sprintf("%s:%s:%s:%s", workspaceID, appID, kind, slug)

	var target ResolvedTarget
	s.mu.RLock()
	cached, ok := s.routeCache[cacheKey]
	generation := s.routeCacheGeneration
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
		if s.routeCacheGeneration == generation {
			s.routeCache[cacheKey] = cachedTarget{target: target, expiresAt: time.Now().Add(cacheTTL)}
		}
		s.mu.Unlock()
	}

	// Annotate cooldown state on candidates; callers prioritize healthy routes and use cooling ones as last resort.
	now := time.Now()
	redisCooling := make(map[uuid.UUID]bool, len(target.Candidates))
	for _, c := range target.Candidates {
		if until, ok := s.redisCooldownUntil(ctx, c.ProviderID); ok && now.Before(until) {
			redisCooling[c.ProviderID] = true
		}
	}
	s.mu.RLock()
	annotated := make([]RouteCandidate, 0, len(target.Candidates))
	for _, c := range target.Candidates {
		if target.Capability.Kind == "model" {
			if c.UpstreamModel == "" {
				c.UpstreamModel = target.Capability.Slug
			}
			if !s.hasModelCredentials(c, now) {
				continue
			}
		}
		if until, cooling := s.cooldowns[c.ProviderID]; cooling && now.Before(until) {
			c.IsCooldown = true
		} else if c.CooldownUntil != nil && now.Before(*c.CooldownUntil) {
			c.IsCooldown = true
		} else if redisCooling[c.ProviderID] {
			c.IsCooldown = true
		}
		annotated = append(annotated, c)
	}
	s.mu.RUnlock()

	if len(annotated) == 0 {
		return ResolvedTarget{}, ErrNoAvailableRoutes
	}
	target.Candidates = annotated
	return target, nil
}

func (s *Store) loadTargetFromDB(ctx context.Context, workspaceID, appID uuid.UUID, kind, slug string) (ResolvedTarget, error) {
	var (
		c             Capability
		isAllowed     *bool
		rpmLimit      *int
		priceOverride json.RawMessage
	)
	var kindArg *string
	if kind != "" {
		kindArg = &kind
	}

	var tiersDB []int32
	err := s.pool.QueryRow(ctx, `
		SELECT c.id, c.workspace_id, c.kind, c.slug, c.name, c.description, c.pricing_unit,
			c.input_price_nano_usd, c.output_price_nano_usd, c.cache_read_price_nano_usd, c.cache_write_price_nano_usd,
			c.unit_price_nano_usd, c.procurement_nano_usd, c.routing_strategy, c.solo_auto_tier, c.solo_auto_tiers, c.is_enabled, c.metadata, c.created_at,
			b.is_allowed, b.rpm_limit, b.price_override
		FROM capabilities c
		LEFT JOIN app_capability_bindings b ON b.capability_id = c.id AND b.app_id = $3
		WHERE c.workspace_id = $1
		  AND c.slug = $2
		  AND ($4::text IS NULL OR c.kind = $4 OR ($4 = 'media' AND (
            c.kind = 'model' OR (c.kind = 'tool' AND NOT (c.metadata ? 'provider_service') AND (c.pricing_unit IN ('image','second','minute')
                OR EXISTS (SELECT 1 FROM capability_routes mr JOIN providers mp ON mp.id=mr.provider_id
                           WHERE mr.capability_id=c.id AND mr.is_enabled AND mp.protocol IN ('openai','openai_chat','openai_responses'))))
          )))
		  AND c.is_enabled = true
		ORDER BY c.created_at ASC
		LIMIT 1
	`, workspaceID, slug, appID, kindArg).Scan(
		&c.ID, &c.WorkspaceID, &c.Kind, &c.Slug, &c.Name, &c.Description,
		&c.PricingUnit, &c.InputPriceNanoUSD, &c.OutputPriceNanoUSD, &c.CacheReadPriceNanoUSD, &c.CacheWritePriceNanoUSD,
		&c.UnitPriceNanoUSD, &c.ProcurementNanoUSD, &c.RoutingStrategy, &c.SoloAutoTier, &tiersDB,
		&c.IsEnabled, &c.Metadata, &c.CreatedAt, &isAllowed, &rpmLimit, &priceOverride,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ResolvedTarget{}, ErrCapabilityNotFound
		}
		return ResolvedTarget{}, fmt.Errorf("load capability: %w", err)
	}
	c.SoloAutoTiers = int32SliceToInts(tiersDB, c.SoloAutoTier)
	if isAllowed != nil && !*isAllowed {
		return ResolvedTarget{}, ErrAccessDenied
	}
	applyAppPriceOverride(&c, priceOverride)

	rows, err := s.pool.Query(ctx, `
		SELECT r.id, p.id, p.slug, p.protocol, p.base_url, r.upstream_model, r.upstream_path,
			r.upstream_protocol, r.procurement_input_nano_usd, r.procurement_output_nano_usd,
			r.procurement_cache_read_nano_usd, r.procurement_cache_write_nano_usd,
			r.priority, r.weight, p.cooldown_until, pc.ids, pc.secrets, pc.nonces
		FROM capability_routes r
		JOIN providers p ON p.id = r.provider_id
		`+activeCredentialJoin+`
		WHERE r.capability_id = $1
		  AND p.workspace_id = $2
		  AND r.is_enabled = true
		  AND p.is_enabled = true
          AND (NOT $3::boolean OR p.protocol IN ('openai','openai_chat','openai_responses'))
		ORDER BY r.priority ASC, r.weight DESC
	`, c.ID, workspaceID, kind == "media" && c.Kind == "tool" && c.PricingUnit == "request")
	if err != nil {
		return ResolvedTarget{}, fmt.Errorf("load capability routes: %w", err)
	}
	defer rows.Close()

	candidates := []RouteCandidate{}
	for rows.Next() {
		var (
			rc          RouteCandidate
			ids         []uuid.UUID
			enc, nonces [][]byte
		)
		if err := rows.Scan(
			&rc.RouteID, &rc.ProviderID, &rc.ProviderSlug, &rc.Protocol, &rc.BaseURL,
			&rc.UpstreamModel, &rc.UpstreamPath,
			&rc.UpstreamProtocol, &rc.ProcurementInputNanoUSD, &rc.ProcurementOutputNanoUSD,
			&rc.ProcurementCacheReadNanoUSD, &rc.ProcurementCacheWriteNanoUSD,
			&rc.Priority, &rc.Weight, &rc.CooldownUntil, &ids, &enc, &nonces,
		); err != nil {
			return ResolvedTarget{}, fmt.Errorf("scan route: %w", err)
		}
		rc.Credentials, err = s.decryptProviderCredentials(workspaceID, rc.ProviderID, ids, enc, nonces)
		if err != nil {
			return ResolvedTarget{}, err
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
	s.setRedisCooldown(providerID, until, d)

	_, _ = s.pool.Exec(ctx, `
		UPDATE providers SET health_status = 'cooldown', cooldown_until = $2, updated_at = NOW()
		WHERE id = $1
	`, providerID, until)
}

// ResetProviderCooldown manually clears a provider's active cooldown and restores healthy status.
func (s *Store) ResetProviderCooldown(ctx context.Context, workspaceID, providerID uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE providers
		SET health_status = 'healthy', cooldown_until = NULL, updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2
	`, providerID, workspaceID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	s.mu.Lock()
	delete(s.cooldowns, providerID)
	delete(s.credentialRotation, providerID)
	s.mu.Unlock()
	s.clearRedisCooldown(providerID)
	s.invalidateCache()
	return nil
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
	s.mu.Lock()
	delete(s.credentialRotation, providerID)
	delete(s.cooldowns, providerID)
	s.mu.Unlock()
	s.clearRedisCooldown(providerID)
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
	ID                           uuid.UUID `json:"id"`
	CapabilityID                 uuid.UUID `json:"capability_id"`
	CapabilityKind               string    `json:"capability_kind"`
	CapabilitySlug               string    `json:"capability_slug"`
	ProviderID                   uuid.UUID `json:"provider_id"`
	ProviderSlug                 string    `json:"provider_slug"`
	ProviderName                 string    `json:"provider_name"`
	ProviderProtocol             string    `json:"provider_protocol"`
	UpstreamModel                string    `json:"upstream_model"`
	UpstreamPath                 string    `json:"upstream_path"`
	UpstreamProtocol             string    `json:"upstream_protocol"`
	ProcurementInputNanoUSD      int64     `json:"procurement_input_nano_usd"`
	ProcurementOutputNanoUSD     int64     `json:"procurement_output_nano_usd"`
	ProcurementCacheReadNanoUSD  int64     `json:"procurement_cache_read_nano_usd"`
	ProcurementCacheWriteNanoUSD int64     `json:"procurement_cache_write_nano_usd"`
	Priority                     int       `json:"priority"`
	Weight                       int       `json:"weight"`
	IsEnabled                    bool      `json:"is_enabled"`
}

// ListRoutes returns all capability routes in a workspace.
func (s *Store) ListRoutes(ctx context.Context, workspaceID uuid.UUID) ([]RouteView, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT r.id, r.capability_id, c.kind, c.slug, r.provider_id, p.slug, p.name, p.protocol,
			r.upstream_model, r.upstream_path, r.upstream_protocol,
			r.procurement_input_nano_usd, r.procurement_output_nano_usd,
			r.procurement_cache_read_nano_usd, r.procurement_cache_write_nano_usd,
			r.priority, r.weight, r.is_enabled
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
			&rv.ProviderID, &rv.ProviderSlug, &rv.ProviderName, &rv.ProviderProtocol,
			&rv.UpstreamModel, &rv.UpstreamPath, &rv.UpstreamProtocol,
			&rv.ProcurementInputNanoUSD, &rv.ProcurementOutputNanoUSD,
			&rv.ProcurementCacheReadNanoUSD, &rv.ProcurementCacheWriteNanoUSD,
			&rv.Priority, &rv.Weight, &rv.IsEnabled,
		); err != nil {
			return nil, err
		}
		out = append(out, rv)
	}
	return out, rows.Err()
}

// ProviderTestResult holds the outcome of probing an upstream provider.
type ProviderTestResult struct {
	Services          []ProviderService  `json:"services"`
	OK                bool               `json:"ok"`
	StatusCode        int                `json:"status_code"`
	LatencyMS         int64              `json:"latency_ms"`
	Models            []string           `json:"models"`
	ModelDetails      []ModelProbeDetail `json:"model_details"`
	DetectedProtocols []string           `json:"detected_protocols"`
	Error             string             `json:"error,omitempty"`
}

// TestProvider decrypts the provider credential, probes upstream models/health, and resets cooldown if healthy.
func (s *Store) TestProvider(ctx context.Context, workspaceID, providerID uuid.UUID) (ProviderTestResult, error) {
	var protocol, baseURL string
	var ids []uuid.UUID
	var encrypted, nonces [][]byte
	err := s.pool.QueryRow(ctx, `
		SELECT p.protocol, p.base_url, pc.ids, pc.secrets, pc.nonces
		FROM providers p
		`+activeCredentialJoin+`
		WHERE p.id = $1 AND p.workspace_id = $2
	`, providerID, workspaceID).Scan(&protocol, &baseURL, &ids, &encrypted, &nonces)
	if err != nil {
		return ProviderTestResult{}, err
	}
	if !supportedProviderProtocol(protocol) {
		return ProviderTestResult{}, errors.New("unsupported provider protocol")
	}
	keys, err := s.decryptProviderCredentials(workspaceID, providerID, ids, encrypted, nonces)
	if err != nil {
		return ProviderTestResult{}, err
	}

	probeURL := baseURL
	if protocol != "mcp" {
		probeURL = strings.TrimRight(baseURL, "/")
	}
	if protocol == "openai" || protocol == "openai_chat" || protocol == "openai_responses" {
		probeURL = httpx.ModelEndpoint(probeURL, "/v1/models")
	}

	start := time.Now()
	client := &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	probeCtx, cancel := context.WithTimeout(ctx, client.Timeout)
	defer cancel()
	var apiKey string
	resp, err := s.withProviderCredentials(probeCtx, providerID, keys, nil, func(key string) (*http.Response, error) {
		apiKey = key
		req, err := probeRequest(probeCtx, protocol, probeURL)
		if err != nil {
			return nil, err
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		return client.Do(req)
	})
	latency := time.Since(start).Milliseconds()
	if err != nil {
		return ProviderTestResult{OK: false, LatencyMS: latency, Models: []string{}, Error: err.Error()}, nil
	}
	defer resp.Body.Close()

	res := ProviderTestResult{
		OK:                resp.StatusCode >= 200 && resp.StatusCode < 300,
		StatusCode:        resp.StatusCode,
		LatencyMS:         latency,
		Models:            []string{},
		ModelDetails:      []ModelProbeDetail{},
		DetectedProtocols: []string{},
	}

	var body []byte
	if protocol == "mcp" && res.OK {
		session, err := openSession(resp, client, probeURL, apiKey)
		if err != nil {
			res.OK = false
			res.Error = "invalid MCP initialize response"
			return res, nil
		}
		names, listErr := session.list(probeCtx)
		res.addTools(names, "")
		if listErr != nil {
			res.Error = "tools/list incomplete"
		}
	} else {
		body, _ = io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	}
	res.discover(probeCtx, client, baseURL, apiKey, protocol, body)
	res.LatencyMS = time.Since(start).Milliseconds()
	var parsed struct {
		Data []struct {
			ID      string `json:"id"`
			Pricing *struct {
				Prompt          any `json:"prompt"`
				Completion      any `json:"completion"`
				InputCacheRead  any `json:"input_cache_read"`
				InputCacheWrite any `json:"input_cache_write"`
			} `json:"pricing"`
		} `json:"data"`
	}
	if strings.HasPrefix(protocol, "openai") && json.Unmarshal(body, &parsed) == nil {
		for _, item := range parsed.Data {
			if item.ID == "" {
				continue
			}
			res.Models = append(res.Models, item.ID)
			detail := ModelProbeDetail{
				ID:            item.ID,
				PricingSource: "unknown",
			}
			if item.Pricing != nil {
				inP, okIn := ParseUpstreamTokenPriceTo1M(item.Pricing.Prompt)
				outP, okOut := ParseUpstreamTokenPriceTo1M(item.Pricing.Completion)
				crP, _ := ParseUpstreamTokenPriceTo1M(item.Pricing.InputCacheRead)
				cwP, _ := ParseUpstreamTokenPriceTo1M(item.Pricing.InputCacheWrite)
				if okIn || okOut {
					detail.InputUSDPer1M = inP
					detail.OutputUSDPer1M = outP
					detail.CacheReadUSD1M = crP
					detail.CacheWriteUSD1M = cwP
					detail.PricingSource = "upstream_api"
				}
			}
			if detail.PricingSource == "unknown" {
				if refIn, refOut, refCR, refCW, ok := LookupReferencePricing(item.ID); ok {
					detail.InputUSDPer1M = refIn
					detail.OutputUSDPer1M = refOut
					detail.CacheReadUSD1M = refCR
					detail.CacheWriteUSD1M = refCW
					detail.PricingSource = "reference"
				}
			}
			res.ModelDetails = append(res.ModelDetails, detail)
		}
	}

	if !res.OK {
		res.Error = fmt.Sprintf("upstream returned HTTP %d", resp.StatusCode)
		return res, nil
	}

	if protocol == "openai" || protocol == "openai_chat" || protocol == "openai_responses" {
		res.DetectedProtocols = detectProviderProtocols(ctx, client, baseURL, apiKey)
	} else {
		res.DetectedProtocols = []string{protocol}
	}

	cfgPatch, _ := json.Marshal(map[string]any{
		"services": res.Services, "detected_protocols": res.DetectedProtocols,
		"last_probed_at": time.Now().UTC().Format(time.RFC3339),
	})

	tag, err := s.pool.Exec(ctx, `
		UPDATE providers
		SET health_status = 'healthy',
		    cooldown_until = NULL,
		    config = COALESCE(config, '{}'::jsonb) || $2::jsonb,
		    updated_at = NOW()
		WHERE id = $1 AND base_url=$3 AND workspace_id=$4 AND COALESCE((SELECT array_agg(id ORDER BY id) FROM provider_credentials WHERE provider_id=$1 AND is_active),'{}') = ARRAY(SELECT unnest($5::uuid[]) ORDER BY 1)
	`, providerID, cfgPatch, baseURL, workspaceID, ids)
	if err != nil {
		return res, err
	}
	if tag.RowsAffected() != 1 {
		return res, errors.New("provider changed during discovery")
	}
	s.mu.Lock()
	delete(s.cooldowns, providerID)
	s.mu.Unlock()
	s.clearRedisCooldown(providerID)
	s.invalidateCache()
	return res, nil
}

func detectProviderProtocols(ctx context.Context, client *http.Client, baseURL, apiKey string) []string {
	type probeSpec struct {
		name string
		path string
	}
	buildEndpoint := func(suffix string) string { return httpx.ModelEndpoint(baseURL, "/v1"+suffix) }

	specs := []probeSpec{
		{name: "openai_chat", path: "/chat/completions"},
		{name: "openai_responses", path: "/responses"},
	}

	type probeRes struct {
		idx int
		ok  bool
	}
	ch := make(chan probeRes, len(specs))
	for i, sp := range specs {
		go func(idx int, spec probeSpec) {
			pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
			defer cancel()
			// Empty JSON body elicits a 400 validation error on supported endpoints without triggering billable inference,
			// whereas unsupported endpoints return 404 / 405 / 501 or explicit "unknown path" messages.
			req, err := http.NewRequestWithContext(pctx, http.MethodPost, buildEndpoint(spec.path), strings.NewReader(`{}`))
			if err != nil {
				ch <- probeRes{idx: idx, ok: false}
				return
			}
			req.Header.Set("Content-Type", "application/json")
			if apiKey != "" {
				req.Header.Set("Authorization", "Bearer "+apiKey)
			}
			resp, err := client.Do(req)
			if err != nil {
				ch <- probeRes{idx: idx, ok: false}
				return
			}
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
			_ = resp.Body.Close()

			if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented {
				ch <- probeRes{idx: idx, ok: false}
				return
			}
			lower := strings.ToLower(string(b))
			if strings.Contains(lower, "unknown path") || strings.Contains(lower, "unrecognized request url") || strings.Contains(lower, "invalid url") || strings.Contains(lower, "not found") {
				ch <- probeRes{idx: idx, ok: false}
				return
			}
			ch <- probeRes{idx: idx, ok: true}
		}(i, sp)
	}

	flags := make([]bool, len(specs))
	for range specs {
		r := <-ch
		flags[r.idx] = r.ok
	}

	var detected []string
	for i, sp := range specs {
		if flags[i] {
			detected = append(detected, sp.name)
		}
	}
	if len(detected) == 0 {
		return []string{"openai_chat"}
	}
	return detected
}

// UpdateProviderInput defines mutable fields on a provider (APIKey non-nil rotates credential).
type UpdateProviderInput struct {
	Slug                *string
	Name                *string
	BaseURL             *string
	IsEnabled           *bool
	APIKey              *string
	AddCredentials      []ProviderCredentialInput
	RemoveCredentialIDs []uuid.UUID
}

// UpdateProvider updates provider metadata/status and optionally rotates its encrypted API key.
func (s *Store) UpdateProvider(ctx context.Context, workspaceID, providerID uuid.UUID, in UpdateProviderInput) (Provider, error) {
	var slug *string
	if in.Slug != nil {
		normalized := strings.ToLower(strings.TrimSpace(*in.Slug))
		if normalized == "" {
			return Provider{}, errors.New("supplier slug cannot be empty")
		}
		slug = &normalized
	}

	var p Provider
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var baseURL *string
		if in.BaseURL != nil {
			trimmed := strings.TrimSpace(*in.BaseURL)
			baseURL = &trimmed
		}
		err := tx.QueryRow(ctx, `
			UPDATE providers
			SET
				name = COALESCE(NULLIF(TRIM($3), ''), name),
				base_url = COALESCE(NULLIF(CASE WHEN protocol='mcp' THEN $4::text ELSE rtrim($4, '/') END, ''), base_url),
				is_enabled = COALESCE($5, is_enabled),
				slug = COALESCE($6, slug),
				config = CASE WHEN $7 OR ($4::text IS NOT NULL AND $4<>base_url) THEN config - 'services' ELSE config END,
				updated_at = NOW()
			WHERE id = $1 AND workspace_id = $2
			RETURNING id, workspace_id, slug, name, protocol, base_url, is_enabled, health_status, cooldown_until, config, created_at
		`, providerID, workspaceID, in.Name, baseURL, in.IsEnabled, slug, in.APIKey != nil || len(in.AddCredentials)+len(in.RemoveCredentialIDs) > 0).Scan(
			&p.ID, &p.WorkspaceID, &p.Slug, &p.Name, &p.Protocol, &p.BaseURL,
			&p.IsEnabled, &p.HealthStatus, &p.CooldownUntil, &p.Config, &p.CreatedAt,
		)
		if err != nil {
			return err
		}

		keys := in.AddCredentials
		rotate := in.APIKey != nil && strings.TrimSpace(*in.APIKey) != ""
		if rotate {
			if len(keys) > 0 || len(in.RemoveCredentialIDs) > 0 {
				return errors.New("api_key cannot be combined with credential pool changes")
			}
			if _, err := tx.Exec(ctx, `
				UPDATE provider_credentials SET is_active = false
				WHERE provider_id = $1 AND workspace_id = $2 AND is_active
			`, providerID, workspaceID); err != nil {
				return err
			}
			keys = []ProviderCredentialInput{{APIKey: *in.APIKey}}
		} else if len(in.RemoveCredentialIDs) > 0 {
			if _, err := tx.Exec(ctx, `
				UPDATE provider_credentials SET is_active = false
				WHERE provider_id = $1 AND workspace_id = $2 AND id = ANY($3) AND is_active
			`, providerID, workspaceID, in.RemoveCredentialIDs); err != nil {
				return err
			}
		}
		if err := s.addProviderCredentials(ctx, tx, workspaceID, providerID, keys); err != nil {
			return err
		}
		return loadProviderCredentialsMetadata(ctx, tx, &p)
	})
	if err == nil {
		s.invalidateCache()
	}
	return p, err
}

// UpdateCapabilityInput defines mutable capability pricing, routing tier, and status fields.
type UpdateCapabilityInput struct {
	HTTPMethod             *string
	Slug                   *string
	Name                   *string
	Description            *string
	InputPriceNanoUSD      *int64
	OutputPriceNanoUSD     *int64
	CacheReadPriceNanoUSD  *int64
	CacheWritePriceNanoUSD *int64
	UnitPriceNanoUSD       *int64
	ProcurementNanoUSD     *int64
	RoutingStrategy        *string
	SoloAutoTier           *int
	ClearSoloAutoTier      bool
	SoloAutoTiers          []int
	SetSoloAutoTiers       bool
	IsEnabled              *bool
}

// UpdateCapability updates capability pricing, routing strategy, solo-auto tiers, and enable status.
func (s *Store) UpdateCapability(ctx context.Context, workspaceID, capID uuid.UUID, in UpdateCapabilityInput) (Capability, error) {
	if in.HTTPMethod != nil {
		method, err := ToolMethod(*in.HTTPMethod)
		if err != nil {
			return Capability{}, err
		}
		in.HTTPMethod = &method
	}
	if in.RoutingStrategy != nil {
		st := strings.ToLower(strings.TrimSpace(*in.RoutingStrategy))
		if !IsValidRoutingStrategy(st) {
			return Capability{}, errors.New("invalid routing_strategy")
		}
		in.RoutingStrategy = &st
	}

	var tiersArr []int32
	setTiers := in.SetSoloAutoTiers || in.SoloAutoTier != nil || in.ClearSoloAutoTier
	if setTiers {
		var single *int
		if !in.ClearSoloAutoTier {
			single = in.SoloAutoTier
		}
		var err error
		tiersArr, in.SoloAutoTier, err = normalizeSoloAutoTiers(in.SoloAutoTiers, single)
		if err != nil {
			return Capability{}, err
		}
		if len(tiersArr) == 0 {
			in.ClearSoloAutoTier = true
		}
	}

	var c Capability
	var tiersDB []int32
	err := s.pool.QueryRow(ctx, `
		UPDATE capabilities
		SET
			metadata = CASE WHEN $18::text IS NULL THEN metadata ELSE jsonb_set(metadata, '{http_method}', to_jsonb($18::text)) END,
			slug = COALESCE(NULLIF(TRIM($17), ''), slug),
			name = COALESCE(NULLIF(TRIM($3), ''), name),
			description = COALESCE($4, description),
			input_price_nano_usd = COALESCE($5, input_price_nano_usd),
			output_price_nano_usd = COALESCE($6, output_price_nano_usd),
			cache_read_price_nano_usd = COALESCE($7, cache_read_price_nano_usd),
			cache_write_price_nano_usd = COALESCE($8, cache_write_price_nano_usd),
			unit_price_nano_usd = COALESCE($9, unit_price_nano_usd),
			procurement_nano_usd = COALESCE($10, procurement_nano_usd),
			routing_strategy = COALESCE($11, routing_strategy),
			solo_auto_tier = CASE WHEN $12::boolean THEN NULL ELSE COALESCE($13, solo_auto_tier) END,
			solo_auto_tiers = CASE WHEN $14::boolean THEN $15::int[] ELSE solo_auto_tiers END,
			is_enabled = COALESCE($16, is_enabled),
			updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2 AND ($18::text IS NULL OR kind='tool')
		RETURNING id, workspace_id, kind, slug, name, description, pricing_unit,
			input_price_nano_usd, output_price_nano_usd, cache_read_price_nano_usd, cache_write_price_nano_usd,
			unit_price_nano_usd, procurement_nano_usd, routing_strategy, solo_auto_tier, solo_auto_tiers, is_enabled, metadata, created_at
	`, capID, workspaceID, in.Name, in.Description,
		in.InputPriceNanoUSD, in.OutputPriceNanoUSD, in.CacheReadPriceNanoUSD, in.CacheWritePriceNanoUSD,
		in.UnitPriceNanoUSD, in.ProcurementNanoUSD, in.RoutingStrategy,
		in.ClearSoloAutoTier, in.SoloAutoTier, setTiers, tiersArr, in.IsEnabled, in.Slug, in.HTTPMethod,
	).Scan(
		&c.ID, &c.WorkspaceID, &c.Kind, &c.Slug, &c.Name, &c.Description,
		&c.PricingUnit, &c.InputPriceNanoUSD, &c.OutputPriceNanoUSD, &c.CacheReadPriceNanoUSD, &c.CacheWritePriceNanoUSD,
		&c.UnitPriceNanoUSD, &c.ProcurementNanoUSD, &c.RoutingStrategy, &c.SoloAutoTier, &tiersDB,
		&c.IsEnabled, &c.Metadata, &c.CreatedAt,
	)
	if err == nil {
		c.SoloAutoTiers = int32SliceToInts(tiersDB, c.SoloAutoTier)
		s.invalidateCache()
	}
	return c, err
}

// MergeCapabilities consolidates all routes from sourceCapID into targetCapID and deletes sourceCapID.
func (s *Store) MergeCapabilities(ctx context.Context, workspaceID, sourceCapID, targetCapID uuid.UUID) (int, error) {
	if sourceCapID == targetCapID {
		return 0, errors.New("source and target capability must be different")
	}
	var moved int
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var srcKind, tgtKind string
		if err := tx.QueryRow(ctx, `SELECT kind FROM capabilities WHERE id = $1 AND workspace_id = $2`, sourceCapID, workspaceID).Scan(&srcKind); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errors.New("source capability not found")
			}
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT kind FROM capabilities WHERE id = $1 AND workspace_id = $2`, targetCapID, workspaceID).Scan(&tgtKind); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errors.New("target capability not found")
			}
			return err
		}
		if srcKind != tgtKind {
			return errors.New("cannot merge capabilities of different kinds")
		}

		// Drop duplicate routes that would violate UNIQUE(capability_id, provider_id, upstream_model)
		if _, err := tx.Exec(ctx, `
			DELETE FROM capability_routes s
			USING capability_routes t
			WHERE s.capability_id = $1
			  AND t.capability_id = $2
			  AND s.provider_id = t.provider_id
			  AND s.upstream_model = t.upstream_model
		`, sourceCapID, targetCapID); err != nil {
			return fmt.Errorf("dedupe routes: %w", err)
		}

		tag, err := tx.Exec(ctx, `
			UPDATE capability_routes
			SET capability_id = $2
			WHERE capability_id = $1
		`, sourceCapID, targetCapID)
		if err != nil {
			return fmt.Errorf("move routes: %w", err)
		}
		moved = int(tag.RowsAffected())

		if _, err := tx.Exec(ctx, `DELETE FROM capabilities WHERE id = $1 AND workspace_id = $2`, sourceCapID, workspaceID); err != nil {
			return fmt.Errorf("delete source capability: %w", err)
		}
		return nil
	})
	if err == nil {
		s.invalidateCache()
	}
	return moved, err
}

func credentialAAD(workspaceID, providerID uuid.UUID) []byte {
	return []byte(workspaceID.String() + ":" + providerID.String())
}
