package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/gateway/protocol"
)

const (
	CompactionMinThreshold     = 1_000
	CompactionDefaultThreshold = 120_000
	CompactionMaxThreshold     = 272_000
	CompactionDefaultKeep      = 4
	CompactionMaxKeep          = 20
	compactionMarker           = "[SoloAPI context compaction]"
)

// CompactionShape distinguishes OpenAI Chat, Anthropic Messages, and OpenAI Responses turn layouts.
type CompactionShape string

const (
	ShapeChat      CompactionShape = "chat"
	ShapeAnthropic CompactionShape = "anthropic"
	ShapeResponses CompactionShape = "responses"
)

// CompactionPlan identifies the leading system turns, cut index, and optional user anchor turn.
type CompactionPlan struct {
	HeadEnd int
	Cut     int
	Total   int
	Anchor  int // -1 when not anchored
}

func normalizeKeepRecent(keep int) int {
	if keep <= 0 {
		keep = CompactionDefaultKeep
	}
	if keep > CompactionMaxKeep {
		keep = CompactionMaxKeep
	}
	return keep
}

func effectiveCompactionThreshold(configured int) int {
	if configured <= 0 {
		return CompactionDefaultThreshold
	}
	if configured < CompactionMinThreshold {
		return CompactionMinThreshold
	}
	if configured > CompactionMaxThreshold {
		return CompactionMaxThreshold
	}
	return configured
}

func compactionMessagesKey(shape CompactionShape) string {
	if shape == ShapeResponses {
		return "input"
	}
	return "messages"
}

func compactionRole(msg any, shape CompactionShape) string {
	m, ok := msg.(map[string]any)
	if !ok {
		return ""
	}
	if shape == ShapeResponses {
		if r, _ := m["role"].(string); r != "" {
			return r
		}
		t, _ := m["type"].(string)
		return t
	}
	r, _ := m["role"].(string)
	return r
}

func isSystemTurn(msg any, shape CompactionShape) bool {
	if shape == ShapeAnthropic {
		return false
	}
	r := compactionRole(msg, shape)
	return r == "system" || r == "developer"
}

func carriesToolOutput(msg any, shape CompactionShape) bool {
	m, ok := msg.(map[string]any)
	if !ok {
		return false
	}
	r := compactionRole(msg, shape)
	if shape == ShapeResponses {
		return r == "function_call_output" || r == "local_shell_call_output" || r == "custom_tool_call_output"
	}
	if r == "tool" || r == "function" {
		return true
	}
	if parts, ok := m["content"].([]any); ok {
		for _, p := range parts {
			if pm, ok := p.(map[string]any); ok && pm["type"] == "tool_result" {
				return true
			}
		}
	}
	return false
}

func isSafeCut(msg any, shape CompactionShape) bool {
	m, ok := msg.(map[string]any)
	if !ok {
		return false
	}
	if carriesToolOutput(m, shape) {
		return false
	}
	if shape == ShapeResponses {
		itemType, _ := m["type"].(string)
		if itemType == "" {
			itemType = "message"
		}
		role, _ := m["role"].(string)
		return itemType == "message" && role == "user"
	}
	return compactionRole(m, shape) == "user"
}

func isStepStart(messages []any, idx int, shape CompactionShape) bool {
	m, ok := messages[idx].(map[string]any)
	if !ok || carriesToolOutput(m, shape) {
		return false
	}
	if shape == ShapeResponses {
		if idx > 0 {
			if prev, ok := messages[idx-1].(map[string]any); ok && prev["type"] == "reasoning" {
				return false
			}
		}
		itemType, _ := m["type"].(string)
		if itemType == "" {
			itemType = "message"
		}
		if itemType == "message" {
			role, _ := m["role"].(string)
			return role == "assistant"
		}
		return itemType == "reasoning" || itemType == "function_call" || itemType == "local_shell_call" || itemType == "custom_tool_call"
	}
	return compactionRole(m, shape) == "assistant"
}

// PlanCompaction finds a safe boundary in messages that preserves leading system turns
// and never splits a tool-call/tool-result pair. Returns nil when no safe compaction exists.
func PlanCompaction(messages []any, shape CompactionShape, keepRecent int) *CompactionPlan {
	if len(messages) < 3 {
		return nil
	}
	keep := normalizeKeepRecent(keepRecent)
	headEnd := 0
	for headEnd < len(messages) && isSystemTurn(messages[headEnd], shape) {
		headEnd++
	}

	boundary := max(headEnd, len(messages)-keep)
	cut := boundary
	for cut < len(messages) && !isSafeCut(messages[cut], shape) {
		cut++
	}
	if cut < len(messages) && cut > headEnd {
		return &CompactionPlan{HeadEnd: headEnd, Cut: cut, Total: len(messages), Anchor: -1}
	}

	// Agent loop fallback: retain latest plain user task turn verbatim and cut at an assistant step boundary.
	anchor := -1
	for i := len(messages) - 1; i >= headEnd; i-- {
		if isSafeCut(messages[i], shape) {
			anchor = i
			break
		}
	}
	if anchor < 0 {
		return nil
	}
	var steps []int
	for i := anchor + 1; i < len(messages); i++ {
		if isStepStart(messages, i, shape) {
			steps = append(steps, i)
		}
	}
	if len(steps) == 0 {
		return nil
	}
	stepCut := steps[0]
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i] <= boundary {
			stepCut = steps[i]
			break
		}
	}
	if stepCut-headEnd < 2 {
		return nil
	}
	return &CompactionPlan{HeadEnd: headEnd, Cut: stepCut, Total: len(messages), Anchor: anchor}
}

