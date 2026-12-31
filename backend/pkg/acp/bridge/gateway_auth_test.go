package bridge

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
	"golang.org/x/crypto/nacl/box"
)

func TestGatewayAuthRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	clientPipe, agentPipe := net.Pipe()
	defer func() { _ = clientPipe.Close() }()
	defer func() { _ = agentPipe.Close() }()
	require.NoError(t, agentPipe.SetDeadline(time.Now().Add(5*time.Second)))
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)

	client := acp.NewClientWithAgentProfile(clientPipe, clientPipe, true, acp.AgentProfileClaude)
	listenerDone := make(chan struct{})
	go func() {
		defer close(listenerDone)
		_ = client.Listen(ctx)
	}()
	defer func() {
		_ = agentPipe.Close()
		<-listenerDone
	}()

	decoder, encoder := json.NewDecoder(agentPipe), json.NewEncoder(agentPipe)
	read := func() map[string]json.RawMessage {
		t.Helper()
		var msg map[string]json.RawMessage
		require.NoError(t, decoder.Decode(&msg))
		return msg
	}
	reply := func(msg map[string]json.RawMessage, key, value string) {
		t.Helper()
		require.NoError(t, encoder.Encode(map[string]json.RawMessage{
			"jsonrpc": json.RawMessage(`"2.0"`), "id": msg["id"], key: json.RawMessage(value),
		}))
	}
	initialized := make(chan error, 1)
	go func() { initialized <- client.Initialize(ctx) }()
	initialize := read()
	require.JSONEq(t, `"initialize"`, string(initialize["method"]))
	require.Contains(t, string(initialize["params"]), `"auth":{"_meta":{"gateway":true}}`)
	reply(initialize, "result", `{"protocolVersion":1,"authMethods":[{"id":"gateway","name":"Custom model gateway","_meta":{"gateway":{"protocol":"anthropic"}}}]}`)
	require.NoError(t, <-initialized)

	b := New(client, "current", false, "", true)
	server := NewServer(b, false)
	const secret = "gateway-test-secret"
	post := func(method, session, challenge string, valid bool) gatewayChallenge {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "_ccplant/gateway_auth/" + method,
			"params": map[string]any{"sessionId": session, "challengeId": challenge, "methodId": "gateway",
				"gateway": map[string]any{"baseUrl": "https://gateway.example.test", "headers": map[string]string{"Authorization": secret}}},
		})
		require.NoError(t, err)
		contentType := "application/json"
		if method == "complete" {
			body, err = box.SealAnonymous(nil, body, server.gatewayPublic(), rand.Reader)
			require.NoError(t, err)
			contentType = "application/octet-stream"
		}
		req := httptest.NewRequest(http.MethodPost, acp.GatewayAuthBridgePath, bytes.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		server.echo.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		require.NotContains(t, rec.Body.String(), secret)
		var response struct {
			Result gatewayChallenge
			Error  *rpcError
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
		if valid {
			require.Nil(t, response.Error)
		} else {
			require.NotNil(t, response.Error)
		}
		return response.Result
	}
	post("start", "foreign", "", false)
	pending := post("start", "current", "", true)
	require.Equal(t, "pending", pending.Status)
	require.Equal(t, pending.ID, post("status", "current", "", true).ID)
	require.Equal(t, pending.ID, post("start", "current", "", true).ID)
	require.Equal(t, "cancelled", post("cancel", "current", pending.ID, true).Status)
	post("complete", "current", pending.ID, false)

	pending = post("start", "current", "", true)
	b.gatewayMu.Lock()
	b.gateway.ExpiresAt = time.Now().Add(-time.Second)
	b.gatewayMu.Unlock()
	post("complete", "current", pending.ID, false)
	require.Equal(t, "expired", post("status", "current", pending.ID, true).Status)

	pending = post("start", "current", "", true)
	require.Equal(t, "submitting", post("complete", "current", pending.ID, true).Status)
	result, err := b.Rewind(ctx, "cursor")
	require.NoError(t, err)
	require.Equal(t, acp.RewindResult{Reason: "busy"}, result)
	post("complete", "current", pending.ID, false)
	authenticate := read()
	require.JSONEq(t, `"authenticate"`, string(authenticate["method"]))
	require.JSONEq(t, `{"methodId":"gateway","_meta":{"gateway":{"baseUrl":"https://gateway.example.test","headers":{"Authorization":"gateway-test-secret"}}}}`, string(authenticate["params"]))
	reply(authenticate, "error", `{"code":-32603,"message":"gateway-test-secret"}`)
	for post("status", "current", pending.ID, true).Status == "submitting" {
		require.NoError(t, ctx.Err())
		time.Sleep(time.Millisecond)
	}
	require.Equal(t, "failed", post("status", "current", pending.ID, true).Status)
	require.NoError(t, agentPipe.Close())
	<-listenerDone
	require.False(t, strings.Contains(logs.String(), secret), "logs contain gateway credentials")
}
