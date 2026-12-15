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

// DecodeOpenAIResponsesRequest parses /v1/responses JSON into CanonicalRequest.
func DecodeOpenAIResponsesRequest(raw map[string]any) CanonicalRequest {
	req := CanonicalRequest{
		Model:       asString(raw["model"]),
		System:      asString(raw["instructions"]),
		ToolChoice:  raw["tool_choice"],
		MaxTokens:   asIntPtr(raw["max_output_tokens"]),
		Temperature: asFloatPtr(raw["temperature"]),
		TopP:        asFloatPtr(raw["top_p"]),
	}
	if s, ok := raw["stream"].(bool); ok {
		req.Stream = s
	}
	if rMap, ok := raw["reasoning"].(map[string]any); ok {
		req.ReasoningEffort = asString(rMap["effort"])
	}

	switch inp := raw["input"].(type) {
	case string:
		if inp != "" {
			req.Messages = append(req.Messages, CanonicalMessage{
				Role:  "user",
				Parts: []ContentPart{{Type: "text", Text: inp}},
			})
		}
	case []any:
		var sysParts []string
		if req.System != "" {
			sysParts = append(sysParts, req.System)
		}
		for _, item := range inp {
			im, ok := item.(map[string]any)
			if !ok {
				if s, ok := item.(string); ok && s != "" {
					req.Messages = append(req.Messages, CanonicalMessage{
						Role:  "user",
						Parts: []ContentPart{{Type: "text", Text: s}},
					})
				}
				continue
			}
			itemType := asString(im["type"])
			switch itemType {
			case "function_call":
				req.Messages = append(req.Messages, CanonicalMessage{
					Role: "assistant",
					ToolCalls: []ToolCall{{
						ID:        asString(im["call_id"]),
						Name:      asString(im["name"]),
						Arguments: asString(im["arguments"]),
					}},
				})
			case "function_call_output":
				outStr := asString(im["output"])
				if outStr == "" && im["output"] != nil {
					if b, err := json.Marshal(im["output"]); err == nil {
						outStr = string(b)
					}
				}
				req.Messages = append(req.Messages, CanonicalMessage{
					Role:       "tool",
					ToolCallID: asString(im["call_id"]),
					Parts:      []ContentPart{{Type: "text", Text: outStr}},
				})
			default:
				role := strings.ToLower(asString(im["role"]))
				if role == "" {
					role = "user"
				}
				parts := parseOpenAIContentParts(im["content"])
				if role == "system" || role == "developer" {
					if txt := joinTextParts(parts); txt != "" {
						sysParts = append(sysParts, txt)
					}
					continue
				}
				req.Messages = append(req.Messages, CanonicalMessage{
					Role:  role,
					Parts: parts,
				})
			}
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
			name := asString(tm["name"])
			desc := asString(tm["description"])
			params := tm["parameters"]
			if fn, ok := tm["function"].(map[string]any); ok {
				if name == "" {
					name = asString(fn["name"])
				}
				if desc == "" {
					desc = asString(fn["description"])
				}
				if params == nil {
					params = fn["parameters"]
				}
			}
			if name != "" {
				req.Tools = append(req.Tools, ToolDef{
					Name:        name,
					Description: desc,
					Parameters:  params,
				})
			}
		}
	}
	return req
}

