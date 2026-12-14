package gateway

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/JiugeLi/soloapi/internal/capability"
)

var (
	ErrNoTieredModels        = errors.New("no solo-auto tiered models available")
	ErrInvalidRoutingProfile = errors.New("invalid or unknown solo-auto routing profile")
)

var validProfileSlugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// ParseSoloAutoModel parses "solo-auto" (empty profileSlug) or "solo-auto-<slug>".
// Returns (false, "", false) for normal explicit model slugs.
func ParseSoloAutoModel(requested string) (isAuto bool, profileSlug string, valid bool) {
	cleaned := strings.ToLower(strings.TrimSpace(requested))
	if cleaned == "solo-auto" {
		return true, "", true
	}
	if !strings.HasPrefix(cleaned, "solo-auto-") {
		return false, "", false
	}
	slug := strings.TrimPrefix(cleaned, "solo-auto-")
	if !validProfileSlugRE.MatchString(slug) {
		return true, slug, false
	}
	return true, slug, true
}

// SoloAutoDecision captures the deterministic routing outcome shared by live requests and the simulator.
type SoloAutoDecision struct {
	BaseTier  int                   `json:"base_tier"`
	Tier      int                   `json:"tier"`
	Escalated bool                  `json:"escalated"`
	StuckLoop string                `json:"stuck_loop,omitempty"`
	Profile   string                `json:"profile,omitempty"`
	Reason    string                `json:"reason"`
	Model     capability.Capability `json:"selected_model"`
}

// DetectStuckLoop inspects recent messages for repeated consecutive tool errors or identical tool calls,
// returning a non-empty reason when stuck-loop tier escalation should engage.
func DetectStuckLoop(messages []any) string {
	if len(messages) < 3 {
		return ""
	}
	errStreak := 0
	var prevToolSig string
	repeatToolCount := 0

	start := max(0, len(messages)-8)
	for _, raw := range messages[start:] {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		role, _ := m["role"].(string)
		if role == "tool" {
			txt := strings.ToLower(extractMessageText(m["content"]))
			if strings.Contains(txt, "error") || strings.Contains(txt, "failed") || strings.Contains(txt, "exception") || m["is_error"] == true {
				errStreak++
			} else {
				errStreak = 0
			}
		}
		if parts, ok := m["content"].([]any); ok {
			for _, partRaw := range parts {
				part, ok := partRaw.(map[string]any)
				if !ok {
					continue
				}
				if part["type"] == "tool_result" {
					txt := strings.ToLower(extractMessageText(part["content"]))
					if part["is_error"] == true || strings.Contains(txt, "error") || strings.Contains(txt, "failed") {
						errStreak++
					} else {
						errStreak = 0
					}
				}
			}
		}
		if role == "assistant" {
			if calls, ok := m["tool_calls"].([]any); ok && len(calls) > 0 {
				if first, ok := calls[0].(map[string]any); ok {
					if fn, ok := first["function"].(map[string]any); ok {
						sig := fmt.Sprintf("%v:%v", fn["name"], fn["arguments"])
						if sig == prevToolSig && sig != ":" {
							repeatToolCount++
						} else {
							prevToolSig = sig
							repeatToolCount = 1
						}
					}
				}
			}
		}
	}

	if errStreak >= 2 {
		return fmt.Sprintf("repeated_tool_errors:%d", errStreak)
	}
	if repeatToolCount >= 2 {
		return fmt.Sprintf("repeated_tool_call:%d", repeatToolCount)
	}
	return ""
}

// ResolveSoloAutoDecision executes the shared routing decision used by both live dispatch and the simulator.
func ResolveSoloAutoDecision(
	models []capability.Capability,
	messages []any,
	hasTools bool,
	profileSlug string,
	profile *RoutingProfile,
) (SoloAutoDecision, error) {
	baseTier, reason := ClassifyComplexity(messages, hasTools)
	tier := baseTier
	stuckLoop := DetectStuckLoop(messages)
	escalated := false
	if stuckLoop != "" && tier < 3 {
		tier++
		escalated = true
		reason = fmt.Sprintf("%s; escalated=%d (%s)", reason, tier, stuckLoop)
	}

	pool := models
	if profileSlug != "" {
		if profile == nil {
			return SoloAutoDecision{}, fmt.Errorf("%w: %s", ErrInvalidRoutingProfile, profileSlug)
		}
		if profile.MinTier != nil && tier < *profile.MinTier {
			tier = *profile.MinTier
		}
		if profile.MaxTier != nil && tier > *profile.MaxTier {
			tier = *profile.MaxTier
		}
		if preferredSlug, ok := profile.TierModels[tier]; ok && strings.TrimSpace(preferredSlug) != "" {
			for _, m := range pool {
				if m.Slug == preferredSlug {
					return SoloAutoDecision{
						BaseTier:  baseTier,
						Tier:      tier,
						Escalated: escalated,
						StuckLoop: stuckLoop,
						Profile:   profileSlug,
						Reason:    fmt.Sprintf("profile=%s %s", profileSlug, reason),
						Model:     m,
					}, nil
				}
			}
		}
		if len(profile.AllowedModels) > 0 {
			filtered := make([]capability.Capability, 0, len(pool))
			for _, m := range pool {
				if slices.Contains(profile.AllowedModels, m.Slug) {
					filtered = append(filtered, m)
				}
			}
			pool = filtered
		}
		reason = fmt.Sprintf("profile=%s %s", profileSlug, reason)
	}

	chosen, ok := SelectSoloAutoModel(pool, tier)
	if !ok {
		return SoloAutoDecision{}, ErrNoTieredModels
	}
	return SoloAutoDecision{
		BaseTier:  baseTier,
		Tier:      tier,
		Escalated: escalated,
		StuckLoop: stuckLoop,
		Profile:   profileSlug,
		Reason:    reason,
		Model:     chosen,
	}, nil
}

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
