package gateway

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/JiugeLi/soloapi/internal/auth"
)

func compressGzip(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(data); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func compressZlib(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		t.Fatalf("zlib write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zlib close: %v", err)
	}
	return buf.Bytes()
}

func compressRawFlate(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	fw, err := flate.NewWriter(&buf, flate.DefaultCompression)
	if err != nil {
		t.Fatalf("flate new: %v", err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatalf("flate write: %v", err)
	}
	if err := fw.Close(); err != nil {
		t.Fatalf("flate close: %v", err)
	}
	return buf.Bytes()
}

func decodeErrorJSON(t *testing.T, rec *httptest.ResponseRecorder) (code, message string) {
	t.Helper()
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal error body: %v (raw=%s)", err, rec.Body.String())
	}
	return body.Error.Code, body.Error.Message
}

func TestReadModelJSONPayloadCompressed(t *testing.T) {
	rawJSON := []byte(`{"model":"solo-auto","messages":[{"role":"user","content":"hello"}]}`)
	cases := []struct {
		name     string
		encoding string
		body     []byte
	}{
		{name: "gzip", encoding: "gzip", body: compressGzip(t, rawJSON)},
		{name: "x-gzip", encoding: "x-gzip", body: compressGzip(t, rawJSON)},
		{name: "deflate-zlib", encoding: "deflate", body: compressZlib(t, rawJSON)},
		{name: "deflate-raw", encoding: "deflate", body: compressRawFlate(t, rawJSON)},
	}

	h := &Handler{modelRequestMaxBytes: 1 << 20}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(tc.body))
			req.Header.Set("Content-Encoding", tc.encoding)
			req.Header.Set("X-Request-Id", "req-compressed-"+tc.name)
			rec := httptest.NewRecorder()

			payload, model, ok := h.readModelJSONPayload(rec, req, auth.Principal{})
			if !ok {
				t.Fatalf("expected ok=true, got status=%d body=%s", rec.Code, rec.Body.String())
			}
			if model != "solo-auto" {
				t.Fatalf("expected model=solo-auto, got %q", model)
			}
			if payload["model"] != "solo-auto" {
				t.Fatalf("unexpected payload model: %v", payload["model"])
			}
			if got := rec.Header().Get("X-Request-Id"); got != "req-compressed-"+tc.name {
				t.Fatalf("expected X-Request-Id echoed, got %q", got)
			}
		})
	}
}

