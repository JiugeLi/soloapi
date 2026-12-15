package protocol

import "strings"

// Protocol identifies a wire API format spoken by clients and upstream providers.
type Protocol string

const (
	ProtocolAuto              Protocol = "auto"
	ProtocolOpenAIChat        Protocol = "openai_chat"
	ProtocolOpenAIResponses   Protocol = "openai_responses"
	ProtocolAnthropicMessages Protocol = "anthropic_messages"
)

// ParseProtocol normalizes legacy and canonical protocol names.
func ParseProtocol(raw string) Protocol {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return ProtocolAuto
	case "openai", "openai_chat", "openai-chat", "chat", "chat_completions":
		return ProtocolOpenAIChat
	case "responses", "openai_responses", "openai-responses":
		return ProtocolOpenAIResponses
	case "anthropic", "anthropic_messages", "anthropic-messages", "messages":
		return ProtocolAnthropicMessages
	default:
		return Protocol(strings.ToLower(strings.TrimSpace(raw)))
	}
}

// CanonicalRequest is the normalized intermediate representation for all 3 LLM protocols.
type CanonicalRequest struct {
	Model           string             `json:"model"`
	System          string             `json:"system,omitempty"`
	Messages        []CanonicalMessage `json:"messages"`
	Tools           []ToolDef          `json:"tools,omitempty"`
	ToolChoice      any                `json:"tool_choice,omitempty"`
	MaxTokens       *int               `json:"max_tokens,omitempty"`
	Temperature     *float64           `json:"temperature,omitempty"`
	TopP            *float64           `json:"top_p,omitempty"`
	Stop            []string           `json:"stop,omitempty"`
	Stream          bool               `json:"stream,omitempty"`
	ReasoningEffort string             `json:"reasoning_effort,omitempty"`
}

// CanonicalMessage represents a single normalized conversation turn.
type CanonicalMessage struct {
	Role       string        `json:"role"`
	Parts      []ContentPart `json:"parts,omitempty"`
	ToolCalls  []ToolCall    `json:"tool_calls,omitempty"`
	ToolCallID string        `json:"tool_call_id,omitempty"`
	Name       string        `json:"name,omitempty"`
}

// ContentPart represents a text, image, or thinking block inside a message.
type ContentPart struct {
	Type       string         `json:"type"` // "text" | "image_url" | "thinking"
	Text       string         `json:"text,omitempty"`
	File       map[string]any `json:"file,omitempty"`
	Detail     string         `json:"detail,omitempty"`
	ImageURL   string         `json:"image_url,omitempty"`
	MediaType  string         `json:"media_type,omitempty"`
	Base64Data string         `json:"base64_data,omitempty"`
}

// ToolDef represents a normalized function/tool declaration.
type ToolDef struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Parameters  any    `json:"parameters,omitempty"`
}

// ToolCall represents a normalized assistant tool invocation.
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Usage captures normalized token counts across providers.
type Usage struct {
	Reported            bool `json:"-"`
	InputTokens         int  `json:"input_tokens"`
	OutputTokens        int  `json:"output_tokens"`
	CacheReadTokens     int  `json:"cache_read_tokens,omitempty"`
	CacheCreationTokens int  `json:"cache_creation_tokens,omitempty"`
}

// Merge keeps the maximum non-zero token counts observed across streaming events.
func (u *Usage) Merge(other Usage) {
	u.Reported = u.Reported || other.Reported
	if other.InputTokens > u.InputTokens {
		u.InputTokens = other.InputTokens
	}
	if other.OutputTokens > u.OutputTokens {
		u.OutputTokens = other.OutputTokens
	}
	if other.CacheReadTokens > u.CacheReadTokens {
		u.CacheReadTokens = other.CacheReadTokens
	}
	if other.CacheCreationTokens > u.CacheCreationTokens {
		u.CacheCreationTokens = other.CacheCreationTokens
	}
}

// CanonicalResponse represents a normalized non-streaming LLM completion.
type CanonicalResponse struct {
	ID         string     `json:"id"`
	Model      string     `json:"model"`
	Text       string     `json:"text,omitempty"`
	Thinking   string     `json:"thinking,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	StopReason string     `json:"stop_reason,omitempty"` // "stop" | "length" | "tool_calls"
	Usage      Usage      `json:"usage"`
}

// StreamEventType identifies an incremental streaming event in the Canonical IR.
type StreamEventType string

const (
	EventStart         StreamEventType = "start"
	EventTextDelta     StreamEventType = "text_delta"
	EventThinkingDelta StreamEventType = "thinking_delta"
	EventToolStart     StreamEventType = "tool_start"
	EventToolDelta     StreamEventType = "tool_delta"
	EventToolEnd       StreamEventType = "tool_end"
	EventUsage         StreamEventType = "usage"
	EventDone          StreamEventType = "done"
)

// StreamEvent represents a single streaming delta or lifecycle signal.
type StreamEvent struct {
	Type          StreamEventType
	ID            string
	Model         string
	Text          string
	ToolIndex     int
	ToolID        string
	ToolName      string
	ToolArgsDelta string
	StopReason    string
	Usage         Usage
}

func asIntPtr(v any) *int {
	switch n := v.(type) {
	case float64:
		i := int(n)
		return &i
	case int:
		return &n
	case int64:
		i := int(n)
		return &i
	default:
		return nil
	}
}

func asFloatPtr(v any) *float64 {
	switch n := v.(type) {
	case float64:
		return &n
	case int:
		f := float64(n)
		return &f
	case int64:
		f := float64(n)
		return &f
	default:
		return nil
	}
}

func asInt(v any) int {
	if p := asIntPtr(v); p != nil {
		return *p
	}
	return 0
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func joinTextParts(parts []ContentPart) string {
	var b strings.Builder
	for _, p := range parts {
		if p.Type == "text" && p.Text != "" {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func normalizeStopReason(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "end_turn", "stop", "completed", "":
		return "stop"
	case "max_tokens", "length", "max_output_tokens", "incomplete":
		return "length"
	case "tool_use", "tool_calls", "function_call":
		return "tool_calls"
	case "content_filter", "refusal":
		return "content_filter"
	default:
		return raw
	}
}
