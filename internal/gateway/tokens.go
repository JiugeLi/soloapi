package gateway

import (
	"encoding/binary"
	"fmt"
	"math"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/JiugeLi/soloapi/internal/gateway/protocol"
)

const (
	// MaxInputTokens caps maximum admitted input tokens across all workspaces.
	MaxInputTokens = 272_000

	// KnownImageTokenBudget estimates token usage for an image whose dimensions fit standard tiles.
	KnownImageTokenBudget = 1_024
	// UnknownImageTokenBudget is used for remote URL / file_id images without inline dimensions.
	UnknownImageTokenBudget = 1_600

	// UsageAnomalyFactor and UsageAnomalyMarginTokens bound implausible upstream prompt token reports.
	UsageAnomalyFactor       = 4
	UsageAnomalyMarginTokens = 32_768
)

// UsageAnomaly records when an upstream reported implausibly more input tokens than admitted.
type UsageAnomaly struct {
	ProviderInputTokens         int `json:"provider_input_tokens"`
	ProviderCacheReadTokens     int `json:"provider_cache_read_tokens"`
	ProviderCacheCreationTokens int `json:"provider_cache_creation_tokens"`
	AdmittedInputTokens         int `json:"admitted_input_tokens"`
}

// EffectiveInputTokenLimit clamps configured workspace input limits into (0, MaxInputTokens].
func EffectiveInputTokenLimit(configured int) int {
	if configured > 0 {
		return min(MaxInputTokens, configured)
	}
	return MaxInputTokens
}

type imagePayloadRef struct {
	container any
	skipKey   string
	tokens    int
}

func detectImagePayload(part map[string]any) *imagePayloadRef {
	pType, _ := part["type"].(string)
	switch pType {
	case "image_url", "input_image":
		var urlStr string
		container := any(part)
		skipKey := "image_url"
		if s, ok := part["image_url"].(string); ok {
			urlStr = s
		} else if obj, ok := part["image_url"].(map[string]any); ok {
			urlStr, _ = obj["url"].(string)
			container = obj
			skipKey = "url"
		}
		if urlStr == "" {
			if fid, ok := part["file_id"].(string); ok && fid != "" {
				return &imagePayloadRef{container: part, tokens: UnknownImageTokenBudget}
			}
			return nil
		}
		lower := strings.ToLower(urlStr[:min(len(urlStr), 64)])
		if strings.HasPrefix(lower, "data:image/") && strings.Contains(lower, ";base64,") {
			return &imagePayloadRef{container: container, skipKey: skipKey, tokens: KnownImageTokenBudget}
		}
		return &imagePayloadRef{container: part, tokens: UnknownImageTokenBudget}
	case "image":
		src, ok := part["source"].(map[string]any)
		if !ok {
			return nil
		}
		mediaType, _ := src["media_type"].(string)
		if strings.HasPrefix(strings.ToLower(mediaType), "image/") {
			if _, hasData := src["data"].(string); hasData {
				return &imagePayloadRef{container: src, skipKey: "data", tokens: KnownImageTokenBudget}
			}
		}
		return &imagePayloadRef{container: part, tokens: UnknownImageTokenBudget}
	default:
		return nil
	}
}

