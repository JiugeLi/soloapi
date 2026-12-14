package gateway

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/google/uuid"
)

// ContextCompactionConfig configures optional automatic conversation summarization before upstream dispatch.
type ContextCompactionConfig struct {
	Enabled            bool   `json:"enabled"`
	ThresholdTokens    int    `json:"threshold_tokens"`
	KeepRecentMessages int    `json:"keep_recent_messages"`
	SummaryModel       string `json:"summary_model"`
}

// RoutingProfile configures a named `solo-auto-<slug>` profile stored in workspaces.solomux_config.
type RoutingProfile struct {
	AllowedModels    []string       `json:"allowed_models"`
	TierModels       map[int]string `json:"tier_models"`
	MinTier          *int           `json:"min_tier"`
	MaxTier          *int           `json:"max_tier"`
	StrategyOverride string         `json:"strategy_override"`
}

// WorkspaceGatewaySettings holds gateway limits, compaction, session capture, and routing profiles from workspaces.solomux_config.
type WorkspaceGatewaySettings struct {
	DefaultModel                 string                    `json:"default_model"`
	MaxInputTokens               int                       `json:"max_input_tokens"`
	SessionCaptureEnabled        bool                      `json:"session_capture_enabled"`
	SessionCaptureRetentionHours int                       `json:"session_capture_retention_hours"`
	ContextCompaction            ContextCompactionConfig   `json:"context_compaction"`
	RoutingProfiles              map[string]RoutingProfile `json:"routing_profiles"`
}

func (h *Handler) loadWorkspaceGatewaySettings(ctx context.Context, wsID uuid.UUID) (WorkspaceGatewaySettings, error) {
	var raw []byte
	if err := h.pool.QueryRow(ctx, `SELECT solomux_config FROM workspaces WHERE id = $1`, wsID).Scan(&raw); err != nil {
		return WorkspaceGatewaySettings{}, err
	}
	var out WorkspaceGatewaySettings
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	// Normalize routing profile map keys to lowercase.
	if len(out.RoutingProfiles) > 0 {
		norm := make(map[string]RoutingProfile, len(out.RoutingProfiles))
		for k, v := range out.RoutingProfiles {
			norm[strings.ToLower(strings.TrimSpace(k))] = v
		}
		out.RoutingProfiles = norm
	}
	return out, nil
}
