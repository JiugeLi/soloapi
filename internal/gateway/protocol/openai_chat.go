package protocol

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
)

// DecodeOpenAIChatRequest parses /v1/chat/completions JSON into CanonicalRequest.
func DecodeOpenAIChatRequest(raw map[string]any) CanonicalRequest {
	req := CanonicalRequest{
		Model:           asString(raw["model"]),
		ToolChoice:      raw["tool_choice"],
		MaxTokens:       asIntPtr(raw["max_tokens"]),
		Temperature:     asFloatPtr(raw["temperature"]),
		TopP:            asFloatPtr(raw["top_p"]),
		ReasoningEffort: asString(raw["reasoning_effort"]),
	}
	if req.MaxTokens == nil {
		req.MaxTokens = asIntPtr(raw["max_completion_tokens"])
	}
	if s, ok := raw["stream"].(bool); ok {
		req.Stream = s
	}
	if stopStr, ok := raw["stop"].(string); ok && stopStr != "" {
		req.Stop = []string{stopStr}
	} else if stopArr, ok := raw["stop"].([]any); ok {
		for _, item := range stopArr {
			if s, ok := item.(string); ok {
				req.Stop = append(req.Stop, s)
			}
		}
	}

	if msgs, ok := raw["messages"].([]any); ok {
		var sysParts []string
		for _, m := range msgs {
			mm, ok := m.(map[string]any)
			if !ok {
				continue
			}
			role := strings.ToLower(asString(mm["role"]))
			parts := parseOpenAIContentParts(mm["content"])
			if role == "system" || role == "developer" {
				if txt := joinTextParts(parts); txt != "" {
					sysParts = append(sysParts, txt)
				}
				continue
			}
			cm := CanonicalMessage{
				Role:       role,
				Parts:      parts,
				ToolCallID: asString(mm["tool_call_id"]),
				Name:       asString(mm["name"]),
			}
			if tcs, ok := mm["tool_calls"].([]any); ok {
				for _, tc := range tcs {
					tcm, ok := tc.(map[string]any)
					if !ok {
						continue
					}
					fn, _ := tcm["function"].(map[string]any)
					cm.ToolCalls = append(cm.ToolCalls, ToolCall{
						ID:        asString(tcm["id"]),
						Name:      asString(fn["name"]),
						Arguments: asString(fn["arguments"]),
					})
				}
			}
			req.Messages = append(req.Messages, cm)
		}
		if len(sysParts) > 0 {
			req.System = strings.Join(sysParts, "\n\n")
		}
	}

	if tools, ok := raw["tools"].([]any); ok {
		for _, t := range tools {
			tm, ok := t.(map[string]any)
			if !ok {
				continue
			}
			if fn, ok := tm["function"].(map[string]any); ok {
				req.Tools = append(req.Tools, ToolDef{
					Name:        asString(fn["name"]),
					Description: asString(fn["description"]),
					Parameters:  fn["parameters"],
				})
			} else if asString(tm["name"]) != "" {
				req.Tools = append(req.Tools, ToolDef{
					Name:        asString(tm["name"]),
					Description: asString(tm["description"]),
					Parameters:  tm["parameters"],
				})
			}
		}
	}
	return req
}

func parseOpenAIContentParts(content any) []ContentPart {
	switch c := content.(type) {
	case string:
		if c == "" {
			return nil
		}
		return []ContentPart{{Type: "text", Text: c}}
	case []any:
		out := make([]ContentPart, 0, len(c))
		for _, item := range c {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			tp := asString(m["type"])
			switch tp {
			case "text", "input_text", "output_text":
				out = append(out, ContentPart{Type: "text", Text: asString(m["text"])})
			case "file":
				f, _ := m["file"].(map[string]any)
				out = append(out, ContentPart{Type: "file", File: f})
			case "input_file":
				f := maps.Clone(m)
				delete(f, "type")
				out = append(out, ContentPart{Type: "file", File: f})
			case "image_url", "input_image":
				if iu, ok := m["image_url"].(map[string]any); ok {
					out = append(out, ContentPart{Type: "image_url", ImageURL: asString(iu["url"]), Detail: asString(iu["detail"])})
				} else if u := asString(m["image_url"]); u != "" {
					out = append(out, ContentPart{Type: "image_url", ImageURL: u, Detail: asString(m["detail"])})
				} else if u := asString(m["url"]); u != "" {
					out = append(out, ContentPart{Type: "image_url", ImageURL: u, Detail: asString(m["detail"])})
				}
			}
		}
		return out
	default:
		return nil
	}
}

