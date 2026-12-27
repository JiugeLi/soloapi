package gateway

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"testing"

	"github.com/JiugeLi/soloapi/internal/capability"
)

func TestToolMethodAndSignedPayload(t *testing.T) {
	r := httptest.NewRequest("POST", "/v1/tools/lookup/invoke", nil)
	target := capability.RouteCandidate{BaseURL: "https://example.invalid", UpstreamPath: "/lookup?fixed=1"}
	for _, method := range []string{"", "GET", "POST", "PUT", "PATCH", "DELETE"} {
		t.Run("method_"+method, func(t *testing.T) {
			c := capability.Capability{Kind: "tool"}
			if method != "" {
				c.Metadata, _ = json.Marshal(map[string]string{"http_method": method})
			}
			const body = `{"method":"TRACE","q":"a & b"}`
			call, err := prepareInvocation(c, []byte(body))
			if err != nil {
				t.Fatal(err)
			}
			req, err := call.request(r, c.Kind, target, "req", nil)
			if err != nil {
				t.Fatal(err)
			}
			want := method
			if want == "" {
				want = "POST"
			}
			if req.Method != want || !call.billable {
				t.Fatalf("unexpected tool request %s", req.Method)
			}
			raw, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatal(err)
			}
			signed := body
			if want == "GET" {
				signed = "fixed=1&method=TRACE&q=a+%26+b"
				if req.URL.RawQuery != signed || len(raw) != 0 {
					t.Error("unexpected query or body")
				}
			} else if string(raw) != body {
				t.Error("payload changed")
			}
			if req.Header.Get("X-SoloAPI-Signature") != signPayload(nil, req.Header.Get("X-SoloAPI-Timestamp"), []byte(signed)) {
				t.Error("signature mismatch")
			}
		})
	}
}

func TestInvocationBoundaries(t *testing.T) {
	r := httptest.NewRequest("POST", "/v1/agents/a/invoke", nil)
	r.Header.Set("Accept", "text/event-stream")
	r.Header.Set("Mcp-Session-Id", "ignored")
	target := capability.RouteCandidate{BaseURL: "https://example.invalid", UpstreamPath: "/run?fixed=1"}
	tool := capability.Capability{Kind: "tool", Metadata: json.RawMessage(`{"http_method":"GET"}`)}
	call, err := prepareInvocation(tool, []byte(`{"fixed":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := call.request(r, "tool", target, "req", nil); err == nil {
		t.Fatal("overwrote configured query parameter")
	}
	if _, err := prepareInvocation(capability.Capability{Kind: "model"}, nil); err == nil {
		t.Fatal("model accepted by invocation adapter")
	}
	agent, err := prepareInvocation(capability.Capability{Kind: "agent"}, []byte(`{"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	req, err := agent.request(r, "agent", target, "req", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !agent.billable || req.Header.Get("Accept") != "text/event-stream" || req.Header.Get("Mcp-Session-Id") != "" {
		t.Fatal("agent inherited MCP semantics or lost stream negotiation")
	}
}

func TestCatalogMediaRequest(t *testing.T) {
	target := capability.RouteCandidate{BaseURL: "https://example.invalid/compatible-mode/v1"}
	r := httptest.NewRequest("POST", "/v1/tools/movie/invoke", nil)
	r.Header.Set("Content-Type", "multipart/form-data; boundary=test")
	for _, adapter := range []string{"ocr", "async"} {
		c := capability.Capability{Kind: "tool", Metadata: json.RawMessage(`{"provider_service":{"name":"fixed","adapter":"` + adapter + `","path":"/api/generate"}}`)}
		call, err := prepareInvocation(c, []byte(`{"model":"wrong"}`))
		if err != nil {
			t.Fatal(err)
		}
		req, err := call.request(r, c.Kind, target, "req", nil)
		if err != nil || req.URL.String() != "https://example.invalid/api/generate" {
			t.Fatal("incorrect origin or path")
		}
		if adapter == "ocr" && req.Header.Get("Content-Type") != r.Header.Get("Content-Type") {
			t.Error("lost multipart boundary")
		}
		if adapter == "async" && (req.Header.Get("X-DashScope-Async") != "enable" || string(call.body) != `{"model":"fixed"}`) {
			t.Error("model or async flag not pinned")
		}
	}
}
