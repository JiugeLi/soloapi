package httpx

import "strings"

// ModelEndpoint joins a standard /v1/... path to either a host or a
// versioned OpenAI-compatible API root, including Gemini's /v1beta/openai.
func ModelEndpoint(base, path string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if strings.HasPrefix(path, "/v1/") && (strings.HasSuffix(base, "/v1") || strings.HasSuffix(base, "/v1beta/openai")) {
		return base + strings.TrimPrefix(path, "/v1")
	}
	return base + path
}
