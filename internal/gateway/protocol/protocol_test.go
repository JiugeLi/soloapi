package protocol_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/JiugeLi/soloapi/internal/gateway/protocol"
)

func TestTranslateRequestAllPairs(t *testing.T) {
	chatReq := map[string]any{
		"model": "logical-gpt",
		"messages": []any{
			map[string]any{"role": "system", "content": "Be concise"},
			map[string]any{"role": "user", "content": "Check weather in Tokyo"},
		},
		"tools": []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        "get_weather",
					"description": "Fetch weather",
					"parameters":  map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}},
				},
			},
		},
		"stream":     true,
		"max_tokens": float64(512),
	}

	// 1. Passthrough chat -> chat injects stream_options.include_usage and overrides model
	b, err := protocol.TranslateRequest(protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIChat, chatReq, "deepseek-chat")
	if err != nil {
		t.Fatalf("passthrough error: %v", err)
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if m["model"] != "deepseek-chat" {
		t.Fatalf("expected model deepseek-chat, got %v", m["model"])
	}
	if _, ok := m["stream_options"]; !ok {
		t.Fatalf("expected stream_options injected")
	}

	// 2. Chat -> Responses
	b, err = protocol.TranslateRequest(protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses, chatReq, "gpt-4.1")
	if err != nil {
		t.Fatalf("chat->responses error: %v", err)
	}
	_ = json.Unmarshal(b, &m)
	if m["instructions"] != "Be concise" || m["model"] != "gpt-4.1" {
		t.Fatalf("unexpected responses translation: %s", b)
	}
	if _, ok := m["input"]; !ok {
		t.Fatalf("missing input in responses payload: %s", b)
	}

	// 3. Chat -> Anthropic
	b, err = protocol.TranslateRequest(protocol.ProtocolOpenAIChat, protocol.ProtocolAnthropicMessages, chatReq, "claude-sonnet-4")
	if err != nil {
		t.Fatalf("chat->anthropic error: %v", err)
	}
	_ = json.Unmarshal(b, &m)
	if m["system"] != "Be concise" || m["model"] != "claude-sonnet-4" {
		t.Fatalf("unexpected anthropic translation: %s", b)
	}

	// 4. Anthropic -> Responses
	anthReq := map[string]any{
		"model":      "logical-claude",
		"system":     "Sys prompt",
		"max_tokens": float64(256),
		"messages": []any{
			map[string]any{"role": "user", "content": "Hello"},
		},
	}
	b, err = protocol.TranslateRequest(protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses, anthReq, "o3-mini")
	if err != nil {
		t.Fatalf("anthropic->responses error: %v", err)
	}
	_ = json.Unmarshal(b, &m)
	if m["instructions"] != "Sys prompt" || m["model"] != "o3-mini" {
		t.Fatalf("unexpected anthropic->responses: %s", b)
	}

	// 5. Responses -> Anthropic
	respReq := map[string]any{
		"model":        "logical-resp",
		"instructions": "Resp sys",
		"input":        "What is 2+2?",
	}
	b, err = protocol.TranslateRequest(protocol.ProtocolOpenAIResponses, protocol.ProtocolAnthropicMessages, respReq, "claude-haiku")
	if err != nil {
		t.Fatalf("responses->anthropic error: %v", err)
	}
	_ = json.Unmarshal(b, &m)
	if m["system"] != "Resp sys" || m["model"] != "claude-haiku" {
		t.Fatalf("unexpected responses->anthropic: %s", b)
	}
}

