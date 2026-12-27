package capability

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

func probeRequest(ctx context.Context, protocol, endpoint string) (*http.Request, error) {
	if protocol != "mcp" {
		return http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	}
	const initBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"SoloAPI","version":"1"}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(initBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	return req, nil
}

// Stop at the initialize response; an SSE server can leave the stream open.
func mcpProbeVersion(resp *http.Response) string {
	type initializeResponse struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Result  struct {
			Version string `json:"protocolVersion"`
		} `json:"result"`
	}
	var result initializeResponse
	body := io.LimitReader(resp.Body, 2<<20)
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		scanner := bufio.NewScanner(body)
		scanner.Buffer(nil, 2<<20)
		var data []string
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data:") {
				data = append(data, strings.TrimPrefix(line, "data:"))
			}
			if line == "" && len(data) > 0 {
				var event initializeResponse
				if json.Unmarshal([]byte(strings.Join(data, "\n")), &event) == nil && event.ID == 1 {
					result = event
					break
				}
				data = nil
			}
		}
	} else if json.NewDecoder(body).Decode(&result) != nil {
		return ""
	}
	if result.JSONRPC != "2.0" || result.ID != 1 {
		return ""
	}
	return result.Result.Version
}
