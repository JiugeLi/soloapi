package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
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
	case "chat":
		return runChat(client, baseURL, apiKey, rest, stdout, stderr)
	case "invoke":
		return runInvoke(client, baseURL, apiKey, rest, stdout, stderr)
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
	if apiKey == "" {
		fmt.Fprintln(stderr, "SOLOAPI_API_KEY is required")
		return 1
	}
	code, body, err := doRequest(client, http.MethodGet, baseURL+"/v1/models", apiKey, nil)
	if err != nil || code >= 300 {
		fmt.Fprintf(stderr, "models failed (%d): %v %s\n", code, err, string(body))
		return 1
	}
	fmt.Fprintln(stdout, strings.TrimSpace(string(body)))
	return 0
}

func runChat(client *http.Client, baseURL, apiKey string, args []string, stdout, stderr io.Writer) int {
	if apiKey == "" {
		fmt.Fprintln(stderr, "SOLOAPI_API_KEY is required")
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
		fmt.Fprintln(stderr, "usage: soloapi chat [--model solo-auto] [--stream] <prompt>")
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
		for scanner.Scan() {
			line := scanner.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			data := strings.TrimSpace(line[6:])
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
	if apiKey == "" {
		fmt.Fprintln(stderr, "SOLOAPI_API_KEY is required")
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
	if err != nil || code >= 300 {
		fmt.Fprintf(stderr, "invoke failed (%d): %v %s\n", code, err, string(body))
		return 1
	}
	fmt.Fprintln(stdout, strings.TrimSpace(string(body)))
	return 0
}

func runOps(client *http.Client, baseURL, token string, args []string, stdout, stderr io.Writer) int {
	if token == "" {
		fmt.Fprintln(stderr, "SOLOAPI_TOKEN is required")
		return 1
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: soloapi ops <overview|wallet|logs>")
		return 1
	}
	var path string
	switch args[0] {
	case "overview":
		path = "/api/v1/analytics/overview"
	case "wallet":
		path = "/api/v1/billing/wallet"
	case "logs":
		path = "/api/v1/request-logs"
	default:
		fmt.Fprintf(stderr, "unknown ops subcommand: %s\n", args[0])
		return 1
	}
	code, body, err := doRequest(client, http.MethodGet, baseURL+path, token, nil)
	if err != nil || code >= 300 {
		fmt.Fprintf(stderr, "ops %s failed (%d): %v %s\n", args[0], code, err, string(body))
		return 1
	}
	fmt.Fprintln(stdout, strings.TrimSpace(string(body)))
	return 0
}

func doRequest(client *http.Client, method, url, bearer string, body []byte) (int, []byte, error) {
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
  SOLOAPI_URL       Base URL (default: http://127.0.0.1:8080)
  SOLOAPI_API_KEY   Gateway API key (sk-solo-...)
  SOLOAPI_TOKEN     User/admin session bearer token

Commands:
  doctor            Check server health, setup status, and gateway probe
  models            List available models (including solo-auto)
  chat              Send chat completion [--model solo-auto] [--stream] <prompt>
  invoke            Invoke capability [--kind tool|mcp|agent] <slug> [--data '{}']
  ops               Query platform ops <overview|wallet|logs>`)
}
