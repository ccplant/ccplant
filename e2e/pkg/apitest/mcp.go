package apitest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// CallTool accepts both stateless JSON and streamable HTTP event frames.
// Never include the response body or tool arguments in diagnostics.
func (c *Client) CallTool(ctx context.Context, name string, args any, out any, denied bool) error {
	payload, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/mcp", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("invalid MCP request")
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	c.applyAuthentication(req)
	res, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("MCP transport failure")
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("MCP HTTP %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("MCP read failure")
	}
	var rpc struct {
		ID     int `json:"id"`
		Result *struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			Output json.RawMessage `json:"structuredContent"`
		} `json:"result"`
	}
	if !json.Valid(data) {
		for _, line := range bytes.Split(data, []byte("\n")) {
			if value, ok := bytes.CutPrefix(line, []byte("data:")); ok && json.Valid(value) {
				data = value
			}
		}
	}
	if json.Unmarshal(data, &rpc) != nil || rpc.ID != 1 || rpc.Result == nil {
		return fmt.Errorf("missing MCP result")
	}
	result := rpc.Result
	if denied {
		if !result.IsError || len(result.Content) != 1 || result.Content[0].Text != "session access denied" || len(result.Output) != 0 {
			return fmt.Errorf("expected session authorization denial")
		}
		return nil
	}
	if result.IsError {
		return fmt.Errorf("unexpected MCP tool failure")
	}
	if out != nil && json.Unmarshal(result.Output, out) != nil {
		return fmt.Errorf("invalid MCP structured result")
	}
	return nil
}
