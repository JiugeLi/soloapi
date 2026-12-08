package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCLICommands(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/api/v1/setup/status":
			_, _ = w.Write([]byte(`{"initialized":true}`))
		case "/v1/models":
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"solo-auto"}]}`))
		case "/v1/chat/completions":
			if strings.Contains(r.Header.Get("Authorization"), "sk-test") {
				if r.Method == http.MethodPost {
					var buf bytes.Buffer
					_, _ = buf.ReadFrom(r.Body)
					if strings.Contains(buf.String(), `"stream":true`) {
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hello \"}}]}\n\n")
						_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"SoloAPI\"}}]}\n\n")
						_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
						return
					}
					_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"Sync reply"}}]}`))
					return
				}
			}
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	t.Setenv("SOLOAPI_URL", srv.URL)
	t.Setenv("SOLOAPI_API_KEY", "sk-test")

	var out, errBuf bytes.Buffer
	if code := run([]string{"doctor"}, &out, &errBuf); code != 0 {
		t.Fatalf("doctor failed: %d %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "healthz: OK") || !strings.Contains(out.String(), "gateway: OK") {
		t.Fatalf("unexpected doctor output: %s", out.String())
	}

	out.Reset()
	if code := run([]string{"models"}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "solo-auto") {
		t.Fatalf("models failed: %d %s %s", code, out.String(), errBuf.String())
	}

	out.Reset()
	if code := run([]string{"chat", "--model", "solo-auto", "hi"}, &out, &errBuf); code != 0 || strings.TrimSpace(out.String()) != "Sync reply" {
		t.Fatalf("sync chat failed: %d out=%q err=%q", code, out.String(), errBuf.String())
	}

	out.Reset()
	if code := run([]string{"chat", "--stream", "hi"}, &out, &errBuf); code != 0 || strings.TrimSpace(out.String()) != "Hello SoloAPI" {
		t.Fatalf("stream chat failed: %d out=%q err=%q", code, out.String(), errBuf.String())
	}
}
