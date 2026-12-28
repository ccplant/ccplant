//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestSessionMCPPermissions(t *testing.T) {
	pool := os.Getenv("E2E_PARAM_POOL")
	if pool == "" || os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Fatal("dedicated live pool required")
	}
	owner := client(t)
	call := func(c *apitest.Client, tool string, input, out any, deny bool) {
		t.Helper()
		if err := c.CallTool(t.Context(), tool, input, out, deny); err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
	}
	generic, _ := userFileToken(t, owner, "", "session:create", "session:read", "session:update", "session:delete")
	starter, _ := userFileToken(t, owner, "", "session:start", "session_pool:use", "session_profile:read", "credentials:use")
	tag := apitest.UniqueName()
	filter := map[string]any{"tags": map[string]string{"e2e_run": tag}}
	input := map[string]any{"tags": filter["tags"], "params": map[string]string{"pool": pool, "agent_type": "pi", "session_ttl": "10m"}}
	call(generic, "list_sessions", filter, nil, true)
	call(generic, "create_session", input, nil, true)
	var started searchSession
	call(starter, "create_session", input, &started, false)
	id := started.SessionID
	if id == "" {
		t.Fatal("missing MCP session id")
	}
	path := "/sessions/" + url.PathEscape(id)
	t.Cleanup(func() { deleteAndWaitForNoRunnerOwner(t, owner, path, id, 2*time.Minute) })
	waitForSessionStatus(t, owner, tag, id, 4*time.Minute, "active", "running", "stable")
	target := map[string]string{"session_id": id}
	reader, revoke := userFileToken(t, owner, "", "session:search", "session:status")
	other, _, _ := notificationFixture(t, owner, "session:status", "session:messages", "session:search", "session:send_message", "session:terminate")
	var list struct {
		Sessions []searchSession `json:"sessions"`
	}
	call(reader, "list_sessions", filter, &list, false)
	if len(list.Sessions) != 1 || list.Sessions[0].SessionID != id {
		t.Fatal("MCP search mismatch")
	}
	call(other, "list_sessions", filter, &list, false)
	if len(list.Sessions) != 0 {
		t.Fatal("MCP exposed personal session")
	}
	for _, actor := range []*apitest.Client{generic, other, reader} {
		if actor != reader {
			call(actor, "get_session_status", target, nil, true)
		}
		call(actor, "get_messages", target, nil, true)
		call(actor, "send_message", map[string]string{"session_id": id, "message": "test"}, nil, true)
		call(actor, "delete_session", target, nil, true)
	}
	var status struct {
		Status string `json:"status"`
	}
	call(reader, "get_session_status", target, &status, false)
	if status.Status == "" {
		t.Fatal("missing status")
	}
	messages, _ := userFileToken(t, owner, "", "session:messages")
	call(messages, "get_messages", target, nil, false)
	sender, _ := userFileToken(t, owner, "", "session:send_message")
	call(sender, "send_message", map[string]string{"session_id": id, "message": "Reply with OK only. Do not use tools."}, nil, false)
	request(t, owner, http.MethodDelete, revoke, nil, nil, http.StatusNoContent)
	request(t, reader, http.MethodPost, "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "get_session_status", "arguments": target}}, nil, http.StatusUnauthorized)
	terminator, _ := userFileToken(t, owner, "", "session:terminate")
	call(terminator, "delete_session", target, nil, false)
	call(owner, "get_session_status", target, nil, true)
}