// EncodeOpenAIChatRequest serializes CanonicalRequest into /v1/chat/completions JSON map.
func EncodeOpenAIChatRequest(req CanonicalRequest) map[string]any {
	msgs := make([]map[string]any, 0, len(req.Messages)+1)
	if req.System != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": req.System})
	}
	for _, m := range req.Messages {
		entry := map[string]any{"role": m.Role}
		if len(m.Parts) == 1 && m.Parts[0].Type == "text" {
			entry["content"] = m.Parts[0].Text
		} else if len(m.Parts) > 0 {
			arr := make([]map[string]any, 0, len(m.Parts))
			for _, p := range m.Parts {
				switch p.Type {
				case "text":
					arr = append(arr, map[string]any{"type": "text", "text": p.Text})
				case "file":
					arr = append(arr, map[string]any{"type": "file", "file": p.File})
				case "image_url":
					u := p.ImageURL
					if u == "" && p.Base64Data != "" {
						mt := p.MediaType
						if mt == "" {
							mt = "image/png"
						}
						u = fmt.Sprintf("data:%s;base64,%s", mt, p.Base64Data)
					}
					im := map[string]any{"url": u}
					if p.Detail != "" {
						im["detail"] = p.Detail
					}
					arr = append(arr, map[string]any{"type": "image_url", "image_url": im})
				}
			}
			entry["content"] = arr
		} else if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			entry["content"] = ""
		}
		if m.ToolCallID != "" {
			entry["tool_call_id"] = m.ToolCallID
		}
		if m.Name != "" {
			entry["name"] = m.Name
		}
		if len(m.ToolCalls) > 0 {
			tcs := make([]map[string]any, 0, len(m.ToolCalls))
			for _, tc := range m.ToolCalls {
				args := tc.Arguments
				if args == "" {
					args = "{}"
				}
				tcs = append(tcs, map[string]any{
					"id":   tc.ID,
					"type": "function",
					"function": map[string]any{
						"name":      tc.Name,
						"arguments": args,
					},
				})
			}
			entry["tool_calls"] = tcs
		}
		msgs = append(msgs, entry)
	}

	out := map[string]any{
		"model":    req.Model,
		"messages": msgs,
	}
	if req.Stream {
		out["stream"] = true
		out["stream_options"] = map[string]any{"include_usage": true}
	}
	if req.MaxTokens != nil {
		out["max_tokens"] = *req.MaxTokens
	}
	if req.Temperature != nil {
		out["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		out["top_p"] = *req.TopP
	}
	if len(req.Stop) > 0 {
		out["stop"] = req.Stop
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			fn := map[string]any{"name": t.Name}
			if t.Description != "" {
				fn["description"] = t.Description
			}
			if t.Parameters != nil {
				fn["parameters"] = t.Parameters
			} else {
				fn["parameters"] = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			tools = append(tools, map[string]any{"type": "function", "function": fn})
		}
		out["tools"] = tools
	}
	if req.ToolChoice != nil {
		out["tool_choice"] = mapToolChoiceToOpenAI(req.ToolChoice)
	}
	if req.ReasoningEffort != "" {
		out["reasoning_effort"] = req.ReasoningEffort
	}
	return out
}

func mapToolChoiceToOpenAI(tc any) any {
	m, ok := tc.(map[string]any)
	if !ok {
		return tc
	}
	tp := asString(m["type"])
	switch tp {
	case "any":
		return "required"
	case "auto":
		return "auto"
	case "none":
		return "none"
	case "tool":
		if name := asString(m["name"]); name != "" {
			return map[string]any{"type": "function", "function": map[string]any{"name": name}}
		}
	}
	return tc
}