func makeCompactionNoteMessage(shape CompactionShape, summary string) map[string]any {
	note := compactionMarker + " Earlier turns of this conversation were summarized to fit the context budget.\n\n" + strings.TrimSpace(summary)
	if shape == ShapeResponses {
		return map[string]any{
			"type": "message",
			"role": "user",
			"content": []map[string]any{
				{"type": "input_text", "text": note},
			},
		}
	}
	return map[string]any{
		"role":    "user",
		"content": note,
	}
}

// ApplyCompaction rebuilds payload with the summary checkpoint in place of compacted turns,
// keeping tools, generation settings, leading system turns, optional anchor, and recent turns intact.
func ApplyCompaction(payload map[string]any, shape CompactionShape, plan *CompactionPlan, summary string) map[string]any {
	if plan == nil || strings.TrimSpace(summary) == "" {
		return payload
	}
	key := compactionMessagesKey(shape)
	messages, ok := payload[key].([]any)
	if !ok || plan.Cut > len(messages) {
		return payload
	}

	rebuilt := make([]any, 0, plan.HeadEnd+1+(len(messages)-plan.Cut)+1)
	rebuilt = append(rebuilt, messages[:plan.HeadEnd]...)
	rebuilt = append(rebuilt, makeCompactionNoteMessage(shape, summary))
	if plan.Anchor >= plan.HeadEnd && plan.Anchor < plan.Cut {
		rebuilt = append(rebuilt, messages[plan.Anchor])
	}
	rebuilt = append(rebuilt, messages[plan.Cut:]...)

	out := cloneJSONMap(payload)
	out[key] = rebuilt
	return out
}

func extractiveCompactionSummary(dropped []any, shape CompactionShape) string {
	var lines []string
	for _, raw := range dropped {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		role := strings.ToUpper(compactionRole(m, shape))
		txt := strings.TrimSpace(extractMessageText(m["content"]))
		if txt == "" {
			continue
		}
		if len(txt) > 300 {
			txt = txt[:300] + "..."
		}
		lines = append(lines, fmt.Sprintf("%s: %s", role, txt))
		if len(lines) >= 12 {
			break
		}
	}
	if len(lines) == 0 {
		return "Earlier conversation turns were compacted."
	}
	return strings.Join(lines, "\n")
}

func (h *Handler) maybeCompactPayload(
	ctx context.Context,
	p auth.Principal,
	payload map[string]any,
	shape CompactionShape,
	cfg ContextCompactionConfig,
	currentTokens int,
) (map[string]any, bool) {
	if !cfg.Enabled {
		return payload, false
	}
	threshold := effectiveCompactionThreshold(cfg.ThresholdTokens)
	if currentTokens < threshold {
		return payload, false
	}
	key := compactionMessagesKey(shape)
	messages, ok := payload[key].([]any)
	if !ok {
		return payload, false
	}
	plan := PlanCompaction(messages, shape, cfg.KeepRecentMessages)
	if plan == nil {
		return payload, false
	}

	var dropped []any
	for i := plan.HeadEnd; i < plan.Cut; i++ {
		if i != plan.Anchor {
			dropped = append(dropped, messages[i])
		}
	}
	if len(dropped) == 0 {
		return payload, false
	}

	var summary string
	if strings.TrimSpace(cfg.SummaryModel) != "" {
		if modelSummary, err := h.summarizeViaModel(ctx, p, cfg.SummaryModel, dropped, shape); err == nil && strings.TrimSpace(modelSummary) != "" {
			summary = modelSummary
		} else {
			// Safe fallback if summarizer fails: leave payload untouched rather than guessing if configured model failed.
			return payload, false
		}
	} else {
		summary = extractiveCompactionSummary(dropped, shape)
	}
	return ApplyCompaction(payload, shape, plan, summary), true
}

func (h *Handler) summarizeViaModel(ctx context.Context, p auth.Principal, summaryModel string, dropped []any, shape CompactionShape) (string, error) {
	target, err := h.store.ResolveRoutes(ctx, p.WorkspaceID, p.AppID, "model", strings.TrimSpace(summaryModel))
	if err != nil {
		return "", err
	}
	ordered := OrderCandidates(target.Candidates, target.Capability.RoutingStrategy, protocol.ProtocolOpenAIChat, h.metrics, h.negCache)
	transcript := extractiveCompactionSummary(dropped, shape)

	sumCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	for _, cand := range ordered {
		upModel := cand.UpstreamModel
		if upModel == "" {
			upModel = target.Capability.Slug
		}
		reqPayload := map[string]any{
			"model": upModel,
			"messages": []map[string]any{
				{"role": "system", "content": "Summarize the following earlier conversation checkpoint concisely, preserving key facts, paths, and constraints."},
				{"role": "user", "content": transcript},
			},
		}
		bodyBytes, _ := json.Marshal(reqPayload)
		targetURL := protocol.ResolveEndpointURL(cand.BaseURL, cand.UpstreamPath, protocol.ProtocolOpenAIChat)
		resp, err := h.store.WithModelCredentials(sumCtx, cand.RouteCandidate, func(apiKey string) (*http.Response, error) {
			req, err := http.NewRequestWithContext(sumCtx, http.MethodPost, targetURL, bytes.NewReader(bodyBytes))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/json")
			if apiKey != "" {
				req.Header.Set("Authorization", "Bearer "+apiKey)
			}
			return h.client.Do(req)
		})
		if err != nil || resp == nil {
			continue
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		if readErr != nil || resp.StatusCode >= 400 {
			continue
		}
		var out struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if json.Unmarshal(raw, &out) == nil && len(out.Choices) > 0 && strings.TrimSpace(out.Choices[0].Message.Content) != "" {
			return strings.TrimSpace(out.Choices[0].Message.Content), nil
		}
	}
	return "", fmt.Errorf("context compaction summarizer %s failed", summaryModel)
}
