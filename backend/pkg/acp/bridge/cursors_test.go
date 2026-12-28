package bridge

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
)

func TestCursorForkRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	clientPipe, agentPipe := net.Pipe()
	defer func() { _ = clientPipe.Close() }()
	defer func() { _ = agentPipe.Close() }()
	if err := agentPipe.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	client := acp.NewClientWithAgentProfile(clientPipe, clientPipe, false, acp.AgentProfileCodex)
	go func() { _ = client.Listen(ctx) }()
	decoder, encoder := json.NewDecoder(agentPipe), json.NewEncoder(agentPipe)
	read := func(method string) map[string]json.RawMessage {
		t.Helper()
		var msg map[string]json.RawMessage
		if err := decoder.Decode(&msg); err != nil {
			t.Fatal(err)
		}
		if string(msg["method"]) != `"`+method+`"` {
			t.Fatalf("unexpected adapter method %s, want %s", msg["method"], method)
		}
		return msg
	}
	send := func(value string) {
		t.Helper()
		if err := encoder.Encode(json.RawMessage(value)); err != nil {
			t.Fatal(err)
		}
	}
	update := func(owner, id, capabilities string) {
		t.Helper()
		send(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"` + owner +
			`","update":{"sessionUpdate":"cursor_update","cursorId":"` + id + `","capabilities":` + capabilities + `}}}`)
	}
	initialized := make(chan error, 1)
	go func() { initialized <- client.Initialize(ctx) }()
	initRequest := read("initialize")
	send(`{"jsonrpc":"2.0","id":` + string(initRequest["id"]) + `,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"sessionCapabilities":{"close":{}}},"authMethods":[]}}`)
	if err := <-initialized; err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	cursorFile := filepath.Join(workspace, "cursors.json")
	b := New(client, "source", false, "", false)
	b.cursorFile = cursorFile
	if err := b.persistCursors([]Cursor{{ID: "old"}, {ID: "saved", Fork: true}}); err != nil {
		t.Fatal(err)
	}
	if got := SavedCursor(cursorFile, "different"); got != "" {
		t.Fatalf("used cursor from another session: %q", got)
	}
	restored := make(chan error, 1)
	go func() {
		restored <- client.RestoreSession(ctx, "session/load", "source", workspace, nil, "", SavedCursor(cursorFile, "source"))
	}()
	load := read("session/load")
	var params acp.SessionLoadParams
	if err := json.Unmarshal(load["params"], &params); err != nil || params.CursorID != "saved" || params.SessionId != "source" {
		t.Fatalf("unexpected load params: %s (%v)", load["params"], err)
	}
	update("unrelated", "foreign", `{"fork":{}}`)
	update("source", "saved", `{"fork":{}}`)
	update("source", "revoked", `{"fork":{}}`)
	update("source", "revoked", `{}`)
	send(`{"jsonrpc":"2.0","id":` + string(load["id"]) + `,"result":{}}`)
	if err := <-restored; err != nil {
		t.Fatal(err)
	}
	if err := b.SetCursorFile(cursorFile); err != nil {
		t.Fatal(err)
	}
	go b.Run(ctx)
	<-b.Ready()

	server := NewServer(b, false)
	dir := filepath.Join(workspace, "forks")
	loadFork := func(_ context.Context, id, _ string) (*Bridge, error) {
		return New(acp.NewClientWithAgentProfile(strings.NewReader(""), io.Discard, false, acp.AgentProfileCodex), id, false, "", false), nil
	}
	server.EnableForks(dir, loadFork)
	post := func(owner, id string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/rpc", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"session/fork","params":{"sessionId":"`+owner+`","cursorId":"`+id+`"}}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		server.echo.ServeHTTP(rec, req)
		return rec
	}
	for _, pair := range [][2]string{{"other", "saved"}, {"source", "old"}, {"source", "foreign"}, {"source", "revoked"}} {
		if rec := post(pair[0], pair[1]); rec.Code != http.StatusBadRequest {
			t.Fatalf("fork %v returned %d: %s", pair, rec.Code, rec.Body)
		}
	}
	rejected := make(chan *httptest.ResponseRecorder, 1)
	go func() { rejected <- post("source", "saved") }()
	fork := read("session/fork")
	if err := json.Unmarshal(fork["params"], &params); err != nil || params.SessionId != "source" || params.CursorID != "saved" {
		t.Fatalf("unexpected fork params: %s (%v)", fork["params"], err)
	}
	send(`{"jsonrpc":"2.0","id":` + string(fork["id"]) + `,"error":{"code":-32602,"message":"stale"}}`)
	if rec := <-rejected; rec.Code != http.StatusBadRequest {
		t.Fatalf("stale fork returned %d: %s", rec.Code, rec.Body)
	}
	if rec := post("source", "saved"); rec.Code != http.StatusBadRequest {
		t.Fatalf("retried a revoked cursor: %s", rec.Body)
	}

	ch, _, _, _, _, unsubscribe := b.SubscribeFrom(SubscribeFromCurrent)
	defer unsubscribe()
	update("source", "fresh", `{"fork":{}}`)
	select {
	case <-ch:
	case <-ctx.Done():
		t.Fatal("cursor update not published")
	}
	forked := make(chan *httptest.ResponseRecorder, 1)
	go func() { forked <- post("source", "fresh") }()
	fork = read("session/fork")
	send(`{"jsonrpc":"2.0","id":` + string(fork["id"]) + `,"result":{"sessionId":"child"}}`)
	release := read("session/close")
	if string(release["params"]) != `{"sessionId":"child"}` {
		t.Fatalf("released wrong session: %s", release["params"])
	}
	send(`{"jsonrpc":"2.0","id":` + string(release["id"]) + `,"result":{}}`)
	rec := <-forked
	var response struct {
		Result struct {
			ForkID string `json:"forkId"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || rec.Code != http.StatusOK || response.Result.ForkID == "" {
		t.Fatalf("fork response = %d %s (%v)", rec.Code, rec.Body, err)
	}
	if client.SessionID() != "source" {
		t.Fatalf("fork replaced the source session: %s", client.SessionID())
	}
	restarted := NewServer(b, false)
	restarted.EnableForks(dir, loadFork)
	rec = httptest.NewRecorder()
	restarted.echo.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/session?acpFork="+response.Result.ForkID, nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"sessionId":"child"`) {
		t.Fatalf("fork did not reopen after restart: %d %s", rec.Code, rec.Body)
	}
}