func TestTranslateResponseAllPairsWithTools(t *testing.T) {
	chatResp := []byte(`{
		"id":"chatcmpl-123",
		"model":"deepseek-chat",
		"choices":[{
			"finish_reason":"tool_calls",
			"message":{
				"role":"assistant",
				"content":"Calling tool",
				"reasoning_content":"Need weather data",
				"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Tokyo\"}"}}]
			}
		}],
		"usage":{"prompt_tokens":120,"completion_tokens":45}
	}`)

	// Chat -> Responses
	out, u, err := protocol.TranslateResponse(protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses, chatResp, "unified-model")
	if err != nil {
		t.Fatalf("chat->responses resp err: %v", err)
	}
	if u.InputTokens != 120 || u.OutputTokens != 45 {
		t.Fatalf("unexpected usage: %+v", u)
	}
	canonResp, err := protocol.DecodeOpenAIResponsesResponse(out)
	if err != nil || canonResp.Model != "unified-model" || len(canonResp.ToolCalls) != 1 || canonResp.ToolCalls[0].Name != "get_weather" {
		t.Fatalf("failed roundtrip responses decode: err=%v resp=%+v raw=%s", err, canonResp, out)
	}

	// Chat -> Anthropic
	anthOut, u2, err := protocol.TranslateResponse(protocol.ProtocolOpenAIChat, protocol.ProtocolAnthropicMessages, chatResp, "unified-model")
	if err != nil {
		t.Fatalf("chat->anthropic resp err: %v", err)
	}
	if u2.InputTokens != 120 || u2.OutputTokens != 45 {
		t.Fatalf("unexpected usage: %+v", u2)
	}
	canonAnth, err := protocol.DecodeAnthropicResponse(anthOut)
	if err != nil || canonAnth.StopReason != "tool_calls" || len(canonAnth.ToolCalls) != 1 {
		t.Fatalf("failed anthropic decode: err=%v resp=%+v raw=%s", err, canonAnth, anthOut)
	}

	// Anthropic -> Chat & Responses
	chatFromAnth, u3, err := protocol.TranslateResponse(protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIChat, anthOut, "unified-model")
	if err != nil || u3.InputTokens != 120 {
		t.Fatalf("anthropic->chat err=%v usage=%+v", err, u3)
	}
	if !bytes.Contains(chatFromAnth, []byte(`"get_weather"`)) {
		t.Fatalf("missing tool call in chatFromAnth: %s", chatFromAnth)
	}

	respFromAnth, _, err := protocol.TranslateResponse(protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses, anthOut, "unified-model")
	if err != nil || !bytes.Contains(respFromAnth, []byte(`"function_call"`)) {
		t.Fatalf("anthropic->responses missing function_call: err=%v raw=%s", err, respFromAnth)
	}
}

