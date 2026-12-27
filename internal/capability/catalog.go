package capability

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"unicode"
)

// ProviderService is a suggestion, not evidence of inference permission.
// Paths are always relative to the configured provider's own origin.
type ProviderService struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Category string `json:"category"`
	Path     string `json:"path,omitempty"`
	Method   string `json:"method,omitempty"`
	Adapter  string `json:"adapter,omitempty"`
	Preset   bool   `json:"preset,omitempty"`
}

func (s *ProviderTestResult) add(item ProviderService) {
	if len(item.Name) == 0 || len(item.Name) > 256 || strings.IndexFunc(item.Name, unicode.IsControl) >= 0 || len(s.Services) >= 2000 {
		return
	}
	item.ID = item.Category + ":" + item.Name
	for _, old := range s.Services {
		if old.ID == item.ID {
			return
		}
	}
	s.Services = append(s.Services, item)
}
func (s *ProviderTestResult) addTools(names []string, path string) {
	for _, name := range names {
		s.add(ProviderService{Name: name, Category: "mcp", Path: path, Adapter: "mcp"})
	}
}

func getCatalog(ctx context.Context, client *http.Client, endpoint, key string, out any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return err
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return errors.New("catalog unavailable")
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out)
}

func (s *ProviderTestResult) openAPI(data []byte, base *url.URL) {
	var spec struct {
		Paths map[string]map[string]json.RawMessage
	}
	if json.Unmarshal(data, &spec) != nil {
		return
	}
	for path, methods := range spec.Paths {
		if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.Contains(path, "/v1/messages") || strings.ContainsAny(path, "{}?#") || strings.Contains(path, "..") {
			continue
		}
		for verb, raw := range methods {
			var operation struct{ OperationID string }
			if verb != strings.ToLower(verb) || json.Unmarshal(raw, &operation) != nil {
				continue
			}
			method, err := ToolMethod(verb)
			if err != nil {
				continue
			}
			if operation.OperationID == "" {
				operation.OperationID = method + " " + path
			}
			s.add(ProviderService{Name: operation.OperationID, Category: "api", Method: method, Path: strings.TrimRight(base.EscapedPath(), "/") + path})
		}
	}
}

func (s *ProviderTestResult) modelService(id string, labels []string, base *url.URL) {
	host := base.Hostname()
	ali := host == "dashscope.aliyuncs.com" || strings.HasSuffix(host, ".maas.aliyuncs.com")
	google := host == "generativelanguage.googleapis.com"
	lower := strings.ToLower(id)
	has := func(values ...string) bool {
		for _, v := range values {
			for _, label := range labels {
				if strings.EqualFold(v, label) {
					return true
				}
			}
		}
		return false
	}
	item := ProviderService{Name: id, Category: "model"}
	switch {
	case strings.Contains(lower, "realtime") || has("TR", "ME", "3D-generation", "Realtime-Omni", "Realtime-Text-to-Speech", "Realtime-Audio-Translate", "Realtime-Chatting"):
		return
	case has("VG", "video") || strings.HasPrefix(lower, "veo-") || strings.HasPrefix(lower, "sora-") || (strings.HasPrefix(lower, "wan") && strings.Contains(lower, "t2v")):
		item.Category = "video"
		item.Path = "/v1/videos"
	case has("TTS", "audio") || strings.Contains(lower, "tts") && !strings.Contains(lower, "realtime"):
		item.Category = "speech"
		item.Path = "/v1/audio/speech"
	case has("IG", "image") || strings.Contains(lower, "-image") || strings.HasPrefix(lower, "imagen-") || strings.HasPrefix(lower, "dall-e"):
		item.Category = "image"
		item.Path = "/v1/images/generations"
	case strings.Contains(lower, "embedding") || strings.Contains(lower, "rerank") || strings.Contains(lower, "whisper") || strings.Contains(lower, "-asr") || has("ASR", "Embedding", "Realtime-ASR"):
		return
	default:
		s.add(item)
		return
	}
	item.Adapter = "media"
	root := strings.TrimRight(base.EscapedPath(), "/")
	if strings.HasSuffix(root, "/v1") || strings.HasSuffix(root, "/v1beta/openai") {
		item.Path = root + strings.TrimPrefix(item.Path, "/v1")
	} else {
		item.Path = root + item.Path
	}
	if ali && item.Category == "video" {
		item.Adapter = "async"
		item.Path = "/api/v1/services/aigc/video-generation/video-synthesis"
	}
	if ali && item.Category == "speech" {
		item.Path = "/api/v1/services/aigc/multimodal-generation/generation"
		item.Adapter = "aliyun-tts"
	}
	if google {
		if strings.ContainsAny(id, "/?#") || strings.Contains(id, "..") {
			return
		}
		item.Adapter = "gemini"
		action := "generateContent"
		if item.Category == "video" {
			action = "predictLongRunning"
		} else if strings.HasPrefix(lower, "imagen-") {
			action = "predict"
		}
		item.Path = "/v1beta/models/" + url.PathEscape(id) + ":" + action
	}
	s.add(item)
}

