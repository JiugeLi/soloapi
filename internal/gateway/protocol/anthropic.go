package protocol

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// DecodeAnthropicRequest parses /v1/messages JSON into CanonicalRequest.
func DecodeAnthropicRequest(raw map[string]any) CanonicalRequest {
	req := CanonicalRequest{
		Model:       asString(raw["model"]),
		ToolChoice:  raw["tool_choice"],
		MaxTokens:   asIntPtr(raw["max_tokens"]),
		Temperature: asFloatPtr(raw["temperature"]),
		TopP:        asFloatPtr(raw["top_p"]),
	}
	if s, ok := raw["stream"].(bool); ok {
		req.Stream = s
	}
	switch sys := raw["system"].(type) {
	case string:
		req.System = sys
	case []any:
		var parts []string
		for _, item := range sys {
			if m, ok := item.(map[string]any); ok {
				if t := asString(m["text"]); t != "" {
					parts = append(parts, t)
				}
			}
		}
		req.System = strings.Join(parts, "\n\n")
	}
	if stops, ok := raw["stop_sequences"].([]any); ok {
		for _, s := range stops {
			if str, ok := s.(string); ok {
				req.Stop = append(req.Stop, str)
			}
		}
	}

	if msgs, ok := raw["messages"].([]any); ok {
		for _, m := range msgs {
			mm, ok := m.(map[string]any)
			if !ok {
				continue
			}
			role := strings.ToLower(asString(mm["role"]))
			switch c := mm["content"].(type) {
			case string:
				req.Messages = append(req.Messages, CanonicalMessage{
					Role:  role,
					Parts: []ContentPart{{Type: "text", Text: c}},
				})
			case []any:
				var parts []ContentPart
				var toolCalls []ToolCall
				var toolResults []CanonicalMessage

				for _, b := range c {
					bm, ok := b.(map[string]any)
					if !ok {
						continue
					}
					switch asString(bm["type"]) {
					case "text":
						parts = append(parts, ContentPart{Type: "text", Text: asString(bm["text"])})
					case "image":
						if src, ok := bm["source"].(map[string]any); ok {
							switch asString(src["type"]) {
							case "base64":
								parts = append(parts, ContentPart{
									Type:       "image_url",
									MediaType:  asString(src["media_type"]),
									Base64Data: asString(src["data"]),
								})
							case "url":
								parts = append(parts, ContentPart{
									Type:     "image_url",
									ImageURL: asString(src["url"]),
								})
							}
						}
					case "document":
						source, _ := bm["source"].(map[string]any)
						if source["type"] == "base64" && source["media_type"] == "application/pdf" {
							name := asString(bm["title"])
							if name == "" {
								name = "document.pdf"
							}
							parts = append(parts, ContentPart{Type: "file", File: map[string]any{"filename": name, "file_data": pdfDataPrefix + asString(source["data"])}})
						}
					case "tool_use":
						argsBytes, _ := json.Marshal(bm["input"])
						toolCalls = append(toolCalls, ToolCall{
							ID:        asString(bm["id"]),
							Name:      asString(bm["name"]),
							Arguments: string(argsBytes),
						})
					case "tool_result":
						resText := ""
						switch rc := bm["content"].(type) {
						case string:
							resText = rc
						case []any:
							var texts []string
							for _, rItem := range rc {
								if rm, ok := rItem.(map[string]any); ok {
									if t := asString(rm["text"]); t != "" {
										texts = append(texts, t)
									}
								}
							}
							resText = strings.Join(texts, "\n")
						}
						toolResults = append(toolResults, CanonicalMessage{
							Role:       "tool",
							ToolCallID: asString(bm["tool_use_id"]),
							Parts:      []ContentPart{{Type: "text", Text: resText}},
						})
					}
				}
				if len(toolResults) > 0 {
					req.Messages = append(req.Messages, toolResults...)
				}
				if len(parts) > 0 || len(toolCalls) > 0 {
					req.Messages = append(req.Messages, CanonicalMessage{
						Role:      role,
						Parts:     parts,
						ToolCalls: toolCalls,
					})
				}
			}
		}
	}

	if tools, ok := raw["tools"].([]any); ok {
		for _, t := range tools {
			tm, ok := t.(map[string]any)
			if !ok {
				continue
			}
			params := tm["input_schema"]
			if params == nil {
				params = tm["parameters"]
			}
			req.Tools = append(req.Tools, ToolDef{
				Name:        asString(tm["name"]),
				Description: asString(tm["description"]),
				Parameters:  params,
			})
		}
	}
	return req
}

