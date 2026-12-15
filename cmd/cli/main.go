package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printHelp(stderr)
		return 1
	}

	baseURL := strings.TrimRight(envOr("SOLOAPI_URL", "http://127.0.0.1:8080"), "/")
	apiKey := strings.TrimSpace(os.Getenv("SOLOAPI_API_KEY"))
	token := strings.TrimSpace(os.Getenv("SOLOAPI_TOKEN"))
	client := &http.Client{Timeout: 60 * time.Second}

	cmd := args[0]
	rest := args[1:]

	switch cmd {
	case "help", "-h", "--help":
		printHelp(stdout)
		return 0
	case "doctor", "ping":
		return runDoctor(client, baseURL, apiKey, stdout, stderr)
	case "models":
		return runModels(client, baseURL, apiKey, stdout, stderr)
	case "chat", "text":
		return runChat(client, baseURL, apiKey, rest, stdout, stderr)
	case "invoke":
		return runInvoke(client, baseURL, apiKey, rest, stdout, stderr)
	case "image":
		return runImage(client, baseURL, apiKey, rest, stdout, stderr)
	case "audio":
		return runAudio(client, baseURL, apiKey, rest, stdout, stderr)
	case "video":
		return runVideo(client, baseURL, apiKey, rest, stdout, stderr)
	case "auth":
		return runAuth(client, baseURL, token, rest, stdout, stderr)
	case "product", "app":
		return runProduct(client, baseURL, token, rest, stdout, stderr)
	case "ops":
		return runOps(client, baseURL, token, rest, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown command: %s\n\n", cmd)
		printHelp(stderr)
		return 1
	}
}

func runDoctor(client *http.Client, baseURL, apiKey string, stdout, stderr io.Writer) int {
	code, body, err := doRequest(client, http.MethodGet, baseURL+"/healthz", "", nil)
	if err != nil || code >= 300 {
		fmt.Fprintf(stderr, "healthz failed (%d): %v %s\n", code, err, string(body))
		return 1
	}
	fmt.Fprintf(stdout, "healthz: OK (%s)\n", strings.TrimSpace(string(body)))

	code, body, err = doRequest(client, http.MethodGet, baseURL+"/api/v1/setup/status", "", nil)
	if err != nil || code >= 300 {
		fmt.Fprintf(stderr, "setup/status failed (%d): %v %s\n", code, err, string(body))
		return 1
	}
	fmt.Fprintf(stdout, "setup:   %s\n", strings.TrimSpace(string(body)))

	if apiKey != "" {
		code, body, err = doRequest(client, http.MethodGet, baseURL+"/v1/models", apiKey, nil)
		if err != nil || code >= 300 {
			fmt.Fprintf(stderr, "models probe failed (%d): %v %s\n", code, err, string(body))
			return 1
		}
		fmt.Fprintf(stdout, "gateway: OK (%d bytes)\n", len(body))
	}
	return 0
}

func runModels(client *http.Client, baseURL, apiKey string, stdout, stderr io.Writer) int {
	if !requireEnv(apiKey, "SOLOAPI_API_KEY", stderr) {
		return 1
	}
	code, body, err := doRequest(client, http.MethodGet, baseURL+"/v1/models", apiKey, nil)
	return printResponseOrErr("models", code, body, err, stdout, stderr)
}

