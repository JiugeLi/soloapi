package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"time"
)

// StarterWorkerScript is a zero-dependency Cloudflare Worker ES module template
// pre-wired to call back into SoloAPI Core via SOLOAPI_BASE_URL & SOLOAPI_RUNTIME_TOKEN.
const StarterWorkerScript = `export default {
  async fetch(request, env) {
    const url = new URL(request.url);
    if (url.pathname === "/healthz") {
      return Response.json({ ok: true, app_id: env.SOLOAPI_APP_ID });
    }
    const cfgRes = await fetch(env.SOLOAPI_BASE_URL + "/api/v1/app-runtime/config", {
      headers: {
        "Authorization": "Bearer " + env.SOLOAPI_RUNTIME_TOKEN,
        "X-SoloAPI-App-Id": env.SOLOAPI_APP_ID,
      },
    });
    const config = await cfgRes.json();
    return Response.json({ app: config.app, workspace: config.workspace, status: "running" });
  },
};
`

// UploadWorkerInput contains the Worker bundle and environment bindings to deploy.
type UploadWorkerInput struct {
	AccountID    string
	APIToken     string
	WorkerName   string
	WorkerScript string
	Bindings     map[string]string
}

// CloudflareClient abstracts Cloudflare REST API calls so deployments are testable locally.
type CloudflareClient interface {
	VerifyToken(ctx context.Context, accountID, apiToken string) error
	UploadWorker(ctx context.Context, in UploadWorkerInput) error
	BindCustomDomain(ctx context.Context, accountID, apiToken, workerName, hostname string) error
}

// HTTPCloudflareClient implements CloudflareClient against Cloudflare v4 REST API.
type HTTPCloudflareClient struct {
	BaseURL string
	HTTP    *http.Client
}

// NewHTTPCloudflareClient creates a Cloudflare v4 REST API client.
func NewHTTPCloudflareClient(baseURL string) *HTTPCloudflareClient {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = "https://api.cloudflare.com/client/v4"
	}
	return &HTTPCloudflareClient{
		BaseURL: strings.TrimRight(baseURL, "/"),
		HTTP:    &http.Client{Timeout: 30 * time.Second},
	}
}

func (c *HTTPCloudflareClient) VerifyToken(ctx context.Context, accountID, apiToken string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/accounts/"+accountID, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+apiToken)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("cloudflare verify token: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("cloudflare verify token failed (%d): %s", resp.StatusCode, string(body))
	}
	return nil
}

func (c *HTTPCloudflareClient) UploadWorker(ctx context.Context, in UploadWorkerInput) error {
	script := in.WorkerScript
	if strings.TrimSpace(script) == "" {
		script = StarterWorkerScript
	}

	type cfBinding struct {
		Type string `json:"type"`
		Name string `json:"name"`
		Text string `json:"text"`
	}
	bindings := make([]cfBinding, 0, len(in.Bindings))
	for k, v := range in.Bindings {
		bType := "plain_text"
		if strings.Contains(strings.ToUpper(k), "TOKEN") || strings.Contains(strings.ToUpper(k), "SECRET") {
			bType = "secret_text"
		}
		bindings = append(bindings, cfBinding{Type: bType, Name: k, Text: v})
	}

	metaBytes, err := json.Marshal(map[string]any{
		"main_module":        "worker.js",
		"compatibility_date": "2026-06-25",
		"bindings":           bindings,
	})
	if err != nil {
		return err
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)

	metaPart, err := mw.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": []string{`form-data; name="metadata"`},
		"Content-Type":        []string{"application/json"},
	})
	if err != nil {
		return err
	}
	if _, err := metaPart.Write(metaBytes); err != nil {
		return err
	}

	scriptPart, err := mw.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": []string{`form-data; name="worker.js"; filename="worker.js"`},
		"Content-Type":        []string{"application/javascript+module"},
	})
	if err != nil {
		return err
	}
	if _, err := scriptPart.Write([]byte(script)); err != nil {
		return err
	}
	if err := mw.Close(); err != nil {
		return err
	}

	url := fmt.Sprintf("%s/accounts/%s/workers/scripts/%s", c.BaseURL, in.AccountID, in.WorkerName)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+in.APIToken)
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("cloudflare upload worker: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("cloudflare upload worker failed (%d): %s", resp.StatusCode, string(body))
	}
	return nil
}

func (c *HTTPCloudflareClient) BindCustomDomain(ctx context.Context, accountID, apiToken, workerName, hostname string) error {
	payload, _ := json.Marshal(map[string]any{
		"hostname":    hostname,
		"service":     workerName,
		"environment": "production",
	})
	url := fmt.Sprintf("%s/accounts/%s/workers/domains", c.BaseURL, accountID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+apiToken)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("cloudflare bind domain: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("cloudflare bind domain failed (%d): %s", resp.StatusCode, string(body))
	}
	return nil
}