// EncodeAnthropicRequest serializes CanonicalRequest into /v1/messages JSON map.
func EncodeAnthropicRequest(req CanonicalRequest) map[string]any {
	msgs := make([]map[string]any, 0, len(req.Messages))
	for _, m := range req.Messages {
		if m.Role == "tool" {
			msgs = append(msgs, map[string]any{
				"role": "user",
				"content": []map[string]any{{
					"type":        "tool_result",
					"tool_use_id": m.ToolCallID,
					"content":     joinTextParts(m.Parts),
				}},
			})
			continue
		}
		blocks := make([]map[string]any, 0, len(m.Parts)+len(m.ToolCalls))
		for _, p := range m.Parts {
			switch p.Type {
			case "text":
				if p.Text != "" {
					blocks = append(blocks, map[string]any{"type": "text", "text": p.Text})
				}
			case "file":
				doc := map[string]any{"type": "document", "source": map[string]any{"type": "base64", "media_type": "application/pdf", "data": strings.TrimPrefix(asString(p.File["file_data"]), pdfDataPrefix)}}
				if name := asString(p.File["filename"]); name != "" {
					doc["title"] = name
				}
				blocks = append(blocks, doc)
			case "image_url":
				if p.Base64Data != "" {
					mt := p.MediaType
					if mt == "" {
						mt = "image/png"
					}
					blocks = append(blocks, map[string]any{
						"type": "image",
						"source": map[string]any{
							"type":       "base64",
							"media_type": mt,
							"data":       p.Base64Data,
						},
					})
				} else if p.ImageURL != "" {
					if strings.HasPrefix(p.ImageURL, "data:") {
						if semi := strings.Index(p.ImageURL, ";base64,"); semi > 5 {
							blocks = append(blocks, map[string]any{
								"type": "image",
								"source": map[string]any{
									"type":       "base64",
									"media_type": p.ImageURL[5:semi],
									"data":       p.ImageURL[semi+8:],
								},
							})
							continue
						}
					}
					blocks = append(blocks, map[string]any{
						"type": "image",
						"source": map[string]any{
							"type": "url",
							"url":  p.ImageURL,
						},
					})
				}
			}
		}
		for _, tc := range m.ToolCalls {
			var inputObj any = map[string]any{}
			if tc.Arguments != "" {
				var parsed any
				if json.Unmarshal([]byte(tc.Arguments), &parsed) == nil {
					inputObj = parsed
				}
			}
			blocks = append(blocks, map[string]any{
				"type":  "tool_use",
				"id":    tc.ID,
				"name":  tc.Name,
				"input": inputObj,
			})
		}
		if len(blocks) == 0 {
			blocks = append(blocks, map[string]any{"type": "text", "text": ""})
		}
		role := m.Role
		if role != "assistant" {
			role = "user"
		}
		msgs = append(msgs, map[string]any{
			"role":    role,
			"content": blocks,
		})
	}

	maxTok := 4096
	if req.MaxTokens != nil && *req.MaxTokens > 0 {
		maxTok = *req.MaxTokens
	}
	out := map[string]any{
		"model":      req.Model,
		"max_tokens": maxTok,
		"messages":   msgs,
	}
	if req.System != "" {
		out["system"] = req.System
	}
	if req.Stream {
		out["stream"] = true
	}
	if req.Temperature != nil {
		out["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		out["top_p"] = *req.TopP
	}
	if len(req.Stop) > 0 {
		out["stop_sequences"] = req.Stop
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			schema := t.Parameters
			if schema == nil {
				schema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			tool := map[string]any{
				"name":         t.Name,
				"input_schema": schema,
			}
			if t.Description != "" {
				tool["description"] = t.Description
			}
			tools = append(tools, tool)
		}
		out["tools"] = tools
	}
	if req.ToolChoice != nil {
		out["tool_choice"] = mapToolChoiceToAnthropic(req.ToolChoice)
	}
	return out
}

func mapToolChoiceToAnthropic(tc any) any {
	switch v := tc.(type) {
	case string:
		switch v {
		case "auto":
			return map[string]any{"type": "auto"}
		case "required":
			return map[string]any{"type": "any"}
		case "none":
			return map[string]any{"type": "none"}
		}
	case map[string]any:
		if asString(v["type"]) == "function" {
			if name := asString(v["name"]); name != "" {
				return map[string]any{"type": "tool", "name": name}
			}
			if fn, ok := v["function"].(map[string]any); ok {
				if name := asString(fn["name"]); name != "" {
					return map[string]any{"type": "tool", "name": name}
				}
			}
		}
	}
	return tc
}

// DecodeAnthropicResponse parses /v1/messages JSON response into CanonicalResponse.
func DecodeAnthropicResponse(raw []byte) (CanonicalResponse, error) {
	var parsed struct {
		ID         string `json:"id"`
		Model      string `json:"model"`
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type     string         `json:"type"`
			Text     string         `json:"text"`
			Thinking string         `json:"thinking"`
			ID       string         `json:"id"`
			Name     string         `json:"name"`
			Input    map[string]any `json:"input"`
		} `json:"content"`
		Usage *struct {
			InputTokens              int `json:"input_tokens"`
			OutputTokens             int `json:"output_tokens"`
			CacheReadInputTokens     int `json:"cache_read_input_tokens"`
			CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return CanonicalResponse{}, err
	}
	res := CanonicalResponse{
		ID:         parsed.ID,
		Model:      parsed.Model,
		StopReason: normalizeStopReason(parsed.StopReason),
	}
	var textBuf, thinkBuf strings.Builder
	for _, b := range parsed.Content {
		switch b.Type {
		case "text":
			textBuf.WriteString(b.Text)
		case "thinking":
			thinkBuf.WriteString(b.Thinking)
		case "tool_use":
			argsBytes, _ := json.Marshal(b.Input)
			res.ToolCalls = append(res.ToolCalls, ToolCall{
				ID:        b.ID,
				Name:      b.Name,
				Arguments: string(argsBytes),
			})
		}
	}
	res.Text = textBuf.String()
	res.Thinking = thinkBuf.String()
	if len(res.ToolCalls) > 0 && res.StopReason == "stop" {
		res.StopReason = "tool_calls"
	}
	if parsed.Usage != nil {
		res.Usage.Reported = true
		res.Usage.InputTokens = parsed.Usage.InputTokens + parsed.Usage.CacheReadInputTokens + parsed.Usage.CacheCreationInputTokens
		res.Usage.OutputTokens = parsed.Usage.OutputTokens
		res.Usage.CacheReadTokens = parsed.Usage.CacheReadInputTokens
		res.Usage.CacheCreationTokens = parsed.Usage.CacheCreationInputTokens
	}
	return res, nil
}

// EncodeAnthropicResponse renders CanonicalResponse as Anthropic Messages JSON.
func EncodeAnthropicResponse(res CanonicalResponse) []byte {
	id := res.ID
	if id == "" {
		id = "msg_soloapi"
	}
	content := make([]map[string]any, 0, 2+len(res.ToolCalls))
	if res.Thinking != "" {
		content = append(content, map[string]any{"type": "thinking", "thinking": res.Thinking})
	}
	if res.Text != "" || len(res.ToolCalls) == 0 {
		content = append(content, map[string]any{"type": "text", "text": res.Text})
	}
	for _, tc := range res.ToolCalls {
		var inputObj any = map[string]any{}
		if tc.Arguments != "" {
			var parsed any
			if json.Unmarshal([]byte(tc.Arguments), &parsed) == nil {
				inputObj = parsed
			}
		}
		content = append(content, map[string]any{
			"type":  "tool_use",
			"id":    tc.ID,
			"name":  tc.Name,
			"input": inputObj,
		})
	}
	stopReason := "end_turn"
	switch res.StopReason {
	case "length":
		stopReason = "max_tokens"
	case "tool_calls":
		stopReason = "tool_use"
	}
	out := map[string]any{
		"id":            id,
		"type":          "message",
		"role":          "assistant",
		"model":         res.Model,
		"content":       content,
		"stop_reason":   stopReason,
		"stop_sequence": nil,
		"usage": map[string]any{
			"input_tokens":  res.Usage.InputTokens,
			"output_tokens": res.Usage.OutputTokens,
		},
	}
	b, _ := json.Marshal(out)
	return b
}

// DecodeAnthropicSSE consumes an Anthropic Messages SSE stream into Canonical StreamEvents.
func DecodeAnthropicSSE(body io.Reader, emit func(StreamEvent)) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var (
		started    bool
		stopReason = "stop"
		totalUsage Usage
		blockTools = map[int]bool{}
	)

	completed := false
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := bytes.TrimSpace(line[5:])
		if len(data) == 0 {
			continue
		}
		var ev map[string]any
		if json.Unmarshal(data, &ev) != nil {
			continue
		}
		switch asString(ev["type"]) {
		case "message_start":
			msg, _ := ev["message"].(map[string]any)
			if !started {
				started = true
				emit(StreamEvent{
					Type:  EventStart,
					ID:    asString(msg["id"]),
					Model: asString(msg["model"]),
				})
			}
			if u := usageFromEvent(msg, ProtocolAnthropicMessages); u.Reported {
				totalUsage.Merge(u)
				emit(StreamEvent{Type: EventUsage, Usage: u})
			}
		case "content_block_start":
			idx := asInt(ev["index"])
			cb, _ := ev["content_block"].(map[string]any)
			if asString(cb["type"]) == "tool_use" {
				blockTools[idx] = true
				emit(StreamEvent{
					Type:      EventToolStart,
					ToolIndex: idx,
					ToolID:    asString(cb["id"]),
					ToolName:  asString(cb["name"]),
				})
			}
		case "content_block_delta":
			idx := asInt(ev["index"])
			delta, _ := ev["delta"].(map[string]any)
			switch asString(delta["type"]) {
			case "text_delta":
				if t := asString(delta["text"]); t != "" {
					emit(StreamEvent{Type: EventTextDelta, Text: t})
				}
			case "thinking_delta":
				if t := asString(delta["thinking"]); t != "" {
					emit(StreamEvent{Type: EventThinkingDelta, Text: t})
				}
			case "input_json_delta":
				if pj := asString(delta["partial_json"]); pj != "" {
					emit(StreamEvent{Type: EventToolDelta, ToolIndex: idx, ToolArgsDelta: pj})
				}
			}
		case "content_block_stop":
			idx := asInt(ev["index"])
			if blockTools[idx] {
				emit(StreamEvent{Type: EventToolEnd, ToolIndex: idx})
			}
		case "message_stop":
			completed = true
		case "message_delta":
			if delta, ok := ev["delta"].(map[string]any); ok {
				if sr := asString(delta["stop_reason"]); sr != "" {
					stopReason = normalizeStopReason(sr)
				}
			}
			if u := usageFromEvent(ev, ProtocolAnthropicMessages); u.Reported {
				totalUsage.Merge(u)
				emit(StreamEvent{Type: EventUsage, Usage: u})
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if !completed {
		return io.ErrUnexpectedEOF
	}

	emit(StreamEvent{Type: EventDone, StopReason: stopReason, Usage: totalUsage})
	return nil
}

// AnthropicSSEWriter emits Canonical StreamEvents in Anthropic Messages SSE format.
type AnthropicSSEWriter struct {
	w          http.ResponseWriter
	flusher    http.Flusher
	model      string
	msgID      string
	started    bool
	nextIdx    int
	activeKind string // "", "thinking", "text", "tool"
	activeIdx  int
	toolBlocks map[int]int
}

func NewAnthropicSSEWriter(w http.ResponseWriter, logicalModel string) *AnthropicSSEWriter {
	flusher, _ := w.(http.Flusher)
	return &AnthropicSSEWriter{
		w:          w,
		flusher:    flusher,
		model:      logicalModel,
		msgID:      "msg_soloapi",
		toolBlocks: map[int]int{},
	}
}

func (aw *AnthropicSSEWriter) writeEvent(evType string, payload map[string]any) {
	payload["type"] = evType
	b, _ := json.Marshal(payload)
	_, _ = aw.w.Write([]byte("event: " + evType + "\n"))
	_, _ = aw.w.Write([]byte("data: "))
	_, _ = aw.w.Write(b)
	_, _ = aw.w.Write([]byte("\n\n"))
	if aw.flusher != nil {
		aw.flusher.Flush()
	}
}

func (aw *AnthropicSSEWriter) closeActiveBlock() {
	if aw.activeKind == "" {
		return
	}
	aw.writeEvent("content_block_stop", map[string]any{"index": aw.activeIdx})
	aw.activeKind = ""
}

func (aw *AnthropicSSEWriter) WriteEvent(ev StreamEvent) {
	switch ev.Type {
	case EventStart:
		if aw.started {
			return
		}
		aw.started = true
		if ev.ID != "" {
			aw.msgID = ev.ID
		}
		aw.writeEvent("message_start", map[string]any{
			"message": map[string]any{
				"id":            aw.msgID,
				"type":          "message",
				"role":          "assistant",
				"model":         aw.model,
				"content":       []any{},
				"stop_reason":   nil,
				"stop_sequence": nil,
				"usage":         map[string]any{"input_tokens": 0, "output_tokens": 0},
			},
		})
	case EventThinkingDelta:
		if !aw.started {
			aw.WriteEvent(StreamEvent{Type: EventStart})
		}
		if aw.activeKind != "thinking" {
			aw.closeActiveBlock()
			aw.activeIdx = aw.nextIdx
			aw.nextIdx++
			aw.activeKind = "thinking"
			aw.writeEvent("content_block_start", map[string]any{
				"index":         aw.activeIdx,
				"content_block": map[string]any{"type": "thinking", "thinking": ""},
			})
		}
		aw.writeEvent("content_block_delta", map[string]any{
			"index": aw.activeIdx,
			"delta": map[string]any{"type": "thinking_delta", "thinking": ev.Text},
		})
	case EventTextDelta:
		if !aw.started {
			aw.WriteEvent(StreamEvent{Type: EventStart})
		}
		if aw.activeKind != "text" {
			aw.closeActiveBlock()
			aw.activeIdx = aw.nextIdx
			aw.nextIdx++
			aw.activeKind = "text"
			aw.writeEvent("content_block_start", map[string]any{
				"index":         aw.activeIdx,
				"content_block": map[string]any{"type": "text", "text": ""},
			})
		}
		aw.writeEvent("content_block_delta", map[string]any{
			"index": aw.activeIdx,
			"delta": map[string]any{"type": "text_delta", "text": ev.Text},
		})
	case EventToolStart:
		if !aw.started {
			aw.WriteEvent(StreamEvent{Type: EventStart})
		}
		aw.closeActiveBlock()
		idx := aw.nextIdx
		aw.nextIdx++
		aw.activeIdx = idx
		aw.activeKind = "tool"
		aw.toolBlocks[ev.ToolIndex] = idx
		aw.writeEvent("content_block_start", map[string]any{
			"index": idx,
			"content_block": map[string]any{
				"type":  "tool_use",
				"id":    ev.ToolID,
				"name":  ev.ToolName,
				"input": map[string]any{},
			},
		})
	case EventToolDelta:
		idx, ok := aw.toolBlocks[ev.ToolIndex]
		if !ok {
			idx = aw.activeIdx
		}
		aw.writeEvent("content_block_delta", map[string]any{
			"index": idx,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": ev.ToolArgsDelta},
		})
	case EventDone:
		if !aw.started {
			aw.WriteEvent(StreamEvent{Type: EventStart})
		}
		aw.closeActiveBlock()
		stopReason := "end_turn"
		if ev.StopReason == "length" {
			stopReason = "max_tokens"
		} else if ev.StopReason == "tool_calls" {
			stopReason = "tool_use"
		}
		aw.writeEvent("message_delta", map[string]any{
			"delta": map[string]any{"stop_reason": stopReason, "stop_sequence": nil},
			"usage": map[string]any{
				"input_tokens":  ev.Usage.InputTokens,
				"output_tokens": ev.Usage.OutputTokens,
			},
		})
		aw.writeEvent("message_stop", map[string]any{})
	}
}