func runChat(client *http.Client, baseURL, apiKey string, args []string, stdout, stderr io.Writer) int {
	if !requireEnv(apiKey, "SOLOAPI_API_KEY", stderr) {
		return 1
	}
	fs := flag.NewFlagSet("chat", flag.ContinueOnError)
	fs.SetOutput(stderr)
	model := fs.String("model", "solo-auto", "target model slug or solo-auto")
	stream := fs.Bool("stream", false, "stream SSE tokens")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	prompt := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if prompt == "" {
		fmt.Fprintln(stderr, "usage: soloapi chat|text [--model solo-auto] [--stream] <prompt>")
		return 1
	}

	payload, _ := json.Marshal(map[string]any{
		"model":    *model,
		"stream":   *stream,
		"messages": []map[string]any{{"role": "user", "content": prompt}},
	})

	req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", bytes.NewReader(payload))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(resp.Body)
		fmt.Fprintf(stderr, "chat failed (%d): %s\n", resp.StatusCode, string(b))
		return 1
	}

	if *stream {
		scanner := bufio.NewScanner(resp.Body)
		// Match the gateway SSE line limit.
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			line := scanner.Text()
			payload, ok := strings.CutPrefix(line, "data:")
			if !ok {
				continue
			}
			data := strings.TrimSpace(payload)
			if data == "" || data == "[DONE]" {
				continue
			}
			var chunk struct {
				Choices []struct {
					Delta struct {
						Content string `json:"content"`
					} `json:"delta"`
				} `json:"choices"`
			}
			if json.Unmarshal([]byte(data), &chunk) == nil && len(chunk.Choices) > 0 {
				fmt.Fprint(stdout, chunk.Choices[0].Delta.Content)
			}
		}
		fmt.Fprintln(stdout)
		if err := scanner.Err(); err != nil {
			fmt.Fprintf(stderr, "chat stream read failed: %v\n", err)
			return 1
		}
		// Settlement can fail after [DONE]. Trailers are available only after EOF.
		if code := resp.Trailer.Get("X-SoloAPI-Stream-Error"); code != "" {
			fmt.Fprintf(stderr, "chat stream failed: %s (check request logs before retrying)\n", code)
			return 1
		}
		return 0
	}

	b, err := io.ReadAll(resp.Body)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	var res struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(b, &res) == nil && len(res.Choices) > 0 {
		fmt.Fprintln(stdout, res.Choices[0].Message.Content)
		return 0
	}
	fmt.Fprintln(stdout, string(b))
	return 0
}

