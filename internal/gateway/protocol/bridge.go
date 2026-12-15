package protocol

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"strings"
)

// PathForProtocol returns the standard API endpoint path for a given wire protocol.
func PathForProtocol(p Protocol) string {
	switch p {
	case ProtocolOpenAIResponses:
		return "/v1/responses"
	case ProtocolAnthropicMessages:
		return "/v1/messages"
	default:
		return "/v1/chat/completions"
	}
}

// ResolveEndpointURL constructs the full upstream URL avoiding duplicate /v1 suffixes when baseURL already includes /v1.
func ResolveEndpointURL(baseURL, explicitPath string, upstreamProto Protocol) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	path := strings.TrimSpace(explicitPath)
	stdPath := PathForProtocol(upstreamProto)
	if path == "" || !pathMatchesProtocol(path, upstreamProto) {
		path = stdPath
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if strings.HasSuffix(base, "/v1") && strings.HasPrefix(path, "/v1/") {
		return base + strings.TrimPrefix(path, "/v1")
	}
	return base + path
}

func pathMatchesProtocol(path string, p Protocol) bool {
	lower := strings.ToLower(path)
	switch p {
	case ProtocolOpenAIResponses:
		return strings.Contains(lower, "/responses")
	case ProtocolAnthropicMessages:
		return strings.Contains(lower, "/messages")
	case ProtocolOpenAIChat:
		return strings.Contains(lower, "/chat/completions")
	default:
		return true
	}
}

// NormalizeUpstreamProtocol chooses the concrete upstream wire protocol for a candidate route.
func NormalizeUpstreamProtocol(routeProto, providerProto string, clientProto Protocol, responsesUnsupported bool) Protocol {
	rp := ParseProtocol(routeProto)
	if rp == ProtocolOpenAIChat || rp == ProtocolOpenAIResponses || rp == ProtocolAnthropicMessages {
		return rp
	}

	pp := ParseProtocol(providerProto)
	if pp == ProtocolAnthropicMessages {
		return ProtocolAnthropicMessages
	}
	if pp == ProtocolOpenAIResponses {
		if !responsesUnsupported {
			return ProtocolOpenAIResponses
		}
		return ProtocolOpenAIChat
	}
	// When route is "auto" on an OpenAI-compatible provider:
	// try native /v1/responses when client speaks Responses (unless negative-cached), else use /v1/chat/completions.
	if clientProto == ProtocolOpenAIResponses && !responsesUnsupported {
		return ProtocolOpenAIResponses
	}
	return ProtocolOpenAIChat
}

// TranslateRequest converts the incoming client request map to the target upstream protocol JSON bytes.
// When clientProto == upstreamProto, it performs zero-overhead passthrough (updating model and stream_options).
func TranslateRequest(clientProto, upstreamProto Protocol, rawPayload map[string]any, upstreamModel string) ([]byte, error) {
	if clientProto == upstreamProto {
		cloned := make(map[string]any, len(rawPayload)+1)
		for k, v := range rawPayload {
			cloned[k] = v
		}
		if upstreamModel != "" {
			cloned["model"] = upstreamModel
		}
		if upstreamProto == ProtocolOpenAIChat {
			if isStream, _ := cloned["stream"].(bool); isStream {
				options := map[string]any{"include_usage": true}
				if existing, ok := cloned["stream_options"].(map[string]any); ok {
					maps.Copy(options, existing)
					options["include_usage"] = true
				}
				cloned["stream_options"] = options
			}
		}
		return json.Marshal(cloned)
	}

	if err := ValidateRequestTranslation(clientProto, upstreamProto, rawPayload); err != nil {
		return nil, err
	}
	var req CanonicalRequest
	switch clientProto {
	case ProtocolOpenAIResponses:
		req = DecodeOpenAIResponsesRequest(rawPayload)
	case ProtocolAnthropicMessages:
		req = DecodeAnthropicRequest(rawPayload)
	default:
		req = DecodeOpenAIChatRequest(rawPayload)
	}

	if upstreamModel != "" {
		req.Model = upstreamModel
	}

	var out map[string]any
	switch upstreamProto {
	case ProtocolOpenAIResponses:
		out = EncodeOpenAIResponsesRequest(req)
	case ProtocolAnthropicMessages:
		out = EncodeAnthropicRequest(req)
	default:
		out = EncodeOpenAIChatRequest(req)
	}
	return json.Marshal(out)
}

// TranslateResponse extracts token usage and translates a non-streaming response when protocols differ.
func TranslateResponse(upstreamProto, clientProto Protocol, rawResp []byte, logicalModel string) ([]byte, Usage, error) {
	var (
		canon CanonicalResponse
		err   error
	)
	switch upstreamProto {
	case ProtocolOpenAIResponses:
		canon, err = DecodeOpenAIResponsesResponse(rawResp)
	case ProtocolAnthropicMessages:
		canon, err = DecodeAnthropicResponse(rawResp)
	default:
		canon, err = DecodeOpenAIChatResponse(rawResp)
	}
	if err != nil {
		return rawResp, Usage{}, err
	}

	if upstreamProto == clientProto {
		return rawResp, canon.Usage, nil
	}

	if logicalModel != "" {
		canon.Model = logicalModel
	}
	switch clientProto {
	case ProtocolOpenAIResponses:
		return EncodeOpenAIResponsesResponse(canon), canon.Usage, nil
	case ProtocolAnthropicMessages:
		return EncodeAnthropicResponse(canon), canon.Usage, nil
	default:
		return EncodeOpenAIChatResponse(canon), canon.Usage, nil
	}
}

