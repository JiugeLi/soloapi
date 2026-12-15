package protocol

import "testing"

func BenchmarkChatTokenDelta(b *testing.B) {
	data := []byte(`{"id":"chatcmpl-1","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":null}]}`)
	b.ReportAllocs()
	for b.Loop() {
		tapSSEUsage(data, ProtocolOpenAIChat)
	}
}

func TestUsageTapEscapesAndTerminalMarkers(t *testing.T) {
	for _, tc := range []struct {
		data     string
		proto    Protocol
		tokens   int
		terminal bool
	}{
		{`{"choices":[],"us\u0061ge":{"completion_tokens":7}}`, ProtocolOpenAIChat, 7, false},
		{`{"type":"response.compl\u0065ted","response":{"usage":{"output_tokens":5}}}`, ProtocolOpenAIResponses, 5, true},
		{`{"type":"message_stop"}`, ProtocolAnthropicMessages, 0, true},
		{`{"type":"response.output_text.delta","delta":"response.completed"}`, ProtocolOpenAIResponses, 0, false},
	} {
		u, done := tapSSEUsage([]byte(tc.data), tc.proto)
		if u.OutputTokens != tc.tokens || done != tc.terminal {
			t.Fatalf("%s: %+v terminal=%v", tc.data, u, done)
		}
	}
}
