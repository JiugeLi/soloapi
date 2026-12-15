package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLICommands(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/healthz":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case r.URL.Path == "/api/v1/setup/status":
			_, _ = w.Write([]byte(`{"initialized":true}`))
		case r.URL.Path == "/v1/models":
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"solo-auto"}]}`))
		case r.URL.Path == "/v1/chat/completions":
			if !strings.Contains(r.Header.Get("Authorization"), "sk-test") {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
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
		case r.URL.Path == "/v1/images/generations":
			_, _ = w.Write([]byte(`{"data":[{"url":"https://img.test/1.png"}]}`))
		case r.URL.Path == "/v1/images/edits":
			_, field, _ := r.FormFile("image")
			if field == nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"url":"https://img.test/edited.png"}]}`))
		case r.URL.Path == "/v1/audio/speech":
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write([]byte("MP3DATA"))
		case r.URL.Path == "/v1/audio/transcriptions":
			_, field, _ := r.FormFile("file")
			if field == nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"text":"hello transcription"}`))
		case r.URL.Path == "/v1/videos" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"id":"vid_1","status":"queued"}`))
		case r.URL.Path == "/v1/videos" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"data":[{"id":"vid_1"}]}`))
		case r.URL.Path == "/v1/videos/vid_1" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"id":"vid_1","status":"completed"}`))
		case r.URL.Path == "/v1/videos/vid_1/content":
			_, _ = w.Write([]byte("MP4BYTES"))
		case r.URL.Path == "/v1/videos/vid_1" && r.Method == http.MethodDelete:
			_, _ = w.Write([]byte(`{"deleted":true}`))
		case r.URL.Path == "/api/v1/auth/login":
			_, _ = w.Write([]byte(`{"token":"sess_tok_1"}`))
		case r.URL.Path == "/api/v1/auth/me":
			_, _ = w.Write([]byte(`{"user":{"email":"cli@soloapi.test"}}`))
		case r.URL.Path == "/api/v1/api-keys" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"api_keys":[]}`))
		case r.URL.Path == "/api/v1/api-keys" && r.Method == http.MethodPost:
			b, _ := io.ReadAll(r.Body)
			var payload map[string]any
			_ = json.Unmarshal(b, &payload)
			_, _ = fmt.Fprintf(w, `{"id":"key_1","name":%q,"key":"sk-solo-created"}`, payload["name"])
		case r.URL.Path == "/api/v1/api-keys/key_1/rotate":
			_, _ = w.Write([]byte(`{"id":"key_2","key":"sk-solo-rotated"}`))
		case r.URL.Path == "/api/v1/api-keys/key_1" && r.Method == http.MethodDelete:
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.URL.Path == "/api/v1/workspaces/ws_1/apps" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"apps":[{"id":"app_1","slug":"demo"}]}`))
		case r.URL.Path == "/api/v1/workspaces/ws_1/apps" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"id":"app_1","runtime_token":"rt-solo-init"}`))
		case r.URL.Path == "/api/v1/workspaces/ws_1/apps/app_1/rotate-runtime-token":
			_, _ = w.Write([]byte(`{"runtime_token":"rt-solo-rotated"}`))
		case r.URL.Path == "/api/v1/app-runtime/config":
			if r.Header.Get("X-SoloAPI-App-Id") != "app_1" || r.Header.Get("Authorization") != "Bearer rt-solo-rotated" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"app":{"id":"app_1"},"capabilities":[{"slug":"solo-auto"}]}`))
		case strings.HasPrefix(r.URL.Path, "/api/v1/"):
			_, _ = fmt.Fprintf(w, `{"endpoint":%q}`, r.URL.Path)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	t.Setenv("SOLOAPI_URL", srv.URL)
	t.Setenv("SOLOAPI_API_KEY", "sk-test")
	t.Setenv("SOLOAPI_TOKEN", "sess-test")

	tmpDir := t.TempDir()
	imgFile := filepath.Join(tmpDir, "in.png")
	audioFile := filepath.Join(tmpDir, "in.wav")
	speechOut := filepath.Join(tmpDir, "out.mp3")
	videoOut := filepath.Join(tmpDir, "out.mp4")
	_ = os.WriteFile(imgFile, []byte("PNG"), 0o600)
	_ = os.WriteFile(audioFile, []byte("RIFF"), 0o600)

	cases := []struct {
		args []string
		want string
	}{
		{[]string{"doctor"}, "gateway: OK"},
		{[]string{"models"}, "solo-auto"},
		{[]string{"chat", "--model", "solo-auto", "hi"}, "Sync reply"},
		{[]string{"text", "hi"}, "Sync reply"},
		{[]string{"chat", "--stream", "hi"}, "Hello SoloAPI"},
		{[]string{"image", "generate", "cat"}, "https://img.test/1.png"},
		{[]string{"image", "edit", "--image", imgFile, "make blue"}, "edited.png"},
		{[]string{"audio", "speech", "--out", speechOut, "hello"}, "saved 7 bytes"},
		{[]string{"audio", "transcribe", "--file", audioFile}, "hello transcription"},
		{[]string{"video", "create", "rocket"}, "vid_1"},
		{[]string{"video", "list"}, "vid_1"},
		{[]string{"video", "get", "vid_1"}, "completed"},
		{[]string{"video", "content", "--out", videoOut, "vid_1"}, "saved 8 bytes"},
		{[]string{"video", "delete", "vid_1"}, `"deleted":true`},
		{[]string{"auth", "login", "--email", "u@test", "--password", "pw"}, "sess_tok_1"},
		{[]string{"auth", "me"}, "cli@soloapi.test"},
		{[]string{"auth", "keys", "list"}, "api_keys"},
		{[]string{"auth", "keys", "create", "--name", "k1", "--allowed-models", "gpt-4o,solo-auto", "--rpm", "30"}, "sk-solo-created"},
		{[]string{"auth", "keys", "rotate", "key_1"}, "sk-solo-rotated"},
		{[]string{"auth", "keys", "revoke", "key_1"}, `"ok":true`},
		{[]string{"product", "list", "--workspace", "ws_1"}, "app_1"},
		{[]string{"app", "create", "--workspace", "ws_1", "--slug", "demo", "--name", "Demo"}, "rt-solo-init"},
		{[]string{"product", "rotate-token", "--workspace", "ws_1", "--app", "app_1"}, "rt-solo-rotated"},
		{[]string{"product", "runtime-config", "--app", "app_1", "--runtime-token", "rt-solo-rotated"}, "solo-auto"},
		{[]string{"ops", "overview"}, "/api/v1/analytics/overview"},
		{[]string{"ops", "providers"}, "/api/v1/providers"},
		{[]string{"ops", "plans"}, "/api/v1/payment/plans"},
		{[]string{"ops", "subscriptions"}, "/api/v1/payment/subscriptions"},
	}

	for _, tc := range cases {
		var out, errBuf bytes.Buffer
		if code := run(tc.args, &out, &errBuf); code != 0 || !strings.Contains(out.String(), tc.want) {
			t.Fatalf("cli %v failed: code=%d out=%q err=%q (want %q)", tc.args, code, out.String(), errBuf.String(), tc.want)
		}
	}
}

