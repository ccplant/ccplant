//go:build e2e

package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

const (
	remoteMCPClientIDHeader     = "CF-Access-Client-Id"
	remoteMCPClientSecretHeader = "CF-Access-Client-Secret"
)

func TestRemoteMCPServiceTokenAccess(t *testing.T) {
	endpoint := strings.TrimSpace(os.Getenv("E2E_PARAM_REMOTE_MCP_URL"))
	clientID := strings.TrimSpace(os.Getenv("E2E_REMOTE_MCP_CLIENT_ID"))
	clientSecret := strings.TrimSpace(os.Getenv("E2E_REMOTE_MCP_CLIENT_SECRET"))
	expectedTool := strings.TrimSpace(os.Getenv("E2E_PARAM_REMOTE_MCP_EXPECT_TOOL"))
	dialAddress := strings.TrimSpace(os.Getenv("E2E_PARAM_REMOTE_MCP_DIAL_ADDRESS"))
	if endpoint == "" || clientID == "" || clientSecret == "" {
		t.Fatal("E2E_PARAM_REMOTE_MCP_URL, E2E_REMOTE_MCP_CLIENT_ID, and E2E_REMOTE_MCP_CLIENT_SECRET are required")
	}
	if expectedTool == "" {
		expectedTool = "k8s_kubectl_get"
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	if dialAddress != "" {
		transport.Proxy = nil
		dialer := &net.Dialer{Timeout: 10 * time.Second}
		transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, dialAddress)
		}
	}
	client := &http.Client{Timeout: 20 * time.Second, Transport: transport}
	initialize := json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"ccplant-e2e","version":"1"}}}`)

	unauthenticated := postRemoteMCP(t, client, endpoint, initialize, "", "", "")
	defer unauthenticated.Body.Close()
	if unauthenticated.StatusCode != http.StatusUnauthorized && unauthenticated.StatusCode != http.StatusForbidden {
		body, _ := io.ReadAll(io.LimitReader(unauthenticated.Body, 4096))
		t.Fatalf("unauthenticated status=%d, want 401 or 403; body=%q", unauthenticated.StatusCode, string(body))
	}

	authenticated := postRemoteMCP(t, client, endpoint, initialize, clientID, clientSecret, "")
	initializeBody := readRemoteMCPJSON(t, authenticated)
	var initializeResponse struct {
		Result struct {
			ServerInfo struct {
				Name string `json:"name"`
			} `json:"serverInfo"`
		} `json:"result"`
		Error any `json:"error"`
	}
	if err := json.Unmarshal(initializeBody, &initializeResponse); err != nil {
		t.Fatalf("decode initialize response: %v; body=%q", err, string(initializeBody))
	}
	if initializeResponse.Error != nil || initializeResponse.Result.ServerInfo.Name == "" {
		t.Fatalf("unexpected initialize response: %s", initializeBody)
	}
	sessionID := authenticated.Header.Get("Mcp-Session-Id")

	toolsRequest := json.RawMessage(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	toolsResponse := postRemoteMCP(t, client, endpoint, toolsRequest, clientID, clientSecret, sessionID)
	toolsBody := readRemoteMCPJSON(t, toolsResponse)
	var listed struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
		Error any `json:"error"`
	}
	if err := json.Unmarshal(toolsBody, &listed); err != nil {
		t.Fatalf("decode tools/list response: %v; body=%q", err, string(toolsBody))
	}
	if listed.Error != nil {
		t.Fatalf("tools/list returned an error: %s", toolsBody)
	}
	for _, tool := range listed.Result.Tools {
		if tool.Name == expectedTool {
			return
		}
	}
	t.Fatalf("expected tool %q was not listed", expectedTool)
}

func postRemoteMCP(t *testing.T, client *http.Client, endpoint string, payload []byte, clientID, clientSecret, sessionID string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if clientID != "" {
		req.Header.Set(remoteMCPClientIDHeader, clientID)
		req.Header.Set(remoteMCPClientSecretHeader, clientSecret)
	}
	if sessionID != "" {
		req.Header.Set("Mcp-Session-Id", sessionID)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST remote MCP: %v", err)
	}
	return resp
}

func readRemoteMCPJSON(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("remote MCP status=%d; body=%q", resp.StatusCode, string(body))
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		return trimmed
	}
	scanner := bufio.NewScanner(bytes.NewReader(body))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "data:") {
			return bytes.TrimSpace([]byte(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	t.Fatalf("remote MCP returned neither JSON nor SSE data: %s", fmt.Sprintf("%q", body))
	return nil
}
