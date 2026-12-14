package deploy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"sort"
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

// UploadWorkerInput contains the Worker bundle and environment bindings to upload as a version.
type UploadWorkerInput struct {
	AccountID    string
	APIToken     string
	WorkerName   string
	WorkerScript string
	VersionTag   string
	Bindings     map[string]string
}

// UploadWorkerResult records the immutable remote Cloudflare Worker version ID and script digest.
type UploadWorkerResult struct {
	VersionID    string
	ScriptSHA256 string
}

// ActiveWorkerDeployment describes the live activated deployment on Cloudflare Workers.
type ActiveWorkerDeployment struct {
	DeploymentID string
	VersionID    string
}

// CloudflareClient abstracts Cloudflare REST API calls so deployments and rollbacks are testable locally.
type CloudflareClient interface {
	VerifyToken(ctx context.Context, accountID, apiToken string) error
	UploadWorker(ctx context.Context, in UploadWorkerInput) (UploadWorkerResult, error)
	ActivateWorkerVersion(ctx context.Context, accountID, apiToken, workerName, versionID string) (ActiveWorkerDeployment, error)
	GetActiveWorkerDeployment(ctx context.Context, accountID, apiToken, workerName string) (ActiveWorkerDeployment, error)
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

func (c *HTTPCloudflareClient) UploadWorker(ctx context.Context, in UploadWorkerInput) (UploadWorkerResult, error) {
	script := in.WorkerScript
	if strings.TrimSpace(script) == "" {
		script = StarterWorkerScript
	}
	sum := sha256.Sum256([]byte(script))
	scriptSHA := hex.EncodeToString(sum[:])

	type cfBinding struct {
		Type string `json:"type"`
		Name string `json:"name"`
		Text string `json:"text"`
	}
	keys := make([]string, 0, len(in.Bindings))
	for k := range in.Bindings {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	bindings := make([]cfBinding, 0, len(keys))
	for _, k := range keys {
		v := in.Bindings[k]
		bType := "plain_text"
		if strings.Contains(strings.ToUpper(k), "TOKEN") || strings.Contains(strings.ToUpper(k), "SECRET") {
			bType = "secret_text"
		}
		bindings = append(bindings, cfBinding{Type: bType, Name: k, Text: v})
	}

	metaMap := map[string]any{
		"main_module":        "worker.js",
		"compatibility_date": "2026-06-25",
		"bindings":           bindings,
	}
	if strings.TrimSpace(in.VersionTag) != "" {
		metaMap["annotations"] = map[string]string{
			"workers/tag": strings.TrimSpace(in.VersionTag),
		}
	}
	metaBytes, err := json.Marshal(metaMap)
	if err != nil {
		return UploadWorkerResult{}, err
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)

	metaPart, err := mw.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": []string{`form-data; name="metadata"`},
		"Content-Type":        []string{"application/json"},
	})
	if err != nil {
		return UploadWorkerResult{}, err
	}
	if _, err := metaPart.Write(metaBytes); err != nil {
		return UploadWorkerResult{}, err
	}

	scriptPart, err := mw.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": []string{`form-data; name="worker.js"; filename="worker.js"`},
		"Content-Type":        []string{"application/javascript+module"},
	})
	if err != nil {
		return UploadWorkerResult{}, err
	}
	if _, err := scriptPart.Write([]byte(script)); err != nil {
		return UploadWorkerResult{}, err
	}
	if err := mw.Close(); err != nil {
		return UploadWorkerResult{}, err
	}

	url := fmt.Sprintf("%s/accounts/%s/workers/scripts/%s/versions", c.BaseURL, in.AccountID, in.WorkerName)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, &buf)
	if err != nil {
		return UploadWorkerResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+in.APIToken)
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return UploadWorkerResult{}, fmt.Errorf("cloudflare upload worker version: %w", err)
	}
	defer resp.Body.Close()
	rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if resp.StatusCode >= 300 {
		return UploadWorkerResult{}, fmt.Errorf("cloudflare upload worker version failed (%d): %s", resp.StatusCode, string(rawBody))
	}

	var parsed struct {
		Success bool `json:"success"`
		Result  struct {
			ID        string `json:"id"`
			VersionID string `json:"version_id"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rawBody, &parsed); err != nil {
		return UploadWorkerResult{}, fmt.Errorf("parse cloudflare version response: %w", err)
	}
	versionID := strings.TrimSpace(parsed.Result.ID)
	if versionID == "" {
		versionID = strings.TrimSpace(parsed.Result.VersionID)
	}
	if versionID == "" {
		return UploadWorkerResult{}, errors.New("cloudflare upload worker returned empty version id")
	}
	return UploadWorkerResult{
		VersionID:    versionID,
		ScriptSHA256: scriptSHA,
	}, nil
}

func (c *HTTPCloudflareClient) ActivateWorkerVersion(ctx context.Context, accountID, apiToken, workerName, versionID string) (ActiveWorkerDeployment, error) {
	if strings.TrimSpace(versionID) == "" {
		return ActiveWorkerDeployment{}, errors.New("version_id is required")
	}
	payload, _ := json.Marshal(map[string]any{
		"strategy": "percentage",
		"versions": []map[string]any{
			{
				"version_id": versionID,
				"percentage": 100,
			},
		},
	})
	url := fmt.Sprintf("%s/accounts/%s/workers/scripts/%s/deployments", c.BaseURL, accountID, workerName)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return ActiveWorkerDeployment{}, err
	}
	req.Header.Set("Authorization", "Bearer "+apiToken)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return ActiveWorkerDeployment{}, fmt.Errorf("cloudflare activate version: %w", err)
	}
	defer resp.Body.Close()
	rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if resp.StatusCode >= 300 {
		return ActiveWorkerDeployment{}, fmt.Errorf("cloudflare activate version failed (%d): %s", resp.StatusCode, string(rawBody))
	}

	var parsed struct {
		Result cfDeploymentPayload `json:"result"`
	}
	if err := json.Unmarshal(rawBody, &parsed); err != nil {
		return ActiveWorkerDeployment{}, fmt.Errorf("parse cloudflare activate response: %w", err)
	}
	activeVer := parsed.Result.primaryVersionID()
	if activeVer == "" {
		activeVer = versionID
	}
	return ActiveWorkerDeployment{
		DeploymentID: parsed.Result.ID,
		VersionID:    activeVer,
	}, nil
}

func (c *HTTPCloudflareClient) GetActiveWorkerDeployment(ctx context.Context, accountID, apiToken, workerName string) (ActiveWorkerDeployment, error) {
	url := fmt.Sprintf("%s/accounts/%s/workers/scripts/%s/deployments", c.BaseURL, accountID, workerName)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return ActiveWorkerDeployment{}, err
	}
	req.Header.Set("Authorization", "Bearer "+apiToken)

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return ActiveWorkerDeployment{}, fmt.Errorf("cloudflare get active deployment: %w", err)
	}
	defer resp.Body.Close()
	rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 16384))
	if resp.StatusCode >= 300 {
		return ActiveWorkerDeployment{}, fmt.Errorf("cloudflare get active deployment failed (%d): %s", resp.StatusCode, string(rawBody))
	}

	var parsed struct {
		Result struct {
			Deployments []cfDeploymentPayload `json:"deployments"`
			cfDeploymentPayload
		} `json:"result"`
	}
	if err := json.Unmarshal(rawBody, &parsed); err != nil {
		return ActiveWorkerDeployment{}, fmt.Errorf("parse cloudflare deployments response: %w", err)
	}
	if len(parsed.Result.Deployments) > 0 {
		d := parsed.Result.Deployments[0]
		return ActiveWorkerDeployment{DeploymentID: d.ID, VersionID: d.primaryVersionID()}, nil
	}
	if parsed.Result.ID != "" || len(parsed.Result.Versions) > 0 {
		return ActiveWorkerDeployment{DeploymentID: parsed.Result.ID, VersionID: parsed.Result.primaryVersionID()}, nil
	}
	return ActiveWorkerDeployment{}, errors.New("no active cloudflare worker deployment found")
}

type cfDeploymentPayload struct {
	ID       string `json:"id"`
	Versions []struct {
		VersionID  string  `json:"version_id"`
		Percentage float64 `json:"percentage"`
	} `json:"versions"`
}

func (p cfDeploymentPayload) primaryVersionID() string {
	bestID := ""
	bestPct := -1.0
	for _, v := range p.Versions {
		if strings.TrimSpace(v.VersionID) != "" && v.Percentage >= bestPct {
			bestID = strings.TrimSpace(v.VersionID)
			bestPct = v.Percentage
		}
	}
	return bestID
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
