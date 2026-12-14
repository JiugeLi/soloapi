package gateway

import (
	"fmt"
	"strings"

	"github.com/JiugeLi/soloapi/internal/capability"
)

// ClassifyComplexity scores a chat request into solo-auto tiers T0..T3 using pure CPU heuristics.
func ClassifyComplexity(messages []any, hasTools bool) (tier int, reason string) {
	var totalChars int
	var lastUserText strings.Builder

	for _, raw := range messages {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		role, _ := m["role"].(string)
		text := extractMessageText(m["content"])
		totalChars += len(text)
		if role == "user" {
			lastUserText.Reset()
			lastUserText.WriteString(text)
		}
	}

	prompt := strings.ToLower(lastUserText.String())
	score := 0
	var reasons []string

	if hasTools {
		score += 2
		reasons = append(reasons, "tools")
	}
	if len(messages) >= 8 || totalChars >= 4000 {
		score += 2
		reasons = append(reasons, "long_context")
	} else if len(messages) >= 4 || totalChars >= 1000 {
		score += 1
		reasons = append(reasons, "medium_context")
	}

	complexKeywords := []string{
		"architecture", "refactor", "distributed", "database", "postgresql",
		"concurrency", "kubernetes", "algorithm", "proof", "security",
		"架构", "重构", "并发", "分布式", "设计方案", "源码分析", "性能优化",
	}
	for _, kw := range complexKeywords {
		if strings.Contains(prompt, kw) {
			score += 2
			reasons = append(reasons, "complex_keyword:"+kw)
			break
		}
	}

	codeIndicators := []string{"```", "func ", "class ", "select ", "implement ", "debug "}
	for _, ind := range codeIndicators {
		if strings.Contains(prompt, ind) {
			score++
			reasons = append(reasons, "code")
			break
		}
	}

	switch {
	case score >= 4:
		tier = 3
	case score == 3:
		tier = 2
	case score >= 1:
		tier = 1
	default:
		tier = 0
	}

	if len(reasons) == 0 {
		return tier, fmt.Sprintf("tier=%d simple", tier)
	}
	return tier, fmt.Sprintf("tier=%d (%s)", tier, strings.Join(reasons, ","))
}

// SelectSoloAutoModel picks the enabled tiered model closest to targetTier (preferring exact, then higher, then lower).
// A model may belong to multiple tiers via SoloAutoTiers.
func SelectSoloAutoModel(models []capability.Capability, targetTier int) (capability.Capability, bool) {
	var (
		best      capability.Capability
		found     bool
		bestScore = 1000
	)

	for _, m := range models {
		tiers := m.SoloAutoTiers
		if len(tiers) == 0 && m.SoloAutoTier != nil {
			tiers = []int{*m.SoloAutoTier}
		}
		if len(tiers) == 0 {
			continue
		}
		for _, t := range tiers {
			diff := t - targetTier
			var distance int
			if diff == 0 {
				distance = 0
			} else if diff > 0 {
				// Prefer stepping up before stepping down.
				distance = diff * 2
			} else {
				distance = (-diff)*2 + 1
			}
			if !found || distance < bestScore {
				best = m
				bestScore = distance
				found = true
			}
		}
	}
	return best, found
}

func extractMessageText(content any) string {
	switch v := content.(type) {
	case string:
		return v
	case []any:
		var b strings.Builder
		for _, part := range v {
			if pm, ok := part.(map[string]any); ok {
				if t, ok := pm["text"].(string); ok {
					b.WriteString(t)
					b.WriteByte(' ')
				}
			}
		}
		return b.String()
	default:
		return ""
	}
}
