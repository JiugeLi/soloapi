package gateway

import (
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/capability"
	"github.com/JiugeLi/soloapi/internal/gateway/protocol"
)

const (
	defaultUnsampledLatencyMS = 500.0
	negativeCacheTTL          = 10 * time.Minute
)

// RouteMetricSnapshot exposes live EWMA latency and reliability stats per route.
type RouteMetricSnapshot struct {
	RouteID             uuid.UUID `json:"route_id"`
	EWMATTFBMS          float64   `json:"ewma_ttfb_ms"`
	Samples             int64     `json:"samples"`
	Errors              int64     `json:"errors"`
	EWMAErrorRate       float64   `json:"ewma_error_rate"`
	EffectiveLatencyMS  float64   `json:"effective_latency_ms"`
	LastUpdated         time.Time `json:"last_updated"`
}

type routeMetricState struct {
	ewmaTTFBMS    float64
	ewmaErrorRate float64
	samples       int64
	errors        int64
	lastUpdated   time.Time
}

// RouteMetricsTracker maintains an in-memory EWMA latency & error-rate table per capability route.
type RouteMetricsTracker struct {
	mu    sync.RWMutex
	stats map[uuid.UUID]*routeMetricState
}

// NewRouteMetricsTracker creates an empty metrics tracker.
func NewRouteMetricsTracker() *RouteMetricsTracker {
	return &RouteMetricsTracker{
		stats: make(map[uuid.UUID]*routeMetricState),
	}
}

// Record updates the route's EWMA TTFB (in milliseconds) and EWMA error rate.
func (t *RouteMetricsTracker) Record(routeID uuid.UUID, ttfbMS int, failed bool) {
	if t == nil || routeID == uuid.Nil {
		return
	}
	if ttfbMS < 1 {
		ttfbMS = 1
	}
	now := time.Now()

	t.mu.Lock()
	defer t.mu.Unlock()

	st, ok := t.stats[routeID]
	if !ok {
		st = &routeMetricState{}
		t.stats[routeID] = st
	}
	st.samples++
	st.lastUpdated = now

	if failed {
		st.errors++
		if st.samples == 1 {
			st.ewmaTTFBMS = defaultUnsampledLatencyMS
			st.ewmaErrorRate = 1.0
		} else {
			st.ewmaErrorRate = 0.7*st.ewmaErrorRate + 0.3*1.0
		}
		return
	}

	if st.samples == 1 || st.ewmaTTFBMS == 0 {
		st.ewmaTTFBMS = float64(ttfbMS)
	} else {
		st.ewmaTTFBMS = 0.7*st.ewmaTTFBMS + 0.3*float64(ttfbMS)
	}
	st.ewmaErrorRate = 0.7 * st.ewmaErrorRate
}

// EffectiveLatencyScore computes the latency-first score: ewmaTTFB * (1 + errorRate * 5).
func (t *RouteMetricsTracker) EffectiveLatencyScore(routeID uuid.UUID) float64 {
	if t == nil {
		return defaultUnsampledLatencyMS
	}
	t.mu.RLock()
	st, ok := t.stats[routeID]
	if !ok || st.samples == 0 {
		t.mu.RUnlock()
		return defaultUnsampledLatencyMS
	}
	score := st.ewmaTTFBMS * (1.0 + st.ewmaErrorRate*5.0)
	t.mu.RUnlock()
	return score
}

// Snapshot returns a point-in-time copy of all tracked route metrics.
func (t *RouteMetricsTracker) Snapshot() []RouteMetricSnapshot {
	if t == nil {
		return nil
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]RouteMetricSnapshot, 0, len(t.stats))
	for id, st := range t.stats {
		out = append(out, RouteMetricSnapshot{
			RouteID:            id,
			EWMATTFBMS:         math.Round(st.ewmaTTFBMS*10) / 10,
			Samples:            st.samples,
			Errors:             st.errors,
			EWMAErrorRate:      math.Round(st.ewmaErrorRate*1000) / 1000,
			EffectiveLatencyMS: math.Round(st.ewmaTTFBMS*(1.0+st.ewmaErrorRate*5.0)*10) / 10,
			LastUpdated:        st.lastUpdated,
		})
	}
	return out
}

// ProtocolNegativeCache remembers upstream endpoints that rejected a protocol (e.g. /v1/responses -> 404).
type ProtocolNegativeCache struct {
	mu      sync.RWMutex
	entries map[string]time.Time
}

// NewProtocolNegativeCache initializes an empty protocol negative cache.
func NewProtocolNegativeCache() *ProtocolNegativeCache {
	return &ProtocolNegativeCache{
		entries: make(map[string]time.Time),
	}
}

func negKey(providerID uuid.UUID, upstreamModel string, proto protocol.Protocol) string {
	return fmt.Sprintf("%s:%s:%s", providerID, upstreamModel, proto)
}

// IsUnsupported reports whether (providerID, upstreamModel, proto) is actively negative-cached.
func (c *ProtocolNegativeCache) IsUnsupported(providerID uuid.UUID, upstreamModel string, proto protocol.Protocol) bool {
	if c == nil {
		return false
	}
	k := negKey(providerID, upstreamModel, proto)
	c.mu.RLock()
	exp, ok := c.entries[k]
	c.mu.RUnlock()
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		c.mu.Lock()
		delete(c.entries, k)
		c.mu.Unlock()
		return false
	}
	return true
}

// MarkUnsupported caches that (providerID, upstreamModel) rejected proto for negativeCacheTTL.
func (c *ProtocolNegativeCache) MarkUnsupported(providerID uuid.UUID, upstreamModel string, proto protocol.Protocol) {
	if c == nil {
		return
	}
	k := negKey(providerID, upstreamModel, proto)
	c.mu.Lock()
	c.entries[k] = time.Now().Add(negativeCacheTTL)
	c.mu.Unlock()
}