// EstimateInputTokens conservatively estimates input tokens for JSON request bodies up to limit,
// returning (tokens, usageBound) without external tokenizer dependencies.
func EstimateInputTokens(body map[string]any, limit int) (tokens int, usageBound int) {
	if limit <= 0 {
		limit = MaxInputTokens
	}
	total := 3
	imageAllowance := 0

	var visit func(val any, depth int, parentImg *imagePayloadRef)
	visit = func(val any, depth int, parentImg *imagePayloadRef) {
		if total > limit || val == nil {
			return
		}
		if depth > 64 {
			total = limit + 1
			return
		}
		switch v := val.(type) {
		case string:
			total += countTextTokens(v)
		case []any:
			for _, item := range v {
				total += 4
				visit(item, depth+1, nil)
				if total > limit {
					return
				}
			}
		case map[string]any:
			ownImg := detectImagePayload(v)
			if ownImg != nil {
				total += ownImg.tokens
				if UnknownImageTokenBudget > ownImg.tokens {
					imageAllowance += UnknownImageTokenBudget - ownImg.tokens
				}
			}
			for k, item := range v {
				if total > limit {
					return
				}
				total += 4
				total += countTextTokens(k)
				if ownImg != nil && sameContainer(ownImg.container, v) && ownImg.skipKey == k {
					continue
				}
				if parentImg != nil && sameContainer(parentImg.container, v) && parentImg.skipKey == k {
					continue
				}
				visit(item, depth+1, ownImg)
			}
		case float64, int, int64, bool:
			total++
		default:
			total += countTextTokens(fmt.Sprint(v))
		}
	}

	visit(body, 0, nil)
	return total, min(limit, total+imageAllowance)
}

func sameContainer(a, b any) bool {
	return reflect.ValueOf(a).Pointer() == reflect.ValueOf(b).Pointer()
}

func countTextTokens(s string) int {
	if s == "" {
		return 0
	}
	asciiChars := 0
	nonASCII := 0
	for i := 0; i < len(s); {
		if s[i] < utf8.RuneSelf {
			// Eight high bits clear means eight one-byte runes.
			if len(s)-i >= 8 && binary.LittleEndian.Uint64([]byte(s[i:i+8]))&0x8080808080808080 == 0 {
				asciiChars += 8
				i += 8
			} else {
				asciiChars++
				i++
			}
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		nonASCII++
		i += size
	}
	// Approximate cl100k_base density: ~4 ASCII chars/token, ~1.5 non-ASCII runes/token.
	tok := (asciiChars+3)/4 + (nonASCII*2+2)/3
	if tok == 0 {
		return 1
	}
	return tok
}

// BodyCoversInput reports whether the forwarded JSON body constitutes the entire model input
// (so gateway admission counts may bound implausible upstream prompt token reports).
func BodyCoversInput(body map[string]any) bool {
	if body == nil {
		return true
	}
	for _, k := range []string{"previous_response_id", "conversation", "container"} {
		if v, ok := body[k]; ok && v != nil && fmt.Sprint(v) != "" {
			return false
		}
	}
	if mcp, ok := body["mcp_servers"].([]any); ok && len(mcp) > 0 {
		return false
	}
	tools, ok := body["tools"].([]any)
	if !ok {
		return true
	}
	for _, raw := range tools {
		tool, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		t, _ := tool["type"].(string)
		if t != "" {
			if t != "function" && t != "custom" {
				return false
			}
		} else {
			name, _ := tool["name"].(string)
			if strings.TrimSpace(name) == "" {
				return false
			}
		}
	}
	return true
}

// CapAnomalousUsage caps implausibly inflated upstream input token reports at admittedInputTokens
// while proportionally scaling cache token subsets and leaving output tokens untouched.
func CapAnomalousUsage(u protocol.Usage, admittedInputTokens int) (protocol.Usage, *UsageAnomaly) {
	if admittedInputTokens <= 0 {
		return u, nil
	}
	ceiling := max(admittedInputTokens*UsageAnomalyFactor, admittedInputTokens+UsageAnomalyMarginTokens)
	if u.InputTokens <= ceiling {
		return u, nil
	}
	billed := admittedInputTokens
	scale := float64(billed) / float64(u.InputTokens)
	cacheRead := int(math.Floor(float64(u.CacheReadTokens) * scale))
	cacheCreation := min(int(math.Floor(float64(u.CacheCreationTokens)*scale)), max(0, billed-cacheRead))
	anomaly := &UsageAnomaly{
		ProviderInputTokens:         u.InputTokens,
		ProviderCacheReadTokens:     u.CacheReadTokens,
		ProviderCacheCreationTokens: u.CacheCreationTokens,
		AdmittedInputTokens:         billed,
	}
	u.InputTokens = billed
	u.CacheReadTokens = cacheRead
	u.CacheCreationTokens = cacheCreation
	return u, anomaly
}
