package protocol_test

import (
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
}

func TestBridgeSSEPreservesReportedCacheUsageOnInterruption(t *testing.T) {
	const partial = "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":9,\"prompt_tokens_details\":{\"cached_tokens\":3}}}\n\n"
	for _, client := range []protocol.Protocol{protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses} {
		t.Run(string(client), func(t *testing.T) {
			rec := httptest.NewRecorder()
			usage, err := protocol.BridgeSSE(rec, http.StatusOK, strings.NewReader(partial), protocol.ProtocolOpenAIChat, client, "metered")
			if err != io.ErrUnexpectedEOF || !usage.Reported || usage.InputTokens != 9 || usage.CacheReadTokens != 3 {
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
	chat, resp := protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses
	for _, tc := range []struct {
		src, dst protocol.Protocol
		body     string
	}{
		{resp, chat, `{"reasoning":{"effort":"high","summary":"detailed"}}`},
		{resp, chat, `{"input":[{"role":"user","content":[{"type":"input_image","file_id":"file-image"}]}]}`},
		{chat, resp, `{"messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"YQ==","format":"wav"}}]}]}`},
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
