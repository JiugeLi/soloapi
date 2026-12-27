package capability

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

type rpcReply struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   json.RawMessage `json:"error"`
}

var errRPC = errors.New("invalid MCP response")

// Stop at the matching response, since SSE connections may stay open.
func readRPC(resp *http.Response, id int) (rpcReply, error) {
	defer resp.Body.Close()
	var reply rpcReply
	if resp.StatusCode/100 != 2 {
		return reply, errRPC
	}
	body := io.LimitReader(resp.Body, 16<<20)
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		scanner := bufio.NewScanner(body)
		scanner.Buffer(nil, 16<<20)
		var data []string
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data:") {
				data = append(data, strings.TrimPrefix(line, "data:"))
			}
			if line == "" && len(data) > 0 {
				var event rpcReply
				if json.Unmarshal([]byte(strings.Join(data, "\n")), &event) == nil && event.ID == id {
					reply = event
					break
				}
				data = nil
			}
		}
	} else if json.NewDecoder(body).Decode(&reply) != nil {
		return reply, errRPC
	}
	if reply.JSONRPC != "2.0" || reply.ID != id || len(reply.Result) == 0 || len(reply.Error) > 0 {
		return reply, errRPC
	}
	return reply, nil
}

type mcpSession struct {
	client                 *http.Client
	url, key, sid, version string
	tools                  bool
}

func openSession(resp *http.Response, client *http.Client, endpoint, key string) (*mcpSession, error) {
	reply, err := readRPC(resp, 1)
	if err != nil {
		return nil, err
	}
	var init struct {
		Version      string `json:"protocolVersion"`
		Capabilities struct {
			Tools *struct{} `json:"tools"`
		} `json:"capabilities"`
	}
	if json.Unmarshal(reply.Result, &init) != nil || init.Version == "" {
		return nil, errRPC
	}
	return &mcpSession{client, endpoint, key, resp.Header.Get("Mcp-Session-Id"), init.Version, init.Capabilities.Tools != nil}, nil
}

func (s *mcpSession) send(ctx context.Context, method string, id int, params any) (json.RawMessage, error) {
	verb := http.MethodPost
	msg := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
	if id != 0 {
		msg["id"] = id
	}
	body, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	if method == "" {
		verb = http.MethodDelete
		body = nil
	}
	req, err := http.NewRequestWithContext(ctx, verb, s.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if s.key != "" {
		req.Header.Set("Authorization", "Bearer "+s.key)
	}
	if s.sid != "" {
		req.Header.Set("Mcp-Session-Id", s.sid)
	}
	req.Header.Set("MCP-Protocol-Version", s.version)
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	if id == 0 {
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			return nil, errRPC
		}
		return nil, nil
	}
	reply, err := readRPC(resp, id)
	return reply.Result, err
}

func (s *mcpSession) close(ctx context.Context) {
	if s.sid != "" {
		_, _ = s.send(ctx, "", 0, nil)
	}
}

func (s *mcpSession) list(ctx context.Context) ([]string, error) {
	defer s.close(ctx)
	if !s.tools {
		return nil, nil
	}
	if _, err := s.send(ctx, "notifications/initialized", 0, map[string]any{}); err != nil {
		return nil, err
	}
	params := map[string]string{}
	var names []string
	for page := 0; page < 20; page++ {
		data, err := s.send(ctx, "tools/list", page+2, params)
		if err != nil {
			return names, err
		}
		var result struct {
			Tools      []struct{ Name string }
			NextCursor string
		}
		if json.Unmarshal(data, &result) != nil {
			return names, errRPC
		}
		for _, t := range result.Tools {
			if t.Name != "" {
				names = append(names, t.Name)
			}
		}
		if result.NextCursor == "" {
			return names, nil
		}
		params["cursor"] = result.NextCursor
	}
	return names, errRPC
}

func startMCP(ctx context.Context, client *http.Client, endpoint, key string) (*mcpSession, error) {
	req, err := probeRequest(ctx, "mcp", endpoint)
	if err != nil {
		return nil, err
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	return openSession(resp, client, endpoint, key)
}

// CallMCPTool uses a short-lived session and a catalog-selected tool name.
func CallMCPTool(ctx context.Context, client *http.Client, endpoint, key, name string, args []byte) (*http.Response, error) {
	session, err := startMCP(ctx, client, endpoint, key)
	if err != nil {
		return nil, err
	}
	defer session.close(ctx)
	if _, err = session.send(ctx, "notifications/initialized", 0, map[string]any{}); err != nil {
		return nil, err
	}
	data, err := session.send(ctx, "tools/call", 2, map[string]any{"name": name, "arguments": json.RawMessage(args)})
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(data))}, nil
}
