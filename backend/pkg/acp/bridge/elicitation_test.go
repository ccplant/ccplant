package bridge

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
)

func TestElicitationRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	clientPipe, agentPipe := net.Pipe()
	defer func() { _ = clientPipe.Close() }()
	defer func() { _ = agentPipe.Close() }()
	if err := agentPipe.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	client := acp.NewClientWithAgentProfile(clientPipe, clientPipe, false, acp.AgentProfileClaude)
	go func() { _ = client.Listen(ctx) }()
	decoder, encoder := json.NewDecoder(agentPipe), json.NewEncoder(agentPipe)
	send := func(value string) {
		t.Helper()
		if err := encoder.Encode(json.RawMessage(value)); err != nil {
			t.Fatal(err)
		}
	}
	read := func() map[string]json.RawMessage {
		t.Helper()
		var msg map[string]json.RawMessage
		if err := decoder.Decode(&msg); err != nil {
			t.Fatal(err)
		}
		return msg
	}

	sessionReady := make(chan error, 1)
	workspace := t.TempDir()
	go func() { sessionReady <- client.NewSession(ctx, workspace, nil) }()
	newSession := read()
	send(`{"jsonrpc":"2.0","id":` + string(newSession["id"]) + `,"result":{"sessionId":"current"}}`)
	if err := <-sessionReady; err != nil {
		t.Fatal(err)
	}
	b := New(client, "current", false, "", true)
	go b.Run(ctx)
	_, snapshots, _, _, _, cancelSSE := b.SubscribeFrom(SubscribeFromCurrent)
	defer cancelSSE()
	snapshot := func(status string) []elicitationView {
		t.Helper()
		select {
		case views := <-snapshots:
			if status == "" && len(views) == 0 {
				return views
			}
			if len(views) != 1 || views[0].Status != status {
				t.Fatalf("snapshot = %+v, want status %q", views, status)
			}
			return views
		case <-ctx.Done():
			t.Fatal("timed out waiting for elicitation state")
			return nil
		}
	}
	snapshot("")

	post := func(server *Server, id string, result string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/rpc",
			strings.NewReader(`{"jsonrpc":"2.0","id":"`+id+`","result":`+result+`}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		server.echo.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("POST /rpc = %d, want %d: %s", rec.Code, want, rec.Body)
		}
	}
	server := NewServer(b, false)
	other := NewServer(New(nil, "other", false, "", false), false)
	send(`{"jsonrpc":"2.0","id":101,"method":"elicitation/create","params":{"sessionId":"other","mode":"url","message":"Continue","elicitationId":"login","url":"https://example.test/auth"}}`)
	if reply := read(); reply["error"] == nil {
		t.Fatalf("accepted a request for another agent session: %s", reply["result"])
	}
	send(`{"jsonrpc":"2.0","id":102,"method":"elicitation/create","params":{"sessionId":"current","mode":"url","message":"Continue","elicitationId":"login","url":"file:///tmp/credentials"}}`)
	if reply := read(); reply["error"] == nil {
		t.Fatalf("accepted a non-HTTPS URL: %s", reply["result"])
	}
	send(`{"jsonrpc":"2.0","id":103,"method":"elicitation/create","params":{"sessionId":"current","mode":"form","message":"Choose","requestedSchema":{"type":"object","properties":{"targets":{"type":"array","items":{"enum":["local","staging"]}},"note":{"type":"string"}},"required":["targets","note"]}}}`)
	formID := snapshot("pending")[0].ID
	post(other, formID, `{"action":"cancel"}`, http.StatusBadRequest)
	post(server, formID, `{"action":"accept","content":{"targets":["unknown"],"note":"free input"}}`, http.StatusBadRequest)
	post(server, formID, `{"action":"accept","content":{"targets":["local","staging"],"note":"free input"}}`, http.StatusOK)
	if reply := read(); string(reply["id"]) != "103" || !strings.Contains(string(reply["result"]), `"free input"`) {
		t.Fatalf("unexpected agent response: %s", reply["result"])
	}
	snapshot("")
	post(server, formID, `{"action":"cancel"}`, http.StatusBadRequest)

	send(`{"jsonrpc":"2.0","id":104,"method":"elicitation/create","params":{"sessionId":"current","mode":"url","message":"Continue","elicitationId":"login","url":"https://example.test/auth"}}`)
	urlID := snapshot("pending")[0].ID
	post(server, urlID, `{"action":"accept"}`, http.StatusOK)
	if reply := read(); string(reply["id"]) != "104" || string(reply["result"]) != `{"action":"accept"}` {
		t.Fatalf("unexpected agent response: %s", reply["result"])
	}
	snapshot("waiting")
	send(`{"jsonrpc":"2.0","method":"elicitation/complete","params":{"elicitationId":"unknown"}}`)
	send(`{"jsonrpc":"2.0","method":"elicitation/complete","params":{"elicitationId":"login"}}`)
	if view := snapshot("completed")[0]; view.URL != "" {
		t.Fatalf("completed request retained its URL")
	}
	if len(b.Messages()) != 0 {
		t.Fatal("elicitation state leaked into transcript history")
	}
}