// DecodeOpenAIChatResponse parses an OpenAI Chat Completions JSON response into CanonicalResponse.
func DecodeOpenAIChatResponse(raw []byte) (CanonicalResponse, error) {
	var parsed struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content          any    `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				ToolCalls        []struct {
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage *struct {
			PromptTokens        int `json:"prompt_tokens"`
			CompletionTokens    int `json:"completion_tokens"`
			PromptTokensDetails *struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return CanonicalResponse{}, err
	}
	res := CanonicalResponse{
		ID:         parsed.ID,
		Model:      parsed.Model,
		StopReason: "stop",
	}
	if len(parsed.Choices) > 0 {
		ch := parsed.Choices[0]
		res.StopReason = normalizeStopReason(ch.FinishReason)
		res.Thinking = ch.Message.ReasoningContent
		if s, ok := ch.Message.Content.(string); ok {
			res.Text = s
		} else {
			res.Text = joinTextParts(parseOpenAIContentParts(ch.Message.Content))
		}
		for _, tc := range ch.Message.ToolCalls {
			res.ToolCalls = append(res.ToolCalls, ToolCall{
				ID:        tc.ID,
				Name:      tc.Function.Name,
				Arguments: tc.Function.Arguments,
			})
		}
		if len(res.ToolCalls) > 0 && res.StopReason == "stop" {
			res.StopReason = "tool_calls"
		}
	}
	if parsed.Usage != nil {
		res.Usage.Reported = true
		res.Usage.InputTokens = parsed.Usage.PromptTokens
		res.Usage.OutputTokens = parsed.Usage.CompletionTokens
		if parsed.Usage.PromptTokensDetails != nil {
			res.Usage.CacheReadTokens = parsed.Usage.PromptTokensDetails.CachedTokens
		}
	}
	return res, nil
}

// EncodeOpenAIChatResponse renders CanonicalResponse as OpenAI Chat Completions JSON.
func EncodeOpenAIChatResponse(res CanonicalResponse) []byte {
	msg := map[string]any{
		"role":    "assistant",
		"content": res.Text,
	}
	if res.Thinking != "" {
		msg["reasoning_content"] = res.Thinking
	}
	if len(res.ToolCalls) > 0 {
		tcs := make([]map[string]any, 0, len(res.ToolCalls))
		for _, tc := range res.ToolCalls {
			tcs = append(tcs, map[string]any{
				"id":   tc.ID,
				"type": "function",
				"function": map[string]any{
					"name":      tc.Name,
					"arguments": tc.Arguments,
				},
			})
		}
		msg["tool_calls"] = tcs
	}
	finish := "stop"
	switch res.StopReason {
	case "length":
		finish = "length"
	case "tool_calls":
		finish = "tool_calls"
	case "content_filter":
		finish = "content_filter"
	}
	id := res.ID
	if id == "" {
		id = "chatcmpl-soloapi"
	}
	out := map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"model":   res.Model,
		"choices": []map[string]any{{"index": 0, "message": msg, "finish_reason": finish}},
		"usage": map[string]any{
			"prompt_tokens":     res.Usage.InputTokens,
			"completion_tokens": res.Usage.OutputTokens,
			"total_tokens":      res.Usage.InputTokens + res.Usage.OutputTokens,
		},
	}
	b, _ := json.Marshal(out)
	return b
}

// DecodeOpenAIChatSSE consumes an OpenAI Chat SSE stream and emits normalized StreamEvents.
func DecodeOpenAIChatSSE(body io.Reader, emit func(StreamEvent)) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	started := false
	seenTools := map[int]bool{}
	var finishReason string
	var totalUsage Usage

	completed := false
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := bytes.TrimSpace(line[5:])
		if bytes.Equal(data, []byte("[DONE]")) {
			completed = true
			continue
		}
		if len(data) == 0 {
			continue
		}

		var chunk struct {
			ID      string `json:"id"`
			Model   string `json:"model"`
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					ToolCalls        []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *struct {
				PromptTokens        int `json:"prompt_tokens"`
				CompletionTokens    int `json:"completion_tokens"`
				PromptTokensDetails *struct {
					CachedTokens int `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
			} `json:"usage"`
		}
		if json.Unmarshal(data, &chunk) != nil {
			continue
		}
		if !started {
			started = true
			emit(StreamEvent{Type: EventStart, ID: chunk.ID, Model: chunk.Model})
		}
		if chunk.Usage != nil {
			u := Usage{
				Reported:     true,
				InputTokens:  chunk.Usage.PromptTokens,
				OutputTokens: chunk.Usage.CompletionTokens,
			}
			if chunk.Usage.PromptTokensDetails != nil {
				u.CacheReadTokens = chunk.Usage.PromptTokensDetails.CachedTokens
			}
			totalUsage.Merge(u)
			emit(StreamEvent{Type: EventUsage, Usage: u})
		}
		if len(chunk.Choices) > 0 {
			ch := chunk.Choices[0]
			if ch.Delta.ReasoningContent != "" {
				emit(StreamEvent{Type: EventThinkingDelta, Text: ch.Delta.ReasoningContent})
			}
			if ch.Delta.Content != "" {
				emit(StreamEvent{Type: EventTextDelta, Text: ch.Delta.Content})
			}
			for _, tc := range ch.Delta.ToolCalls {
				if !seenTools[tc.Index] && (tc.ID != "" || tc.Function.Name != "") {
					seenTools[tc.Index] = true
					emit(StreamEvent{
						Type:      EventToolStart,
						ToolIndex: tc.Index,
						ToolID:    tc.ID,
						ToolName:  tc.Function.Name,
					})
				}
				if tc.Function.Arguments != "" {
					emit(StreamEvent{
						Type:          EventToolDelta,
						ToolIndex:     tc.Index,
						ToolID:        tc.ID,
						ToolArgsDelta: tc.Function.Arguments,
					})
				}
			}
			if ch.FinishReason != "" {
				finishReason = normalizeStopReason(ch.FinishReason)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if !completed {
		return io.ErrUnexpectedEOF
	}

	for idx := range seenTools {
		emit(StreamEvent{Type: EventToolEnd, ToolIndex: idx})
	}
	if finishReason == "" {
		finishReason = "stop"
	}
	emit(StreamEvent{Type: EventDone, StopReason: finishReason, Usage: totalUsage})
	return nil
}

// OpenAIChatSSEWriter writes Canonical StreamEvents in OpenAI Chat SSE format.
type OpenAIChatSSEWriter struct {
	w       http.ResponseWriter
	flusher http.Flusher
	model   string
	id      string
}

func NewOpenAIChatSSEWriter(w http.ResponseWriter, logicalModel string) *OpenAIChatSSEWriter {
	flusher, _ := w.(http.Flusher)
	return &OpenAIChatSSEWriter{
		w:       w,
		flusher: flusher,
		model:   logicalModel,
		id:      "chatcmpl-soloapi",
	}
}

func (ew *OpenAIChatSSEWriter) writeChunk(payload any) {
	b, _ := json.Marshal(payload)
	_, _ = ew.w.Write([]byte("data: "))
	_, _ = ew.w.Write(b)
	_, _ = ew.w.Write([]byte("\n\n"))
	if ew.flusher != nil {
		ew.flusher.Flush()
	}
}

func (ew *OpenAIChatSSEWriter) WriteEvent(ev StreamEvent) {
	switch ev.Type {
	case EventStart:
		if ev.ID != "" {
			ew.id = ev.ID
		}
		ew.writeChunk(map[string]any{
			"id":      ew.id,
			"object":  "chat.completion.chunk",
			"model":   ew.model,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant"}}},
		})
	case EventThinkingDelta:
		ew.writeChunk(map[string]any{
			"id":      ew.id,
			"object":  "chat.completion.chunk",
			"model":   ew.model,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{"reasoning_content": ev.Text}}},
		})
	case EventTextDelta:
		ew.writeChunk(map[string]any{
			"id":      ew.id,
			"object":  "chat.completion.chunk",
			"model":   ew.model,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{"content": ev.Text}}},
		})
	case EventToolStart:
		ew.writeChunk(map[string]any{
			"id":     ew.id,
			"object": "chat.completion.chunk",
			"model":  ew.model,
			"choices": []map[string]any{{
				"index": 0,
				"delta": map[string]any{
					"tool_calls": []map[string]any{{
						"index": ev.ToolIndex,
						"id":    ev.ToolID,
						"type":  "function",
						"function": map[string]any{
							"name":      ev.ToolName,
							"arguments": "",
						},
					}},
				},
			}},
		})
	case EventToolDelta:
		ew.writeChunk(map[string]any{
			"id":     ew.id,
			"object": "chat.completion.chunk",
			"model":  ew.model,
			"choices": []map[string]any{{
				"index": 0,
				"delta": map[string]any{
					"tool_calls": []map[string]any{{
						"index": ev.ToolIndex,
						"function": map[string]any{
							"arguments": ev.ToolArgsDelta,
						},
					}},
				},
			}},
		})
	case EventDone:
		finish := "stop"
		if ev.StopReason == "length" {
			finish = "length"
		} else if ev.StopReason == "tool_calls" {
			finish = "tool_calls"
		}
		ew.writeChunk(map[string]any{
			"id":      ew.id,
			"object":  "chat.completion.chunk",
			"model":   ew.model,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": finish}},
			"usage": map[string]any{
				"prompt_tokens":     ev.Usage.InputTokens,
				"completion_tokens": ev.Usage.OutputTokens,
				"total_tokens":      ev.Usage.InputTokens + ev.Usage.OutputTokens,
			},
		})
		_, _ = ew.w.Write([]byte("data: [DONE]\n\n"))
		if ew.flusher != nil {
			ew.flusher.Flush()
		}
	}
}
