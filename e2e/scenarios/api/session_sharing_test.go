//go:build e2e

package api_test

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestSessionSharing(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real session")
	}
	pool := os.Getenv("E2E_PARAM_POOL")
	team, otherTeam := os.Getenv("E2E_PARAM_TEAM_ID"), os.Getenv("E2E_PARAM_OTHER_TEAM_ID")
	if pool == "" || team == "" || otherTeam == "" || team == otherTeam {
		t.Fatal("preview pool and two distinct team memberships are required")
	}

	owner := client(t)
	recipient := func(teamID string, permissions ...string) *apitest.Client {
		var created tokenStateCreateResponse
		request(t, owner, http.MethodPost, "/api-tokens", map[string]any{
			"name": apitest.UniqueName(), "scope": "team", "team_id": teamID,
			"permissions": permissions,
			"expires_at":  time.Now().Add(15 * time.Minute).UTC().Format(time.RFC3339),
		}, &created, http.StatusCreated)
		if created.Token.ID == "" || created.PlaintextToken == "" {
			t.Fatal("team token did not contain its ID and credential")
		}
		t.Cleanup(func() {
			request(t, owner, http.MethodDelete, "/api-tokens/"+created.Token.ID, nil, nil, http.StatusNoContent)
		})
		t.Setenv("E2E_AUTH_TYPE", "api-key")
		t.Setenv("E2E_AUTH_VALUE", created.PlaintextToken)
		return client(t)
	}
	member := recipient(team, "session_share:view", "session_share:prompt")
	outsider := recipient(otherTeam, "session_share:view", "session_share:prompt")
	legacy := recipient(team, "session:read", "session:update")
	viewer := recipient(team, "session_share:view")
	tag := apitest.UniqueName()
	var session struct {
		ID string `json:"session_id"`
	}
	request(t, owner, http.MethodPost, "/start", map[string]any{
		"scope":  "user",
		"tags":   map[string]string{"e2e_run": tag},
		"params": map[string]any{"pool": pool, "agent_type": "codex-acp", "session_ttl": "15m"},
	}, &session, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if session.ID == "" {
		t.Fatal("start response did not contain session ID")
	}
	runtime := "/" + session.ID
	path := "/sessions" + runtime
	t.Cleanup(func() {
		request(t, owner, http.MethodDelete, path+"/share", nil, nil, http.StatusNoContent, http.StatusNotFound)
		request(t, owner, http.MethodDelete, path, nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNotFound)
	})
	waitForSessionStatus(t, owner, tag, session.ID, 4*time.Minute, "active", "running")

	setShare := func(mode, teamID string) {
		t.Helper()
		var settings struct {
			Mode   string `json:"mode"`
			TeamID string `json:"team_id"`
			URL    string `json:"share_url"`
		}
		request(t, owner, http.MethodPost, path+"/share", map[string]string{"mode": mode, "team_id": teamID}, &settings, http.StatusOK)
		if settings.Mode != mode || settings.TeamID != teamID || settings.URL != path {
			t.Fatalf("unexpected sharing settings: %+v", settings)
		}
	}
	assertMode := func(c *apitest.Client, expected string) {
		t.Helper()
		var access struct {
			Mode string `json:"mode"`
		}
		request(t, c, http.MethodGet, path+"/access", nil, &access, http.StatusOK)
		if access.Mode != expected {
			t.Fatalf("access mode = %q, want %q", access.Mode, expected)
		}
	}

	assertMode(owner, "direct")
	request(t, member, http.MethodGet, path+"/access", nil, nil, http.StatusForbidden)
	setShare("read_only", team)
	assertMode(member, "read_only")
	request(t, legacy, http.MethodGet, path+"/access", nil, nil, http.StatusForbidden)
	request(t, legacy, http.MethodGet, runtime+"/messages", nil, nil, http.StatusForbidden)
	request(t, outsider, http.MethodGet, path+"/access", nil, nil, http.StatusForbidden)
	request(t, outsider, http.MethodGet, runtime+"/messages", nil, nil, http.StatusForbidden)
	request(t, member, http.MethodGet, runtime+"/messages", nil, nil, http.StatusOK)
	request(t, member, http.MethodPost, runtime+"/rpc", map[string]string{"method": "session/prompt"}, nil, http.StatusForbidden)
	request(t, member, http.MethodDelete, path+"/share", nil, nil, http.StatusForbidden)
	var retained struct {
		Mode   string `json:"mode"`
		TeamID string `json:"team_id"`
	}
	request(t, owner, http.MethodGet, path+"/share", nil, &retained, http.StatusOK)
	if retained.Mode != "read_only" || retained.TeamID != team {
		t.Fatal("denied revoke changed the share mode or recipient")
	}
	assertMode(member, "read_only")

	setShare("read_write", team)
	assertMode(member, "read_write")
	assertMode(viewer, "read_only")
	var bridge struct {
		ID string `json:"sessionId"`
	}
	request(t, member, http.MethodGet, runtime+"/session", nil, &bridge, http.StatusOK)
	if bridge.ID == "" {
		t.Fatal("ACP bridge session ID missing")
	}
	prompt := map[string]any{
		"jsonrpc": "2.0", "id": 42, "method": "session/prompt",
		"params": map[string]any{"sessionId": bridge.ID, "prompt": []map[string]string{{"type": "text", "text": "Reply with OK."}}},
	}
	request(t, viewer, http.MethodPost, runtime+"/rpc", prompt, nil, http.StatusForbidden)
	request(t, member, http.MethodPost, runtime+"/rpc", prompt, nil, http.StatusOK, http.StatusAccepted)
	request(t, outsider, http.MethodPost, runtime+"/rpc", prompt, nil, http.StatusForbidden)

	setShare("read_only", "")
	assertMode(outsider, "read_only")
	request(t, owner, http.MethodDelete, path+"/share", nil, nil, http.StatusNoContent)
	request(t, member, http.MethodGet, runtime+"/messages", nil, nil, http.StatusForbidden)
}