// BridgeSSE streams an upstream SSE response to the client, passing through verbatim when protocols match
// and bridging via Canonical StreamEvent otherwise. Always consumes until EOF so final usage chunks are captured.
func BridgeSSE(w http.ResponseWriter, statusCode int, body io.Reader, upstreamProto, clientProto Protocol, logicalModel string) (Usage, error) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(statusCode)

	if upstreamProto == clientProto {
		return passthroughSSE(w, body, upstreamProto)
	}

	type sseSink interface {
		WriteEvent(ev StreamEvent)
	}
	var sink sseSink
	switch clientProto {
	case ProtocolOpenAIResponses:
		sink = NewOpenAIResponsesSSEWriter(w, logicalModel)
	case ProtocolAnthropicMessages:
		sink = NewAnthropicSSEWriter(w, logicalModel)
	default:
		sink = NewOpenAIChatSSEWriter(w, logicalModel)
	}

	var total Usage
	emit := func(ev StreamEvent) {
		total.Merge(ev.Usage)
		sink.WriteEvent(ev)
	}

	var err error
	switch upstreamProto {
	case ProtocolOpenAIResponses:
		err = DecodeOpenAIResponsesSSE(body, emit)
	case ProtocolAnthropicMessages:
		err = DecodeAnthropicSSE(body, emit)
	default:
		err = DecodeOpenAIChatSSE(body, emit)
	}
	return total, err
}

func passthroughSSE(w http.ResponseWriter, body io.Reader, proto Protocol) (Usage, error) {
	flusher, canFlush := w.(http.Flusher)
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var total Usage
	completed := false
	for scanner.Scan() {
		line := scanner.Bytes()
		if bytes.HasPrefix(line, []byte("data:")) {
			data := bytes.TrimSpace(line[5:])
			if bytes.Equal(data, []byte("[DONE]")) && proto == ProtocolOpenAIChat {
				completed = true
			} else if len(data) > 0 {
				usage, terminal := tapSSEUsage(data, proto)
				total.Merge(usage)
				completed = completed || terminal
			}
		}
		_, _ = w.Write(line)
		_, _ = w.Write([]byte("\n"))
		if len(line) == 0 && canFlush {
			flusher.Flush()
		}
	}
	if canFlush {
		flusher.Flush()
	}
	if err := scanner.Err(); err != nil {
		return total, err
	}
	if !completed {
		return total, io.ErrUnexpectedEOF
	}
	return total, nil
}

func tapSSEUsage(data []byte, proto Protocol) (Usage, bool) {
	// Most deltas carry only output text. A literal usage key or terminal
	// marker warrants parsing. Escapes can encode either, so take the
	// general JSON path whenever the event contains a backslash.
	if !bytes.Contains(data, []byte(`"usage"`)) && bytes.IndexByte(data, '\\') < 0 {
		switch proto {
		case ProtocolAnthropicMessages:
			if !bytes.Contains(data, []byte(`"message_stop"`)) {
				return Usage{}, false
			}
		case ProtocolOpenAIResponses:
			if !bytes.Contains(data, []byte(`"response.completed"`)) && !bytes.Contains(data, []byte(`"response.incomplete"`)) {
				return Usage{}, false
			}
		default:
			return Usage{}, false
		}
	}
	var parsed map[string]any
	if json.Unmarshal(data, &parsed) != nil {
		return Usage{}, false
	}
	eventType := asString(parsed["type"])
	switch proto {
	case ProtocolOpenAIResponses:
		resp, _ := parsed["response"].(map[string]any)
		return usageFromEvent(resp, proto), eventType == "response.completed" || eventType == "response.incomplete"
	case ProtocolAnthropicMessages:
		if msg, ok := parsed["message"].(map[string]any); ok {
			parsed = msg
		}
		return usageFromEvent(parsed, proto), eventType == "message_stop"
	default:
		return usageFromEvent(parsed, proto), false
	}
}

func usageFromEvent(payload map[string]any, proto Protocol) Usage {
	uMap, ok := payload["usage"].(map[string]any)
	if !ok {
		return Usage{}
	}
	u := Usage{Reported: true}
	switch proto {
	case ProtocolOpenAIResponses:
		u.InputTokens = asInt(uMap["input_tokens"])
		u.OutputTokens = asInt(uMap["output_tokens"])
		if det, ok := uMap["input_tokens_details"].(map[string]any); ok {
			u.CacheReadTokens = asInt(det["cached_tokens"])
		}
	case ProtocolAnthropicMessages:
		u.CacheReadTokens = asInt(uMap["cache_read_input_tokens"])
		u.CacheCreationTokens = asInt(uMap["cache_creation_input_tokens"])
		u.InputTokens = asInt(uMap["input_tokens"]) + u.CacheReadTokens + u.CacheCreationTokens
		u.OutputTokens = asInt(uMap["output_tokens"])
	default:
		u.InputTokens = max(asInt(uMap["prompt_tokens"]), asInt(uMap["input_tokens"]))
		u.OutputTokens = max(asInt(uMap["completion_tokens"]), asInt(uMap["output_tokens"]))
		if det, ok := uMap["prompt_tokens_details"].(map[string]any); ok {
			u.CacheReadTokens = asInt(det["cached_tokens"])
		}
	}
	return u
}

// ExtractUsageOnly extracts Usage from a non-streaming response payload regardless of status/format.
func ExtractUsageOnly(raw []byte, proto Protocol) Usage {
	switch proto {
	case ProtocolOpenAIResponses:
		c, _ := DecodeOpenAIResponsesResponse(raw)
		return c.Usage
	case ProtocolAnthropicMessages:
		c, _ := DecodeAnthropicResponse(raw)
		return c.Usage
	default:
		c, _ := DecodeOpenAIChatResponse(raw)
		return c.Usage
	}
}
