package capability

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type catalogTransport func(*http.Request) (*http.Response, error)

func (f catalogTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDiscoverCatalog(t *testing.T) {
	client := &http.Client{Transport: catalogTransport(func(r *http.Request) (*http.Response, error) {
		var data string
		switch r.URL.Path {
		case "/api/v1/models":
			data = `{"output":{"total":4,"models":[{"model":"writer","capabilities":["TG"]},{"model":"paint","capabilities":["IG"]},{"model":"movie","capabilities":["VG"]},{"model":"vector","capabilities":["ME"]}]}}`
		case "/v1beta/models":
			data = `{"models":[{"name":"models/veo-test","supportedGenerationMethods":["predictLongRunning"]},{"name":"models/imagen-test","supportedGenerationMethods":["predict"]}]}`
		default:
			t.Fatalf("unexpected probe %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
	})}
	for _, tc := range []struct{ url, body, protocol, want string }{
		{"https://api.deepseek.com", `{"data":[{"id":"chat"}]}`, "openai", "api:OCR model:chat speech:TTS"},
		{"https://workspace.cn-hongkong.maas.aliyuncs.com/compatible-mode/v1", `{"data":[{"id":"paint"}]}`, "openai", "image:paint model:writer video:movie"},
		{"https://generativelanguage.googleapis.com/v1beta/openai", `{"data":[{"id":"models/gemini"}]}`, "openai", "image:imagen-test model:gemini video:veo-test"},
		{"https://example.invalid", `{"paths":{"/find":{"get":{"operationId":"search"}},"/items/{id}":{"delete":{}},"/other":{"trace":{}}}}`, "http", "api:search"},
	} {
		s := ProviderTestResult{OK: true}
		s.discover(context.Background(), client, tc.url, "", tc.protocol, []byte(tc.body))
		var got []string
		for _, item := range s.Services {
			got = append(got, item.ID)
			if item.Category != "model" && !strings.HasPrefix(item.Path, "/") {
				t.Error("missing origin-relative path")
			}
			if item.Preset != (strings.Contains(tc.url, "deepseek") && item.Category != "model") {
				t.Error("preset flag")
			}
		}
		if strings.Join(got, " ") != tc.want {
			t.Errorf("%s: got %v", tc.url, got)
		}
	}
}
