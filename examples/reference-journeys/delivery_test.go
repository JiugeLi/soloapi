package reference_journeys_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/google/uuid"
)

// This single-document handler belongs to the example App. Only mount it
// after the task has settled. The task ID is a locator, never a credential.
func deckDownload(s *auth.Service, workspace, app, owner uuid.UUID, task string, html []byte) http.Handler {
	return s.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		p, ok := auth.PrincipalFromContext(r.Context())
		if !ok || p.WorkspaceID != workspace || p.AppID != app || p.UserID != owner ||
			r.Method != http.MethodGet || r.URL.Path != "/decks/"+task {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="slides.html"`)
		_, _ = w.Write(html)
	}))
}

var page = template.Must(template.New("slides").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Title}}</title>
<style>
body{margin:0;background:#092032;color:white;font-family:system-ui,sans-serif}
section{box-sizing:border-box;min-height:100vh;padding:10vw;break-after:page}
section:nth-child(even){background:#133849}
small{color:#7cf4d4;letter-spacing:.1em}
h1{font-size:clamp(2rem,6vw,6rem);overflow-wrap:anywhere}
</style></head><body>{{range .Slides}}
<section><small>{{$.Title}}</small><h1>{{.}}</h1></section>{{end}}
</body></html>`))

func renderDeck(raw string) ([]byte, error) {
	var d slideDeck
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		return nil, err
	}
	if strings.TrimSpace(d.Title) == "" || len(d.Slides) == 0 {
		return nil, errors.New("missing title or slides")
	}
	for _, slide := range d.Slides {
		if strings.TrimSpace(slide) == "" {
			return nil, errors.New("blank slide")
		}
	}
	var buf bytes.Buffer
	if err := page.Execute(&buf, d); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func TestRenderDeck(t *testing.T) {
	for _, raw := range []string{"", "invalid", `{"title":" ","slides":["one"]}`, `{"title":"Deck","slides":[]}`, `{"title":"Deck","slides":["one"," "]}`} {
		if _, err := renderDeck(raw); err == nil {
			t.Errorf("accepted invalid presentation %q", raw)
		}
	}
	html, err := renderDeck(`{"title":"A & B","slides":["<b>plain text</b>"]}`)
	if err != nil || !bytes.Contains(html, []byte("<h1>&lt;b&gt;plain text&lt;/b&gt;</h1>")) {
		t.Fatalf("slide text was not escaped: %v", err)
	}
}

func fetchDeck(t *testing.T, srv *httptest.Server, task, token string, want int) []byte {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/decks/"+task, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != want {
		t.Fatalf("download returned %d, want %d", res.StatusCode, want)
	}
	if want != http.StatusOK {
		if res.Header.Get("Content-Disposition") != "" || bytes.Contains(data, []byte("SoloAPI Reference Deck")) {
			t.Fatal("denied download exposed the deck")
		}
		return nil
	}
	if res.Header.Get("Content-Disposition") != `attachment; filename="slides.html"` || res.Header.Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatal("missing HTML attachment headers")
	}
	return data
}

func saveAndCheckDeck(t *testing.T, data []byte) {
	t.Helper()
	dir := t.TempDir()
	if parent := os.Getenv("SOLOAPI_DEMO_OUTPUT"); parent != "" {
		var err error
		dir, err = os.MkdirTemp(parent, "soloapi-deck-")
		if err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "slides.html")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"<title>SoloAPI Reference Deck</title>", "<h1>Slide 1: Problem</h1>", "<h1>Slide 2: Solution</h1>", "</body></html>"} {
		if !bytes.Contains(saved, []byte(part)) {
			t.Fatalf("download missing %q", part)
		}
	}
	if os.Getenv("SOLOAPI_DEMO_OUTPUT") != "" {
		t.Logf("Saved verified deck to %s", path)
	}
}