func TestReadModelJSONPayloadRejections(t *testing.T) {
	t.Run("corrupt gzip", func(t *testing.T) {
		h := &Handler{modelRequestMaxBytes: 1 << 20}
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader([]byte("not-gzip-bytes")))
		req.Header.Set("Content-Encoding", "gzip")
		req.Header.Set("X-Request-Id", "req-corrupt-gz")
		rec := httptest.NewRecorder()

		_, _, ok := h.readModelJSONPayload(rec, req, auth.Principal{})
		if ok {
			t.Fatal("expected ok=false")
		}
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected status 400, got %d", rec.Code)
		}
		code, msg := decodeErrorJSON(t, rec)
		if code != "bad_request" || msg != "invalid gzip request body" {
			t.Fatalf("unexpected error: code=%q msg=%q", code, msg)
		}
		if got := rec.Header().Get("X-Request-Id"); got != "req-corrupt-gz" {
			t.Fatalf("expected X-Request-Id echoed, got %q", got)
		}
	})

	t.Run("gzip zip bomb exceeds decompressed limit", func(t *testing.T) {
		h := &Handler{modelRequestMaxBytes: 1024}
		big := []byte(`{"model":"solo-auto","pad":"` + strings.Repeat("A", 4096) + `"}`)
		gz := compressGzip(t, big)
		if len(gz) >= 1024 {
			t.Fatalf("expected compressed payload < 1024 bytes, got %d", len(gz))
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(gz))
		req.Header.Set("Content-Encoding", "gzip")
		req.Header.Set("X-Request-Id", "req-zip-bomb")
		rec := httptest.NewRecorder()

		_, _, ok := h.readModelJSONPayload(rec, req, auth.Principal{})
		if ok {
			t.Fatal("expected ok=false")
		}
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected status 413, got %d", rec.Code)
		}
		code, _ := decodeErrorJSON(t, rec)
		if code != "request_entity_too_large" {
			t.Fatalf("unexpected error code %q", code)
		}
		if got := rec.Header().Get("X-Request-Id"); got != "req-zip-bomb" {
			t.Fatalf("expected X-Request-Id echoed, got %q", got)
		}
	})

	t.Run("unsupported content encoding", func(t *testing.T) {
		h := &Handler{modelRequestMaxBytes: 1 << 20}
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader([]byte(`{}`)))
		req.Header.Set("Content-Encoding", "br")
		req.Header.Set("X-Request-Id", "req-br")
		rec := httptest.NewRecorder()

		_, _, ok := h.readModelJSONPayload(rec, req, auth.Principal{})
		if ok {
			t.Fatal("expected ok=false")
		}
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("expected status 415, got %d", rec.Code)
		}
		code, _ := decodeErrorJSON(t, rec)
		if code != "unsupported_content_encoding" {
			t.Fatalf("unexpected error code %q", code)
		}
		if got := rec.Header().Get("X-Request-Id"); got != "req-br" {
			t.Fatalf("expected X-Request-Id echoed, got %q", got)
		}
	})

	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "malformed json", body: `{"model":`},
		{name: "json null", body: `null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &Handler{modelRequestMaxBytes: 1 << 20}
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader([]byte(tc.body)))
			req.Header.Set("X-Request-Id", "req-"+tc.name)
			rec := httptest.NewRecorder()

			_, _, ok := h.readModelJSONPayload(rec, req, auth.Principal{})
			if ok {
				t.Fatal("expected ok=false")
			}
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected status 400, got %d", rec.Code)
			}
			code, msg := decodeErrorJSON(t, rec)
			if code != "bad_request" || msg != "invalid JSON body" {
				t.Fatalf("unexpected error: code=%q msg=%q", code, msg)
			}
			if got := rec.Header().Get("X-Request-Id"); got != "req-"+tc.name {
				t.Fatalf("expected X-Request-Id echoed, got %q", got)
			}
		})
	}
}

func TestCountTokensCompressedErrors(t *testing.T) {
	decodeAnthropicErr := func(t *testing.T, rec *httptest.ResponseRecorder) (errType, msg string) {
		t.Helper()
		var body struct {
			Type  string `json:"type"`
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal anthropic error: %v (raw=%s)", err, rec.Body.String())
		}
		if body.Type != "error" {
			t.Fatalf("expected top-level type=error, got %q", body.Type)
		}
		return body.Error.Type, body.Error.Message
	}

	t.Run("gzip valid json missing model returns anthropic 400", func(t *testing.T) {
		h := &Handler{modelRequestMaxBytes: 1 << 20}
		gz := compressGzip(t, []byte(`{"messages":[{"role":"user","content":"hi"}]}`))
		req := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", bytes.NewReader(gz))
		req.Header.Set("Content-Encoding", "gzip")
		req.Header.Set("X-Request-Id", "req-ct-valid-gz")
		rec := httptest.NewRecorder()

		h.handleCountTokens(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d (%s)", rec.Code, rec.Body.String())
		}
		errType, msg := decodeAnthropicErr(t, rec)
		if errType != "invalid_request_error" || msg != "model is required" {
			t.Fatalf("unexpected error: type=%q msg=%q", errType, msg)
		}
		if got := rec.Header().Get("X-Request-Id"); got != "req-ct-valid-gz" {
			t.Fatalf("expected X-Request-Id echoed, got %q", got)
		}
	})

	t.Run("gzip invalid json returns anthropic 400", func(t *testing.T) {
		h := &Handler{modelRequestMaxBytes: 1 << 20}
		gz := compressGzip(t, []byte(`{"model":`))
		req := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", bytes.NewReader(gz))
		req.Header.Set("Content-Encoding", "gzip")
		req.Header.Set("X-Request-Id", "req-ct-bad-json")
		rec := httptest.NewRecorder()

		h.handleCountTokens(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d (%s)", rec.Code, rec.Body.String())
		}
		errType, msg := decodeAnthropicErr(t, rec)
		if errType != "invalid_request_error" || msg != "invalid JSON request body" {
			t.Fatalf("unexpected error: type=%q msg=%q", errType, msg)
		}
		if got := rec.Header().Get("X-Request-Id"); got != "req-ct-bad-json" {
			t.Fatalf("expected X-Request-Id echoed, got %q", got)
		}
	})

	t.Run("gzip corrupt bytes returns anthropic 400", func(t *testing.T) {
		h := &Handler{modelRequestMaxBytes: 1 << 20}
		req := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", bytes.NewReader([]byte("corrupt")))
		req.Header.Set("Content-Encoding", "gzip")
		req.Header.Set("X-Request-Id", "req-ct-corrupt")
		rec := httptest.NewRecorder()

		h.handleCountTokens(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d (%s)", rec.Code, rec.Body.String())
		}
		errType, msg := decodeAnthropicErr(t, rec)
		if errType != "invalid_request_error" || msg != "invalid gzip request body" {
			t.Fatalf("unexpected error: type=%q msg=%q", errType, msg)
		}
		if got := rec.Header().Get("X-Request-Id"); got != "req-ct-corrupt" {
			t.Fatalf("expected X-Request-Id echoed, got %q", got)
		}
	})

	t.Run("gzip zip bomb returns anthropic 413", func(t *testing.T) {
		h := &Handler{modelRequestMaxBytes: 1024}
		big := []byte(`{"model":"solo-auto","pad":"` + strings.Repeat("B", 4096) + `"}`)
		gz := compressGzip(t, big)
		req := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", bytes.NewReader(gz))
		req.Header.Set("Content-Encoding", "gzip")
		req.Header.Set("X-Request-Id", "req-ct-bomb")
		rec := httptest.NewRecorder()

		h.handleCountTokens(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected 413, got %d (%s)", rec.Code, rec.Body.String())
		}
		errType, _ := decodeAnthropicErr(t, rec)
		if errType != "invalid_request_error" {
			t.Fatalf("unexpected error type %q", errType)
		}
		if got := rec.Header().Get("X-Request-Id"); got != "req-ct-bomb" {
			t.Fatalf("expected X-Request-Id echoed, got %q", got)
		}
	})
}