// EncodeOpenAIResponsesRequest serializes CanonicalRequest into /v1/responses JSON map.
func EncodeOpenAIResponsesRequest(req CanonicalRequest) map[string]any {
	inputItems := make([]map[string]any, 0, len(req.Messages))
	for _, m := range req.Messages {
		if m.Role == "tool" {
			inputItems = append(inputItems, map[string]any{
				"type":    "function_call_output",
				"call_id": m.ToolCallID,
				"output":  joinTextParts(m.Parts),
			})
			continue
		}
		if len(m.Parts) > 0 {
			contentArr := make([]map[string]any, 0, len(m.Parts))
			textType := "input_text"
			if m.Role == "assistant" {
				textType = "output_text"
			}
			for _, p := range m.Parts {
				switch p.Type {
				case "text":
					contentArr = append(contentArr, map[string]any{"type": textType, "text": p.Text})
				case "file":
					f := maps.Clone(p.File)
					f["type"] = "input_file"
					contentArr = append(contentArr, f)
				case "image_url":
					u := p.ImageURL
					if u == "" && p.Base64Data != "" {
						mt := p.MediaType
						if mt == "" {
							mt = "image/png"
						}
						u = fmt.Sprintf("data:%s;base64,%s", mt, p.Base64Data)
					}
					im := map[string]any{"type": "input_image", "image_url": u}
					if p.Detail != "" {
						im["detail"] = p.Detail
					}
					contentArr = append(contentArr, im)
				}
			}
			if len(contentArr) > 0 {
				inputItems = append(inputItems, map[string]any{
					"type":    "message",
					"role":    m.Role,
					"content": contentArr,
				})
			}
		}
		for _, tc := range m.ToolCalls {
			args := tc.Arguments
			if args == "" {
				args = "{}"
			}
			inputItems = append(inputItems, map[string]any{
				"type":      "function_call",
				"call_id":   tc.ID,
				"name":      tc.Name,
				"arguments": args,
			})
		}
	}

	out := map[string]any{
		"model": req.Model,
		"input": inputItems,
	}
	if req.System != "" {
		out["instructions"] = req.System
	}
	if req.Stream {
		out["stream"] = true
	}
	if req.MaxTokens != nil {
		out["max_output_tokens"] = *req.MaxTokens
	}
	if req.Temperature != nil {
		out["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		out["top_p"] = *req.TopP
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			tool := map[string]any{"type": "function", "name": t.Name}
			if t.Description != "" {
				tool["description"] = t.Description
			}
			if t.Parameters != nil {
				tool["parameters"] = t.Parameters
			} else {
				tool["parameters"] = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			tools = append(tools, tool)
		}
		out["tools"] = tools
	}
	if req.ToolChoice != nil {
		out["tool_choice"] = mapToolChoiceToResponses(req.ToolChoice)
	}
	if req.ReasoningEffort != "" {
		out["reasoning"] = map[string]any{"effort": req.ReasoningEffort}
	}
	return out
}

func mapToolChoiceToResponses(tc any) any {
	m, ok := tc.(map[string]any)
	if !ok {
		return tc
	}
	tp := asString(m["type"])
	switch tp {
	case "any":
		return "required"
	case "tool":
		if name := asString(m["name"]); name != "" {
			return map[string]any{"type": "function", "name": name}
		}
	case "function":
		if fn, ok := m["function"].(map[string]any); ok {
			if name := asString(fn["name"]); name != "" {
				return map[string]any{"type": "function", "name": name}
			}
		}
	}
	return tc
}

// DecodeOpenAIResponsesResponse parses /v1/responses JSON into CanonicalResponse.
func DecodeOpenAIResponsesResponse(raw []byte) (CanonicalResponse, error) {
	var parsed struct {
		ID         string `json:"id"`
		Model      string `json:"model"`
		Status     string `json:"status"`
		OutputText string `json:"output_text"`
		Output     []struct {
			Type      string `json:"type"`
			CallID    string `json:"call_id"`
			ID        string `json:"id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
			Content   []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			Summary []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"summary"`
		} `json:"output"`
		Usage *struct {
			InputTokens        int `json:"input_tokens"`
			OutputTokens       int `json:"output_tokens"`
			InputTokensDetails *struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"input_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return CanonicalResponse{}, err
	}
	res := CanonicalResponse{
		ID:         parsed.ID,
		Model:      parsed.Model,
		StopReason: normalizeStopReason(parsed.Status),
	}
	var textBuf, thinkBuf strings.Builder
	for _, item := range parsed.Output {
		switch item.Type {
		case "message":
			for _, part := range item.Content {
				if part.Type == "output_text" || part.Type == "text" {
					textBuf.WriteString(part.Text)
				}
			}
		case "reasoning":
			for _, s := range item.Summary {
				thinkBuf.WriteString(s.Text)
			}
		case "function_call":
			callID := item.CallID
			if callID == "" {
				callID = item.ID
			}
			res.ToolCalls = append(res.ToolCalls, ToolCall{
				ID:        callID,
				Name:      item.Name,
				Arguments: item.Arguments,
			})
		}
	}
	if textBuf.Len() > 0 {
		res.Text = textBuf.String()
	} else {
		res.Text = parsed.OutputText
	}
	res.Thinking = thinkBuf.String()
	if len(res.ToolCalls) > 0 && res.StopReason == "stop" {
		res.StopReason = "tool_calls"
	}
	if parsed.Usage != nil {
		res.Usage.Reported = true
		res.Usage.InputTokens = parsed.Usage.InputTokens
		res.Usage.OutputTokens = parsed.Usage.OutputTokens
		if parsed.Usage.InputTokensDetails != nil {
			res.Usage.CacheReadTokens = parsed.Usage.InputTokensDetails.CachedTokens
		}
	}
	return res, nil
}

// EncodeOpenAIResponsesResponse renders CanonicalResponse in /v1/responses JSON shape.
func EncodeOpenAIResponsesResponse(res CanonicalResponse) []byte {
	id := res.ID
	if id == "" {
		id = "resp_soloapi"
	}
	output := make([]map[string]any, 0, 2+len(res.ToolCalls))
	if res.Thinking != "" {
		output = append(output, map[string]any{
			"id":      "rs_soloapi",
			"type":    "reasoning",
			"summary": []map[string]any{{"type": "summary_text", "text": res.Thinking}},
		})
	}
	if res.Text != "" || len(res.ToolCalls) == 0 {
		output = append(output, map[string]any{
			"id":     "msg_soloapi",
			"type":   "message",
			"status": "completed",
			"role":   "assistant",
			"content": []map[string]any{{
				"type":        "output_text",
				"text":        res.Text,
				"annotations": []any{},
			}},
		})
	}
	for i, tc := range res.ToolCalls {
		callID := tc.ID
		if callID == "" {
			callID = fmt.Sprintf("call_%d", i)
		}
		output = append(output, map[string]any{
			"id":        "fc_" + callID,
			"type":      "function_call",
			"status":    "completed",
			"call_id":   callID,
			"name":      tc.Name,
			"arguments": tc.Arguments,
		})
	}
	status := "completed"
	if res.StopReason == "length" {
		status = "incomplete"
	}
	out := map[string]any{
		"id":          id,
		"object":      "response",
		"status":      status,
		"model":       res.Model,
		"output":      output,
		"output_text": res.Text,
		"usage": map[string]any{
			"input_tokens":  res.Usage.InputTokens,
			"output_tokens": res.Usage.OutputTokens,
			"total_tokens":  res.Usage.InputTokens + res.Usage.OutputTokens,
		},
	}
	b, _ := json.Marshal(out)
	return b
}

// DecodeOpenAIResponsesSSE consumes a /v1/responses SSE stream into Canonical StreamEvents.
func DecodeOpenAIResponsesSSE(body io.Reader, emit func(StreamEvent)) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var (
		started    bool
		toolIndex  int
		itemToIdx  = map[string]int{}
		totalUsage Usage
		stopReason = "stop"
	)

	completed := false
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := bytes.TrimSpace(line[5:])
		if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
			continue
		}

		var ev map[string]any
		if json.Unmarshal(data, &ev) != nil {
			continue
		}
		evType := asString(ev["type"])

		switch evType {
		case "response.created", "response.in_progress":
			if !started {
				started = true
				respObj, _ := ev["response"].(map[string]any)
				emit(StreamEvent{
					Type:  EventStart,
					ID:    asString(respObj["id"]),
					Model: asString(respObj["model"]),
				})
			}
		case "response.output_text.delta":
			if !started {
				started = true
				emit(StreamEvent{Type: EventStart})
			}
			if d := asString(ev["delta"]); d != "" {
				emit(StreamEvent{Type: EventTextDelta, Text: d})
			}
		case "response.reasoning_summary_text.delta":
			if d := asString(ev["delta"]); d != "" {
				emit(StreamEvent{Type: EventThinkingDelta, Text: d})
			}
		case "response.output_item.added":
			item, _ := ev["item"].(map[string]any)
			if asString(item["type"]) == "function_call" {
				itemID := asString(item["id"])
				callID := asString(item["call_id"])
				if callID == "" {
					callID = itemID
				}
				idx := toolIndex
				toolIndex++
				if itemID != "" {
					itemToIdx[itemID] = idx
				}
				emit(StreamEvent{
					Type:      EventToolStart,
					ToolIndex: idx,
					ToolID:    callID,
					ToolName:  asString(item["name"]),
				})
				stopReason = "tool_calls"
			}
		case "response.function_call_arguments.delta":
			itemID := asString(ev["item_id"])
			idx, ok := itemToIdx[itemID]
			if !ok {
				idx = max(0, toolIndex-1)
			}
			if d := asString(ev["delta"]); d != "" {
				emit(StreamEvent{Type: EventToolDelta, ToolIndex: idx, ToolArgsDelta: d})
			}
		case "response.completed", "response.incomplete":
			completed = true
			respObj, _ := ev["response"].(map[string]any)
			if u := usageFromEvent(respObj, ProtocolOpenAIResponses); u.Reported {
				totalUsage.Merge(u)
				emit(StreamEvent{Type: EventUsage, Usage: u})
			}
			if evType == "response.incomplete" {
				stopReason = "length"
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if !completed {
		return io.ErrUnexpectedEOF
	}

	for _, idx := range itemToIdx {
		emit(StreamEvent{Type: EventToolEnd, ToolIndex: idx})
	}
	emit(StreamEvent{Type: EventDone, StopReason: stopReason, Usage: totalUsage})
	return nil
}

// OpenAIResponsesSSEWriter emits Canonical StreamEvents in /v1/responses SSE format.
type OpenAIResponsesSSEWriter struct {
	w        http.ResponseWriter
	flusher  http.Flusher
	model    string
	respID   string
	msgID    string
	fullText strings.Builder
	started  bool
	msgAdded bool
	toolIDs  map[int]string
}

func NewOpenAIResponsesSSEWriter(w http.ResponseWriter, logicalModel string) *OpenAIResponsesSSEWriter {
	flusher, _ := w.(http.Flusher)
	return &OpenAIResponsesSSEWriter{
		w:       w,
		flusher: flusher,
		model:   logicalModel,
		respID:  "resp_soloapi",
		msgID:   "msg_soloapi",
		toolIDs: map[int]string{},
	}
}

func (rw *OpenAIResponsesSSEWriter) writeEvent(evType string, payload map[string]any) {
	payload["type"] = evType
	b, _ := json.Marshal(payload)
	_, _ = rw.w.Write([]byte("event: " + evType + "\n"))
	_, _ = rw.w.Write([]byte("data: "))
	_, _ = rw.w.Write(b)
	_, _ = rw.w.Write([]byte("\n\n"))
	if rw.flusher != nil {
		rw.flusher.Flush()
	}
}

func (rw *OpenAIResponsesSSEWriter) ensureMessageItem() {
	if rw.msgAdded {
		return
	}
	rw.msgAdded = true
	rw.writeEvent("response.output_item.added", map[string]any{
		"output_index": 0,
		"item": map[string]any{
			"id":      rw.msgID,
			"type":    "message",
			"status":  "in_progress",
			"role":    "assistant",
			"content": []any{},
		},
	})
}

func (rw *OpenAIResponsesSSEWriter) WriteEvent(ev StreamEvent) {
	switch ev.Type {
	case EventStart:
		if rw.started {
			return
		}
		rw.started = true
		if ev.ID != "" {
			rw.respID = "resp_" + ev.ID
		}
		rw.writeEvent("response.created", map[string]any{
			"response": map[string]any{
				"id":     rw.respID,
				"object": "response",
				"status": "in_progress",
				"model":  rw.model,
				"output": []any{},
			},
		})
	case EventThinkingDelta:
		rw.writeEvent("response.reasoning_summary_text.delta", map[string]any{
			"item_id": "rs_soloapi",
			"delta":   ev.Text,
		})
	case EventTextDelta:
		if !rw.started {
			rw.WriteEvent(StreamEvent{Type: EventStart})
		}
		rw.ensureMessageItem()
		rw.fullText.WriteString(ev.Text)
		rw.writeEvent("response.output_text.delta", map[string]any{
			"item_id":       rw.msgID,
			"output_index":  0,
			"content_index": 0,
			"delta":         ev.Text,
		})
	case EventToolStart:
		if !rw.started {
			rw.WriteEvent(StreamEvent{Type: EventStart})
		}
		rw.toolIDs[ev.ToolIndex] = ev.ToolID
		rw.writeEvent("response.output_item.added", map[string]any{
			"output_index": ev.ToolIndex + 1,
			"item": map[string]any{
				"id":        "fc_" + ev.ToolID,
				"type":      "function_call",
				"status":    "in_progress",
				"call_id":   ev.ToolID,
				"name":      ev.ToolName,
				"arguments": "",
			},
		})
	case EventToolDelta:
		tid := ev.ToolID
		if tid == "" {
			tid = rw.toolIDs[ev.ToolIndex]
		}
		rw.writeEvent("response.function_call_arguments.delta", map[string]any{
			"item_id":      "fc_" + tid,
			"output_index": ev.ToolIndex + 1,
			"delta":        ev.ToolArgsDelta,
		})
	case EventDone:
		if !rw.started {
			rw.WriteEvent(StreamEvent{Type: EventStart})
		}
		status := "completed"
		if ev.StopReason == "length" {
			status = "incomplete"
		}
		if rw.msgAdded {
			rw.writeEvent("response.output_text.done", map[string]any{
				"item_id":       rw.msgID,
				"output_index":  0,
				"content_index": 0,
				"text":          rw.fullText.String(),
			})
			rw.writeEvent("response.output_item.done", map[string]any{
				"output_index": 0,
				"item": map[string]any{
					"id":     rw.msgID,
					"type":   "message",
					"status": "completed",
					"role":   "assistant",
					"content": []map[string]any{{
						"type": "output_text",
						"text": rw.fullText.String(),
					}},
				},
			})
		}
		rw.writeEvent("response.completed", map[string]any{
			"response": map[string]any{
				"id":          rw.respID,
				"object":      "response",
				"status":      status,
				"model":       rw.model,
				"output_text": rw.fullText.String(),
				"usage": map[string]any{
					"input_tokens":  ev.Usage.InputTokens,
					"output_tokens": ev.Usage.OutputTokens,
					"total_tokens":  ev.Usage.InputTokens + ev.Usage.OutputTokens,
				},
			},
		})
	}
}