func TestBridgeSSECrossProtocol(t *testing.T) {
	chatSSE := strings.Join([]string{
		`data: {"id":"c1","model":"deepseek-chat","choices":[{"index":0,"delta":{"role":"assistant","content":"Hello "}}]}`,
		``,
		`data: {"id":"c1","model":"deepseek-chat","choices":[{"index":0,"delta":{"content":"world!"}}]}`,
		``,
		`data: {"id":"c1","model":"deepseek-chat","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":15,"completion_tokens":8}}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")

	// Chat SSE -> Responses SSE
	rec1 := httptest.NewRecorder()
	u1, err := protocol.BridgeSSE(rec1, http.StatusOK, strings.NewReader(chatSSE), protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses, "unified-v3")
	if err != nil {
		t.Fatal(err)
	}
	if u1.InputTokens != 15 || u1.OutputTokens != 8 {
		t.Fatalf("expected 15/8 usage, got %+v", u1)
	}
	body1 := rec1.Body.String()
	if !strings.Contains(body1, "response.output_text.delta") || !strings.Contains(body1, "response.completed") || !strings.Contains(body1, "unified-v3") {
		t.Fatalf("unexpected responses SSE output:\n%s", body1)
	}

	// Chat SSE -> Anthropic SSE
	rec2 := httptest.NewRecorder()
	u2, err := protocol.BridgeSSE(rec2, http.StatusOK, strings.NewReader(chatSSE), protocol.ProtocolOpenAIChat, protocol.ProtocolAnthropicMessages, "unified-v3")
	if err != nil {
		t.Fatal(err)
	}
	if u2.InputTokens != 15 || u2.OutputTokens != 8 {
		t.Fatalf("expected 15/8 usage, got %+v", u2)
	}
	body2 := rec2.Body.String()
	if !strings.Contains(body2, "event: message_start") || !strings.Contains(body2, "text_delta") || !strings.Contains(body2, "event: message_stop") {
		t.Fatalf("unexpected anthropic SSE output:\n%s", body2)
	}

	// Anthropic SSE -> Chat SSE
	rec3 := httptest.NewRecorder()
	u3, err := protocol.BridgeSSE(rec3, http.StatusOK, strings.NewReader(body2), protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIChat, "unified-v3")
	if err != nil {
		t.Fatal(err)
	}
	if u3.InputTokens != 15 || u3.OutputTokens != 8 {
		t.Fatalf("expected 15/8 usage from anthropic SSE, got %+v", u3)
	}
	body3 := rec3.Body.String()
	if !strings.Contains(body3, "Hello ") || !strings.Contains(body3, "data: [DONE]") {
		t.Fatalf("unexpected anthropic->chat SSE:\n%s", body3)
	}
}

func TestBridgeSSEPreservesReportedCacheUsageOnInterruption(t *testing.T) {
	const partial = "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":2,\"cache_read_input_tokens\":3,\"cache_creation_input_tokens\":4}}}\n\n"
	for _, client := range []protocol.Protocol{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIChat} {
		t.Run(string(client), func(t *testing.T) {
			rec := httptest.NewRecorder()
			usage, err := protocol.BridgeSSE(rec, http.StatusOK, strings.NewReader(partial), protocol.ProtocolAnthropicMessages, client, "metered")
			if err != io.ErrUnexpectedEOF || !usage.Reported || usage.InputTokens != 9 || usage.CacheReadTokens != 3 || usage.CacheCreationTokens != 4 {
				t.Fatalf("expected partial cached input usage with an incomplete stream error, got %+v, %v", usage, err)
			}
			if strings.Contains(rec.Body.String(), "[DONE]") {
				t.Fatal("interrupted stream was marked complete")
			}
		})
	}
}

func TestMixedInputRoundTrip(t *testing.T) {
	var chat map[string]any
	json.Unmarshal([]byte(`{"reasoning_effort":"high","messages":[{"role":"user","content":[{"type":"text","text":"review"},{"type":"image_url","image_url":{"url":"https://example.test/image","detail":"low"}},{"type":"file","file":{"filename":"contract.pdf","file_data":"data:application/pdf;base64,cGRm"}}]}]}`), &chat)
	payload, err := protocol.TranslateRequest(protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses, chat, "model")
	if err != nil {
		t.Fatal(err)
	}
	var responses map[string]any
	if err = json.Unmarshal(payload, &responses); err != nil {
		t.Fatal(err)
	}
	if responses["reasoning"].(map[string]any)["effort"] != "high" {
		t.Fatal(string(payload))
	}
	back, err := protocol.TranslateRequest(protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChat, responses, "model")
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	json.Unmarshal(back, &result)
	chat["model"] = "model"
	if !reflect.DeepEqual(chat, result) {
		t.Fatalf("round trip changed mixed input: %s", back)
	}
}

func TestUnsupportedInputRequiresCompatibleRoute(t *testing.T) {
	chat, resp, anth := protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses, protocol.ProtocolAnthropicMessages
	for _, tc := range []struct {
		src, dst protocol.Protocol
		body     string
	}{
		{resp, chat, `{"reasoning":{"effort":"high","summary":"detailed"}}`},
		{chat, anth, `{"reasoning_effort":"high"}`},
		{anth, chat, `{"thinking":{"type":"enabled","budget_tokens":2048}}`},
		{anth, resp, `{"output_config":{"effort":"high"}}`},
		{resp, chat, `{"input":[{"role":"user","content":[{"type":"input_image","file_id":"file-image"}]}]}`},
		{chat, resp, `{"messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"YQ==","format":"wav"}}]}]}`},
		{anth, resp, `{"messages":[{"role":"user","content":[{"type":"document","source":{"type":"file","file_id":"pdf"}}]}]}`},
		{resp, anth, `{"input":[{"role":"user","content":[{"type":"input_image","image_url":"https://example.test/i","detail":"high"}]}]}`},
	} {
		var raw map[string]any
		json.Unmarshal([]byte(tc.body), &raw)
		if _, err := protocol.TranslateRequest(tc.src, tc.dst, raw, "model"); !errors.Is(err, protocol.ErrUnsupportedInput) {
			t.Errorf("%s -> %s: %v", tc.src, tc.dst, err)
		}
		out, err := protocol.TranslateRequest(tc.src, tc.src, raw, "model")
		var actual map[string]any
		json.Unmarshal(out, &actual)
		raw["model"] = "model"
		if err != nil || !reflect.DeepEqual(raw, actual) {
			t.Errorf("same protocol lost input: %s %v", out, err)
		}
	}
}

func TestInlinePDFConversion(t *testing.T) {
	var document map[string]any
	json.Unmarshal([]byte(`{"model":"model","max_tokens":4096,"messages":[{"role":"user","content":[{"type":"document","title":"contract.pdf","source":{"type":"base64","media_type":"application/pdf","data":"cGRm"}}]}]}`), &document)
	for _, dst := range []protocol.Protocol{protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses} {
		data, err := protocol.TranslateRequest(protocol.ProtocolAnthropicMessages, dst, document, "model")
		if err != nil {
			t.Fatal(err)
		}
		var file map[string]any
		json.Unmarshal(data, &file)
		if !bytes.Contains(data, []byte("data:application/pdf;base64,cGRm")) {
			t.Fatal(string(data))
		}
		data, err = protocol.TranslateRequest(dst, protocol.ProtocolAnthropicMessages, file, "model")
		if err != nil {
			t.Fatal(err)
		}
		var round map[string]any
		json.Unmarshal(data, &round)
		if !reflect.DeepEqual(round["messages"], document["messages"]) {
			t.Fatalf("PDF round trip changed content: %s", data)
		}
	}
}