func (s *ProviderTestResult) discover(ctx context.Context, client *http.Client, baseURL, key, protocol string, body []byte) {
	base, err := url.Parse(baseURL)
	if err != nil {
		return
	}
	if protocol == "http" {
		s.openAPI(body, base)
		if len(s.Services) == 0 {
			var spec json.RawMessage
			if getCatalog(ctx, client, strings.TrimRight(baseURL, "/")+"/openapi.json", key, &spec) == nil {
				s.openAPI(spec, base)
				if len(s.Services) > 0 {
					s.OK = true
				}
			}
		}
	}
	if strings.HasPrefix(protocol, "openai") {
		origin := base.Scheme + "://" + base.Host
		if base.Hostname() == "api.deepseek.com" {
			s.add(ProviderService{Name: "OCR", Category: "api", Adapter: "ocr", Path: "/v1/tools/ocr", Preset: true})
			s.add(ProviderService{Name: "TTS", Category: "speech", Adapter: "tts", Path: "/v1/tools/tts", Preset: true})
		}
		if base.Hostname() == "generativelanguage.googleapis.com" {
			s.googleCatalog(ctx, client, base, key)
		}
		if strings.HasSuffix(base.Hostname(), ".maas.aliyuncs.com") {
			for page := 1; page <= 15; page++ {
				var catalog struct {
					Output struct {
						Total  int
						Models []struct {
							Model        string
							Capabilities []string
						}
					}
				}
				if getCatalog(ctx, client, fmt.Sprintf("%s/api/v1/models?page_size=100&page_no=%d", origin, page), key, &catalog) != nil || len(catalog.Output.Models) == 0 {
					break
				}
				s.OK = true
				for _, m := range catalog.Output.Models {
					s.modelService(m.Model, m.Capabilities, base)
				}
				if page*100 >= catalog.Output.Total {
					break
				}
			}
			if strings.HasSuffix(base.Hostname(), ".cn-beijing.maas.aliyuncs.com") {
				const path = "/api/v2/connector/mcp"
				if session, err := startMCP(ctx, client, origin+path, key); err == nil {
					names, _ := session.list(ctx)
					s.addTools(names, path)
				}
			}
		}
		var listing struct {
			Data []struct {
				ID           string
				Output       []string `json:"output_modalities"`
				Capabilities json.RawMessage
			}
		}
		if json.Unmarshal(body, &listing) == nil {
			for _, m := range listing.Data {
				if base.Hostname() == "generativelanguage.googleapis.com" {
					m.ID = strings.TrimPrefix(m.ID, "models/")
				}
				var labels []string
				_ = json.Unmarshal(m.Capabilities, &labels)
				for _, v := range m.Output {
					if strings.EqualFold(v, "image") || strings.EqualFold(v, "audio") || strings.EqualFold(v, "video") {
						labels = append(labels, v)
					}
				}
				found := false
				for _, old := range s.Services {
					if old.Name == m.ID {
						found = true
						break
					}
				}
				if !found {
					s.modelService(m.ID, labels, base)
				}
			}
		}
	}
	sort.Slice(s.Services, func(i, j int) bool { return s.Services[i].ID < s.Services[j].ID })
}

// Native Gemini discovery also covers generators absent from the compatibility API.
func (s *ProviderTestResult) googleCatalog(ctx context.Context, client *http.Client, base *url.URL, key string) {
	token := ""
	for page := 0; page < 10; page++ {
		endpoint := base.Scheme + "://" + base.Host + "/v1beta/models?pageSize=100&pageToken=" + url.QueryEscape(token)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return
		}
		req.Header.Set("x-goog-api-key", key)
		resp, err := client.Do(req)
		if err != nil {
			return
		}
		var data struct {
			Models []struct {
				Name                       string
				SupportedGenerationMethods []string
			}
			NextPageToken string
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&data)
		resp.Body.Close()
		if resp.StatusCode != 200 || err != nil || len(data.Models) == 0 {
			return
		}
		s.OK = true
		for _, m := range data.Models {
			for _, method := range m.SupportedGenerationMethods {
				if method == "generateContent" || method == "predict" || method == "predictLongRunning" {
					s.modelService(strings.TrimPrefix(m.Name, "models/"), nil, base)
					break
				}
			}
		}
		token = data.NextPageToken
		if token == "" {
			return
		}
	}
}