func TestChatStreamFinalization(t *testing.T) {
	const delta = "data:" + `{"choices":[{"delta":{"content":"partial"}}]}` + "\n\n"
	for _, tc := range []struct {
		name    string
		trailer string
		cut     bool
		wantErr string
	}{
		{name: "success"},
		{name: "billing after DONE", trailer: "settlement_failed", wantErr: "settlement_failed"},
		{name: "missing usage", trailer: "upstream_usage_missing", wantErr: "upstream_usage_missing"},
		{name: "upstream interruption", trailer: "upstream_stream_incomplete", wantErr: "upstream_stream_incomplete"},
		{name: "truncated response", cut: true, wantErr: "unexpected EOF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				if tc.cut {
					w.Header().Set("Content-Length", "1024")
					fmt.Fprint(w, delta)
					return
				}
				w.Header().Set("Trailer", "X-SoloAPI-Stream-Error")
				// A valid SSE event may exceed the default scanner limit.
				fmt.Fprint(w, "data:", strings.Repeat(" ", 70*1024), "{}\n\n")
				fmt.Fprint(w, delta, "data: [DONE]\n\n")
				if tc.trailer != "" {
					w.Header().Set("X-SoloAPI-Stream-Error", tc.trailer)
				}
			}))
			defer srv.Close()
			t.Setenv("SOLOAPI_URL", srv.URL)
			t.Setenv("SOLOAPI_API_KEY", "sk-test")
			var out, diagnostics bytes.Buffer
			code := run([]string{"chat", "--stream", "hi"}, &out, &diagnostics)
			if out.String() != "partial\n" {
				t.Fatalf("unexpected stdout: %q", out.String())
			}
			if tc.wantErr == "" {
				if code != 0 || diagnostics.Len() != 0 {
					t.Fatalf("expected success, got %d: %s", code, diagnostics.String())
				}
			} else if code == 0 || !strings.Contains(diagnostics.String(), tc.wantErr) {
				t.Fatalf("expected failure containing %q, got %d: %q", tc.wantErr, code, diagnostics.String())
			}
		})
	}
}