func runInvoke(client *http.Client, baseURL, apiKey string, args []string, stdout, stderr io.Writer) int {
	if !requireEnv(apiKey, "SOLOAPI_API_KEY", stderr) {
		return 1
	}
	fs := flag.NewFlagSet("invoke", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kind := fs.String("kind", "", "optional capability kind: tool|mcp|agent")
	data := fs.String("data", "{}", "JSON request payload")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if fs.NArg() == 0 {
		fmt.Fprintln(stderr, "usage: soloapi invoke [--kind tool|mcp|agent] <slug> [--data '{}']")
		return 1
	}
	slug := fs.Arg(0)

	path := "/v1/capabilities/" + slug + "/invoke"
	switch *kind {
	case "tool":
		path = "/v1/tools/" + slug + "/invoke"
	case "mcp":
		path = "/v1/mcp/" + slug
	case "agent":
		path = "/v1/agents/" + slug + "/invoke"
	}

	code, body, err := doRequest(client, http.MethodPost, baseURL+path, apiKey, []byte(*data))
	return printResponseOrErr("invoke", code, body, err, stdout, stderr)
}

func runImage(client *http.Client, baseURL, apiKey string, args []string, stdout, stderr io.Writer) int {
	if !requireEnv(apiKey, "SOLOAPI_API_KEY", stderr) {
		return 1
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: soloapi image <generate|edit> [flags]")
		return 1
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "generate":
		fs := flag.NewFlagSet("image generate", flag.ContinueOnError)
		fs.SetOutput(stderr)
		model := fs.String("model", "gpt-image-1", "image model slug")
		size := fs.String("size", "1024x1024", "output size")
		n := fs.Int("n", 1, "number of images")
		if err := fs.Parse(rest); err != nil {
			return 1
		}
		prompt := strings.TrimSpace(strings.Join(fs.Args(), " "))
		if prompt == "" {
			fmt.Fprintln(stderr, "usage: soloapi image generate [--model gpt-image-1] [--size 1024x1024] [--n 1] <prompt>")
			return 1
		}
		payload, _ := json.Marshal(map[string]any{
			"model":  *model,
			"prompt": prompt,
			"size":   *size,
			"n":      *n,
		})
		code, body, err := doRequest(client, http.MethodPost, baseURL+"/v1/images/generations", apiKey, payload)
		return printResponseOrErr("image generate", code, body, err, stdout, stderr)
	case "edit":
		fs := flag.NewFlagSet("image edit", flag.ContinueOnError)
		fs.SetOutput(stderr)
		model := fs.String("model", "gpt-image-1", "image model slug")
		imagePath := fs.String("image", "", "path to source image")
		if err := fs.Parse(rest); err != nil {
			return 1
		}
		prompt := strings.TrimSpace(strings.Join(fs.Args(), " "))
		if *imagePath == "" || prompt == "" {
			fmt.Fprintln(stderr, "usage: soloapi image edit [--model gpt-image-1] --image <path> <prompt>")
			return 1
		}
		code, body, err := doMultipartRequest(client, baseURL+"/v1/images/edits", apiKey, map[string]string{
			"model":  *model,
			"prompt": prompt,
		}, "image", *imagePath)
		return printResponseOrErr("image edit", code, body, err, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown image subcommand: %s\n", sub)
		return 1
	}
}

func runAudio(client *http.Client, baseURL, apiKey string, args []string, stdout, stderr io.Writer) int {
	if !requireEnv(apiKey, "SOLOAPI_API_KEY", stderr) {
		return 1
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: soloapi audio <speech|transcribe> [flags]")
		return 1
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "speech":
		fs := flag.NewFlagSet("audio speech", flag.ContinueOnError)
		fs.SetOutput(stderr)
		model := fs.String("model", "tts-1", "TTS model slug")
		voice := fs.String("voice", "alloy", "voice name")
		outPath := fs.String("out", "", "optional output audio path")
		if err := fs.Parse(rest); err != nil {
			return 1
		}
		input := strings.TrimSpace(strings.Join(fs.Args(), " "))
		if input == "" {
			fmt.Fprintln(stderr, "usage: soloapi audio speech [--model tts-1] [--voice alloy] [--out out.mp3] <text>")
			return 1
		}
		payload, _ := json.Marshal(map[string]any{
			"model": *model,
			"voice": *voice,
			"input": input,
		})
		code, body, err := doRequest(client, http.MethodPost, baseURL+"/v1/audio/speech", apiKey, payload)
		if err != nil || code >= 300 {
			fmt.Fprintf(stderr, "audio speech failed (%d): %v %s\n", code, err, string(body))
			return 1
		}
		if *outPath != "" {
			if err := os.WriteFile(*outPath, body, 0o600); err != nil {
				fmt.Fprintf(stderr, "write audio failed: %v\n", err)
				return 1
			}
			fmt.Fprintf(stdout, "saved %d bytes to %s\n", len(body), *outPath)
			return 0
		}
		fmt.Fprintf(stdout, "received %d audio bytes\n", len(body))
		return 0
	case "transcribe":
		fs := flag.NewFlagSet("audio transcribe", flag.ContinueOnError)
		fs.SetOutput(stderr)
		model := fs.String("model", "whisper-1", "ASR model slug")
		filePath := fs.String("file", "", "path to audio file")
		if err := fs.Parse(rest); err != nil {
			return 1
		}
		if *filePath == "" {
			fmt.Fprintln(stderr, "usage: soloapi audio transcribe [--model whisper-1] --file <path>")
			return 1
		}
		code, body, err := doMultipartRequest(client, baseURL+"/v1/audio/transcriptions", apiKey, map[string]string{
			"model": *model,
		}, "file", *filePath)
		return printResponseOrErr("audio transcribe", code, body, err, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown audio subcommand: %s\n", sub)
		return 1
	}
}

func runVideo(client *http.Client, baseURL, apiKey string, args []string, stdout, stderr io.Writer) int {
	if !requireEnv(apiKey, "SOLOAPI_API_KEY", stderr) {
		return 1
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: soloapi video <create|list|get|delete|content> [flags]")
		return 1
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "create":
		fs := flag.NewFlagSet("video create", flag.ContinueOnError)
		fs.SetOutput(stderr)
		model := fs.String("model", "sora-2", "video model slug")
		seconds := fs.Int("seconds", 5, "duration seconds")
		size := fs.String("size", "1280x720", "video resolution")
		if err := fs.Parse(rest); err != nil {
			return 1
		}
		prompt := strings.TrimSpace(strings.Join(fs.Args(), " "))
		if prompt == "" {
			fmt.Fprintln(stderr, "usage: soloapi video create [--model sora-2] [--seconds 5] [--size 1280x720] <prompt>")
			return 1
		}
		payload, _ := json.Marshal(map[string]any{
			"model":   *model,
			"seconds": *seconds,
			"size":    *size,
			"prompt":  prompt,
		})
		code, body, err := doRequest(client, http.MethodPost, baseURL+"/v1/videos", apiKey, payload)
		return printResponseOrErr("video create", code, body, err, stdout, stderr)
	case "list":
		code, body, err := doRequest(client, http.MethodGet, baseURL+"/v1/videos", apiKey, nil)
		return printResponseOrErr("video list", code, body, err, stdout, stderr)
	case "get":
		if len(rest) == 0 {
			fmt.Fprintln(stderr, "usage: soloapi video get <id>")
			return 1
		}
		code, body, err := doRequest(client, http.MethodGet, baseURL+"/v1/videos/"+rest[0], apiKey, nil)
		return printResponseOrErr("video get", code, body, err, stdout, stderr)
	case "delete":
		if len(rest) == 0 {
			fmt.Fprintln(stderr, "usage: soloapi video delete <id>")
			return 1
		}
		code, body, err := doRequest(client, http.MethodDelete, baseURL+"/v1/videos/"+rest[0], apiKey, nil)
		return printResponseOrErr("video delete", code, body, err, stdout, stderr)
	case "content":
		fs := flag.NewFlagSet("video content", flag.ContinueOnError)
		fs.SetOutput(stderr)
		outPath := fs.String("out", "", "optional output video path")
		if err := fs.Parse(rest); err != nil {
			return 1
		}
		if fs.NArg() == 0 {
			fmt.Fprintln(stderr, "usage: soloapi video content [--out out.mp4] <id>")
			return 1
		}
		code, body, err := doRequest(client, http.MethodGet, baseURL+"/v1/videos/"+fs.Arg(0)+"/content", apiKey, nil)
		if err != nil || code >= 300 {
			fmt.Fprintf(stderr, "video content failed (%d): %v %s\n", code, err, string(body))
			return 1
		}
		if *outPath != "" {
			if err := os.WriteFile(*outPath, body, 0o600); err != nil {
				fmt.Fprintf(stderr, "write video failed: %v\n", err)
				return 1
			}
			fmt.Fprintf(stdout, "saved %d bytes to %s\n", len(body), *outPath)
			return 0
		}
		fmt.Fprintf(stdout, "received %d video bytes\n", len(body))
		return 0
	default:
		fmt.Fprintf(stderr, "unknown video subcommand: %s\n", sub)
		return 1
	}
}

func runAuth(client *http.Client, baseURL, token string, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: soloapi auth <login|me|keys> [flags]")
		return 1
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "login":
		fs := flag.NewFlagSet("auth login", flag.ContinueOnError)
		fs.SetOutput(stderr)
		email := fs.String("email", "", "user email")
		password := fs.String("password", "", "user password")
		if err := fs.Parse(rest); err != nil {
			return 1
		}
		if *email == "" || *password == "" {
			fmt.Fprintln(stderr, "usage: soloapi auth login --email <email> --password <password>")
			return 1
		}
		payload, _ := json.Marshal(map[string]any{"email": *email, "password": *password})
		code, body, err := doRequest(client, http.MethodPost, baseURL+"/api/v1/auth/login", "", payload)
		return printResponseOrErr("auth login", code, body, err, stdout, stderr)
	case "me":
		if !requireEnv(token, "SOLOAPI_TOKEN", stderr) {
			return 1
		}
		code, body, err := doRequest(client, http.MethodGet, baseURL+"/api/v1/auth/me", token, nil)
		return printResponseOrErr("auth me", code, body, err, stdout, stderr)
	case "keys":
		if !requireEnv(token, "SOLOAPI_TOKEN", stderr) {
			return 1
		}
		return runAuthKeys(client, baseURL, token, rest, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown auth subcommand: %s\n", sub)
		return 1
	}
}

func runAuthKeys(client *http.Client, baseURL, token string, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: soloapi auth keys <list|create|rotate|revoke> [flags]")
		return 1
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "list":
		code, body, err := doRequest(client, http.MethodGet, baseURL+"/api/v1/api-keys", token, nil)
		return printResponseOrErr("auth keys list", code, body, err, stdout, stderr)
	case "create":
		fs := flag.NewFlagSet("auth keys create", flag.ContinueOnError)
		fs.SetOutput(stderr)
		name := fs.String("name", "cli-key", "API key name")
		allowedModels := fs.String("allowed-models", "", "comma-separated model allowlist")
		rpm := fs.Int("rpm", 0, "optional RPM limit")
		if err := fs.Parse(rest); err != nil {
			return 1
		}
		reqMap := map[string]any{"name": *name}
		if strings.TrimSpace(*allowedModels) != "" {
			parts := strings.Split(*allowedModels, ",")
			for i := range parts {
				parts[i] = strings.TrimSpace(parts[i])
			}
			reqMap["allowed_models"] = parts
		}
		if *rpm > 0 {
			reqMap["rpm_limit"] = *rpm
		}
		payload, _ := json.Marshal(reqMap)
		code, body, err := doRequest(client, http.MethodPost, baseURL+"/api/v1/api-keys", token, payload)
		return printResponseOrErr("auth keys create", code, body, err, stdout, stderr)
	case "rotate":
		if len(rest) == 0 {
			fmt.Fprintln(stderr, "usage: soloapi auth keys rotate <keyId>")
			return 1
		}
		code, body, err := doRequest(client, http.MethodPost, baseURL+"/api/v1/api-keys/"+rest[0]+"/rotate", token, nil)
		return printResponseOrErr("auth keys rotate", code, body, err, stdout, stderr)
	case "revoke":
		if len(rest) == 0 {
			fmt.Fprintln(stderr, "usage: soloapi auth keys revoke <keyId>")
			return 1
		}
		code, body, err := doRequest(client, http.MethodDelete, baseURL+"/api/v1/api-keys/"+rest[0], token, nil)
		return printResponseOrErr("auth keys revoke", code, body, err, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown auth keys subcommand: %s\n", sub)
		return 1
	}
}

func runProduct(client *http.Client, baseURL, token string, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: soloapi product <list|create|rotate-token|runtime-config> [flags]")
		return 1
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "list":
		if !requireEnv(token, "SOLOAPI_TOKEN", stderr) {
			return 1
		}
		fs := flag.NewFlagSet("product list", flag.ContinueOnError)
		fs.SetOutput(stderr)
		wsID := fs.String("workspace", "", "workspace ID")
		if err := fs.Parse(rest); err != nil {
			return 1
		}
		if *wsID == "" {
			fmt.Fprintln(stderr, "usage: soloapi product list --workspace <workspaceId>")
			return 1
		}
		code, body, err := doRequest(client, http.MethodGet, baseURL+"/api/v1/workspaces/"+*wsID+"/apps", token, nil)
		return printResponseOrErr("product list", code, body, err, stdout, stderr)
	case "create":
		if !requireEnv(token, "SOLOAPI_TOKEN", stderr) {
			return 1
		}
		fs := flag.NewFlagSet("product create", flag.ContinueOnError)
		fs.SetOutput(stderr)
		wsID := fs.String("workspace", "", "workspace ID")
		slug := fs.String("slug", "", "app slug")
		name := fs.String("name", "", "app name")
		if err := fs.Parse(rest); err != nil {
			return 1
		}
		if *wsID == "" || *slug == "" || *name == "" {
			fmt.Fprintln(stderr, "usage: soloapi product create --workspace <wsId> --slug <slug> --name <name>")
			return 1
		}
		payload, _ := json.Marshal(map[string]any{"slug": *slug, "name": *name})
		code, body, err := doRequest(client, http.MethodPost, baseURL+"/api/v1/workspaces/"+*wsID+"/apps", token, payload)
		return printResponseOrErr("product create", code, body, err, stdout, stderr)
	case "rotate-token":
		if !requireEnv(token, "SOLOAPI_TOKEN", stderr) {
			return 1
		}
		fs := flag.NewFlagSet("product rotate-token", flag.ContinueOnError)
		fs.SetOutput(stderr)
		wsID := fs.String("workspace", "", "workspace ID")
		appID := fs.String("app", "", "app ID")
		if err := fs.Parse(rest); err != nil {
			return 1
		}
		if *wsID == "" || *appID == "" {
			fmt.Fprintln(stderr, "usage: soloapi product rotate-token --workspace <wsId> --app <appId>")
			return 1
		}
		code, body, err := doRequest(client, http.MethodPost, baseURL+"/api/v1/workspaces/"+*wsID+"/apps/"+*appID+"/rotate-runtime-token", token, nil)
		return printResponseOrErr("product rotate-token", code, body, err, stdout, stderr)
	case "runtime-config":
		fs := flag.NewFlagSet("product runtime-config", flag.ContinueOnError)
		fs.SetOutput(stderr)
		appID := fs.String("app", "", "app ID")
		rtToken := fs.String("runtime-token", strings.TrimSpace(os.Getenv("SOLOAPI_RUNTIME_TOKEN")), "runtime token")
		if err := fs.Parse(rest); err != nil {
			return 1
		}
		if *appID == "" || *rtToken == "" {
			fmt.Fprintln(stderr, "usage: soloapi product runtime-config --app <appId> --runtime-token <token>")
			return 1
		}
		code, body, err := doRequestWithHeaders(client, http.MethodGet, baseURL+"/api/v1/app-runtime/config", *rtToken, map[string]string{
			"X-SoloAPI-App-Id": *appID,
		}, nil)
		return printResponseOrErr("product runtime-config", code, body, err, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown product subcommand: %s\n", sub)
		return 1
	}
}

var opsEndpointMap = map[string]string{
	"overview":      "/api/v1/analytics/overview",
	"wallet":        "/api/v1/billing/wallet",
	"logs":          "/api/v1/request-logs",
	"providers":     "/api/v1/providers",
	"capabilities":  "/api/v1/capabilities",
	"workspaces":    "/api/v1/workspaces",
	"users":         "/api/v1/users",
	"orders":        "/api/v1/payment/orders",
	"packages":      "/api/v1/payment/packages?include_archived=true",
	"plans":         "/api/v1/payment/plans?include_archived=true",
	"subscriptions": "/api/v1/payment/subscriptions?scope=workspace",
}

func runOps(client *http.Client, baseURL, token string, args []string, stdout, stderr io.Writer) int {
	if !requireEnv(token, "SOLOAPI_TOKEN", stderr) {
		return 1
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: soloapi ops <overview|wallet|logs|providers|capabilities|workspaces|users|orders|packages|plans|subscriptions>")
		return 1
	}
	path, ok := opsEndpointMap[args[0]]
	if !ok {
		fmt.Fprintf(stderr, "unknown ops subcommand: %s\n", args[0])
		return 1
	}
	code, body, err := doRequest(client, http.MethodGet, baseURL+path, token, nil)
	return printResponseOrErr("ops "+args[0], code, body, err, stdout, stderr)
}

func requireEnv(val, name string, stderr io.Writer) bool {
	if strings.TrimSpace(val) == "" {
		fmt.Fprintf(stderr, "%s is required\n", name)
		return false
	}
	return true
}

func printResponseOrErr(label string, code int, body []byte, err error, stdout, stderr io.Writer) int {
	if err != nil || code >= 300 {
		fmt.Fprintf(stderr, "%s failed (%d): %v %s\n", label, code, err, string(body))
		return 1
	}
	fmt.Fprintln(stdout, strings.TrimSpace(string(body)))
	return 0
}

func doRequest(client *http.Client, method, url, bearer string, body []byte) (int, []byte, error) {
	return doRequestWithHeaders(client, method, url, bearer, nil, body)
}

func doRequestWithHeaders(client *http.Client, method, url, bearer string, extraHeaders map[string]string, body []byte) (int, []byte, error) {
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, bodyReader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	return resp.StatusCode, out, err
}

func doMultipartRequest(client *http.Client, targetURL, bearer string, fields map[string]string, fileField, filePath string) (int, []byte, error) {
	fileBytes, err := os.ReadFile(filePath)
	if err != nil {
		return 0, nil, err
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			return 0, nil, err
		}
	}
	fw, err := mw.CreateFormFile(fileField, filepath.Base(filePath))
	if err != nil {
		return 0, nil, err
	}
	if _, err := fw.Write(fileBytes); err != nil {
		return 0, nil, err
	}
	if err := mw.Close(); err != nil {
		return 0, nil, err
	}

	req, err := http.NewRequest(http.MethodPost, targetURL, &buf)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	return resp.StatusCode, out, err
}

func envOr(k, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return fallback
}

func printHelp(w io.Writer) {
	fmt.Fprintln(w, `soloapi CLI

Environment:
  SOLOAPI_URL           Base URL (default: http://127.0.0.1:8080)
  SOLOAPI_API_KEY       Gateway API key (sk-solo-...)
  SOLOAPI_TOKEN         User/admin session bearer token
  SOLOAPI_RUNTIME_TOKEN App runtime token (rt-solo-...)

Commands:
  doctor            Check server health, setup status, and gateway probe
  models            List available models (including solo-auto)
  chat | text       Send chat completion [--model solo-auto] [--stream] <prompt>
  invoke            Invoke capability [--kind tool|mcp|agent] <slug> [--data '{}']
  image             Image operations <generate|edit>
  audio             Audio operations <speech|transcribe>
  video             Video jobs <create|list|get|delete|content>
  auth              Auth & API key operations <login|me|keys>
  product | app     App & runtime operations <list|create|rotate-token|runtime-config>
  ops               Query platform ops <overview|wallet|logs|providers|capabilities|workspaces|users|orders|packages|plans|subscriptions>`)
}
