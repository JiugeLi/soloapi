package capability

import (
	"math"
	"strconv"
	"strings"
)

// ModelProbeDetail captures an upstream model ID along with auto-detected or reference 4-part USD/1M pricing.
type ModelProbeDetail struct {
	ID              string  `json:"id"`
	InputUSDPer1M   float64 `json:"input_usd_per_1m"`
	OutputUSDPer1M  float64 `json:"output_usd_per_1m"`
	CacheReadUSD1M  float64 `json:"cache_read_usd_per_1m"`
	CacheWriteUSD1M float64 `json:"cache_write_usd_per_1m"`
	PricingSource   string  `json:"pricing_source"` // "upstream_api" | "reference" | "unknown"
}

type refPriceEntry struct {
	patterns      []string
	inUSDPer1M    float64
	outUSDPer1M   float64
	cacheReadUSD  float64
	cacheWriteUSD float64
}

// Built-in reference procurement pricing (USD per 1M tokens) when upstream /v1/models omits pricing.
var referencePriceCatalog = []refPriceEntry{
	{patterns: []string{"deepseek-r1", "deepseek-reasoner"}, inUSDPer1M: 0.55, outUSDPer1M: 2.19, cacheReadUSD: 0.14, cacheWriteUSD: 0.55},
	{patterns: []string{"deepseek-v3", "deepseek-chat", "deepseek-flash", "deepseek-v4"}, inUSDPer1M: 0.27, outUSDPer1M: 1.10, cacheReadUSD: 0.07, cacheWriteUSD: 0.27},
	{patterns: []string{"qwen3.5-4b", "qwen3-4b", "qwen2.5-7b"}, inUSDPer1M: 0.05, outUSDPer1M: 0.15, cacheReadUSD: 0.01, cacheWriteUSD: 0.05},
	{patterns: []string{"qwen3", "qwen2.5", "qwen-plus", "qwen-max"}, inUSDPer1M: 0.20, outUSDPer1M: 0.60, cacheReadUSD: 0.05, cacheWriteUSD: 0.20},
	{patterns: []string{"gpt-4o-mini"}, inUSDPer1M: 0.15, outUSDPer1M: 0.60, cacheReadUSD: 0.075, cacheWriteUSD: 0.15},
	{patterns: []string{"gpt-4o"}, inUSDPer1M: 2.50, outUSDPer1M: 10.00, cacheReadUSD: 1.25, cacheWriteUSD: 2.50},
	{patterns: []string{"gpt-4.1-mini"}, inUSDPer1M: 0.40, outUSDPer1M: 1.60, cacheReadUSD: 0.10, cacheWriteUSD: 0.40},
	{patterns: []string{"gpt-4.1-nano"}, inUSDPer1M: 0.10, outUSDPer1M: 0.40, cacheReadUSD: 0.025, cacheWriteUSD: 0.10},
	{patterns: []string{"gpt-4.1"}, inUSDPer1M: 2.00, outUSDPer1M: 8.00, cacheReadUSD: 0.50, cacheWriteUSD: 2.00},
	{patterns: []string{"o3-mini", "o4-mini"}, inUSDPer1M: 1.10, outUSDPer1M: 4.40, cacheReadUSD: 0.275, cacheWriteUSD: 1.10},
	{patterns: []string{"claude-3-5-haiku", "claude-haiku"}, inUSDPer1M: 0.80, outUSDPer1M: 4.00, cacheReadUSD: 0.08, cacheWriteUSD: 1.00},
	{patterns: []string{"claude-sonnet-4", "claude-3-7-sonnet", "claude-3-5-sonnet"}, inUSDPer1M: 3.00, outUSDPer1M: 15.00, cacheReadUSD: 0.30, cacheWriteUSD: 3.75},
	{patterns: []string{"claude-opus-4", "claude-3-opus"}, inUSDPer1M: 15.00, outUSDPer1M: 75.00, cacheReadUSD: 1.50, cacheWriteUSD: 18.75},
	{patterns: []string{"gemini-2.5-flash", "gemini-2.0-flash"}, inUSDPer1M: 0.15, outUSDPer1M: 0.60, cacheReadUSD: 0.0375, cacheWriteUSD: 0.15},
	{patterns: []string{"gemini-2.5-pro"}, inUSDPer1M: 1.25, outUSDPer1M: 10.00, cacheReadUSD: 0.3125, cacheWriteUSD: 1.25},
}

// LookupReferencePricing returns built-in 4-part reference USD/1M pricing for well-known model families.
func LookupReferencePricing(modelID string) (inUSDPer1M, outUSDPer1M, cacheReadUSD, cacheWriteUSD float64, ok bool) {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	if lower == "" {
		return 0, 0, 0, 0, false
	}
	for _, entry := range referencePriceCatalog {
		for _, pat := range entry.patterns {
			if strings.Contains(lower, pat) {
				return entry.inUSDPer1M, entry.outUSDPer1M, entry.cacheReadUSD, entry.cacheWriteUSD, true
			}
		}
	}
	return 0, 0, 0, 0, false
}

// ParseUpstreamTokenPriceTo1M converts an OpenRouter/aggregator per-token price (string or number) to USD per 1M tokens.
func ParseUpstreamTokenPriceTo1M(v any) (float64, bool) {
	var perToken float64
	switch val := v.(type) {
	case float64:
		perToken = val
	case int:
		perToken = float64(val)
	case string:
		trimmed := strings.TrimSpace(val)
		if trimmed == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			return 0, false
		}
		perToken = f
	default:
		return 0, false
	}
	if perToken < 0 || math.IsNaN(perToken) || math.IsInf(perToken, 0) {
		return 0, false
	}
	per1M := math.Round(perToken*1_000_000*10000) / 10000
	return per1M, true
}
