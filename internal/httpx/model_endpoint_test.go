package httpx

import "testing"

func TestModelEndpoints(t *testing.T) {
	for _, tc := range []struct{ base, want string }{
		{"https://api.deepseek.com", "https://api.deepseek.com/v1/chat/completions"},
		{"https://dashscope.aliyuncs.com/compatible-mode/v1/", "https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions"},
		{"https://generativelanguage.googleapis.com/v1beta/openai/", "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions"},
	} {
		if got := ModelEndpoint(tc.base, "/v1/chat/completions"); got != tc.want {
			t.Errorf("got %q want %q", got, tc.want)
		}
	}
}