// ResolvedCandidate pairs a capability.RouteCandidate with its effective wire protocol for this request.
type ResolvedCandidate struct {
	capability.RouteCandidate
	EffectiveProtocol protocol.Protocol
}

// OrderCandidates resolves effective protocols and orders candidate routes by the capability's routing_strategy,
// keeping healthy routes ahead of cooling-down routes (cooldown-last-resort).
func OrderCandidates(
	candidates []capability.RouteCandidate,
	strategy string,
	clientProto protocol.Protocol,
	metrics *RouteMetricsTracker,
	negCache *ProtocolNegativeCache,
) []ResolvedCandidate {
	return OrderCandidatesWithAffinity(candidates, strategy, clientProto, metrics, negCache, "")
}

// OrderCandidatesWithAffinity resolves effective protocols and orders candidate routes by strategy,
// using affinityKey to stabilize weighted round-robin selection across conversation turns for prompt cache affinity.
func OrderCandidatesWithAffinity(
	candidates []capability.RouteCandidate,
	strategy string,
	clientProto protocol.Protocol,
	metrics *RouteMetricsTracker,
	negCache *ProtocolNegativeCache,
	affinityKey string,
) []ResolvedCandidate {
	var healthy, cooling []ResolvedCandidate
	for _, c := range candidates {
		unsupportedResp := negCache != nil && negCache.IsUnsupported(c.ProviderID, c.UpstreamModel, protocol.ProtocolOpenAIResponses)
		eff := protocol.NormalizeUpstreamProtocol(c.UpstreamProtocol, c.Protocol, clientProto, unsupportedResp)
		rc := ResolvedCandidate{
			RouteCandidate:    c,
			EffectiveProtocol: eff,
		}
		if c.IsCooldown {
			cooling = append(cooling, rc)
		} else {
			healthy = append(healthy, rc)
		}
	}

	sortGroup(healthy, strategy, clientProto, metrics, affinityKey)
	sortGroup(cooling, strategy, clientProto, metrics, affinityKey)
	return append(healthy, cooling...)
}

func effectiveProcurementScore(c ResolvedCandidate) int64 {
	// Blended estimate weighted 1x input + 3x output. Routes without explicit cost fall to the back if priced routes exist.
	if c.ProcurementInputNanoUSD == 0 && c.ProcurementOutputNanoUSD == 0 {
		return math.MaxInt64 / 2
	}
	return c.ProcurementInputNanoUSD + 3*c.ProcurementOutputNanoUSD
}

func sortGroup(group []ResolvedCandidate, strategy string, clientProto protocol.Protocol, metrics *RouteMetricsTracker, affinityKey string) {
	if len(group) <= 1 {
		return
	}
	switch strategy {
	case "price_first":
		sort.SliceStable(group, func(i, j int) bool {
			pi := effectiveProcurementScore(group[i])
			pj := effectiveProcurementScore(group[j])
			if pi != pj {
				return pi < pj
			}
			ei := group[i].EffectiveProtocol == clientProto
			ej := group[j].EffectiveProtocol == clientProto
			if ei != ej {
				return ei
			}
			return group[i].Priority < group[j].Priority
		})
	case "latency_first":
		sort.SliceStable(group, func(i, j int) bool {
			li := metrics.EffectiveLatencyScore(group[i].RouteID)
			lj := metrics.EffectiveLatencyScore(group[j].RouteID)
			if math.Abs(li-lj) > 0.5 {
				return li < lj
			}
			ei := group[i].EffectiveProtocol == clientProto
			ej := group[j].EffectiveProtocol == clientProto
			if ei != ej {
				return ei
			}
			return group[i].Priority < group[j].Priority
		})
	case "weighted_rr":
		var exact, bridged []ResolvedCandidate
		for _, c := range group {
			if c.EffectiveProtocol == clientProto {
				exact = append(exact, c)
			} else {
				bridged = append(bridged, c)
			}
		}
		weightedShuffleInPlace(exact, affinityKey)
		weightedShuffleInPlace(bridged, affinityKey)
		copy(group, append(exact, bridged...))
	default: // "priority"
		sort.SliceStable(group, func(i, j int) bool {
			if group[i].Priority != group[j].Priority {
				return group[i].Priority < group[j].Priority
			}
			ei := group[i].EffectiveProtocol == clientProto
			ej := group[j].EffectiveProtocol == clientProto
			if ei != ej {
				return ei
			}
			return group[i].Weight > group[j].Weight
		})
	}
}

// Efraimidis-Spirakis weighted shuffle without replacement. When affinityKey is non-empty,
// draws deterministic U in (0, 1) via SeededUnit(affinityKey + ":" + RouteID) so turns of the same conversation hit the same route.
func weightedShuffleInPlace(items []ResolvedCandidate, affinityKey string) {
	if len(items) <= 1 {
		return
	}
	type scored struct {
		item ResolvedCandidate
		key  float64
	}
	arr := make([]scored, len(items))
	for i, it := range items {
		w := float64(it.Weight)
		if w <= 0 {
			arr[i] = scored{item: it, key: -1}
			continue
		}
		var u float64
		if affinityKey != "" {
			u = SeededUnit(affinityKey + ":" + it.RouteID.String())
		} else {
			u = rand.Float64()
		}
		if u <= 1e-12 {
			u = 1e-12
		}
		// Higher weight => higher probability of larger key U^(1/w).
		arr[i] = scored{item: it, key: math.Pow(u, 1.0/w)}
	}
	sort.Slice(arr, func(i, j int) bool {
		return arr[i].key > arr[j].key
	})
	for i := range items {
		items[i] = arr[i].item
	}
}
