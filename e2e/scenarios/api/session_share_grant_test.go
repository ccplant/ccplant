//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestSessionShareGrant(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real Kubernetes session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify a Kubernetes Session Manager pool")
	}

	c := client(t)
	tag := apitest.UniqueName()
	var created struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user",
		"tags":  map[string]string{"e2e_run": tag},
		"params": map[string]any{
			"pool":        pool,
			"agent_type":  envOrDefault("E2E_PARAM_AGENT_TYPE", "pi"),
			"session_ttl": "15m",
			"docker":      map[string]any{"enabled": false},
		},
	}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if created.SessionID == "" {
		t.Fatal("start response did not contain session_id")
	}
	path := "/sessions/" + url.PathEscape(created.SessionID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, path, nil, nil, http.StatusOK,
			http.StatusAccepted, http.StatusNotFound); err != nil {
			t.Errorf("delete lifecycle test session: %v", err)
		}
	})

	waitForSessionStatus(t, c, tag, created.SessionID, 4*time.Minute, "active", "running", "stable")
	var team struct {
		ID string `json:"team_id"`
	}
	request(t, c, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, http.StatusCreated)
	if team.ID == "" {
		t.Fatal("team missing")
	}
	cleanupAuthorizationResource(t, c, "/teams/"+url.PathEscape(team.ID))
	issue := func(teamID string, permissions ...string) (*apitest.Client, string) {
		t.Helper()
		body := map[string]any{"name": apitest.UniqueName(), "scope": "personal", "permissions": permissions, "expires_at": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339)}
		if teamID != "" {
			body["scope"] = "team"
			body["team_id"] = teamID
		}
		var token tokenStateCreateResponse
		request(t, c, http.MethodPost, "/api-tokens", body, &token, http.StatusCreated)
		if token.Token.ID == "" || token.PlaintextToken == "" {
			t.Fatal("token missing")
		}
		path := "/api-tokens/" + url.PathEscape(token.Token.ID)
		cleanupAuthorizationResource(t, c, path)
		return c.WithBearer(token.PlaintextToken), path
	}
	generic, _ := issue("", "session:read", "session:update")
	creator, _ := issue("", "session_share:create")
	owner, _ := issue("", "session_share:create", "session_share:update", "session_share:read", "session_share:revoke")
	member, memberKey := issue(team.ID, "session_share:view", "session_share:prompt", "session_share:read", "session_share:revoke")
	viewer, _ := issue(team.ID, "session_share:view")
	sharePath := path + "/share"
	accessPath := path + "/access"
	messages := "/" + url.PathEscape(created.SessionID) + "/messages"
	settings := map[string]string{"mode": "read_only", "team_id": team.ID}
	request(t, generic, http.MethodPost, sharePath, settings, nil, http.StatusForbidden)
	request(t, creator, http.MethodPost, sharePath, settings, nil, http.StatusOK)
	cleanupAuthorizationResource(t, c, sharePath)
	request(t, generic, http.MethodGet, sharePath, nil, nil, http.StatusForbidden)
	request(t, generic, http.MethodDelete, sharePath, nil, nil, http.StatusForbidden)
	request(t, member, http.MethodGet, sharePath, nil, nil, http.StatusForbidden, http.StatusNotFound)
	request(t, member, http.MethodDelete, sharePath, nil, nil, http.StatusForbidden, http.StatusNotFound)
	checkMode := func(actor *apitest.Client, endpoint, want string) {
		t.Helper()
		var result struct {
			Mode string `json:"mode"`
		}
		request(t, actor, http.MethodGet, endpoint, nil, &result, http.StatusOK)
		if result.Mode != want {
			t.Fatalf("mode=%q, want %q", result.Mode, want)
		}
	}
	checkMode(owner, sharePath, "read_only")
	checkMode(member, accessPath, "read_only")
	request(t, member, http.MethodGet, messages, nil, nil, http.StatusOK)
	request(t, member, http.MethodPost, "/"+url.PathEscape(created.SessionID)+"/message", map[string]string{"type": "user", "content": "denied"}, nil, http.StatusForbidden, http.StatusNotFound)
	settings["mode"] = "read_write"
	request(t, creator, http.MethodPost, sharePath, settings, nil, http.StatusForbidden)
	request(t, owner, http.MethodPost, sharePath, settings, nil, http.StatusOK)
	checkMode(member, accessPath, "read_write")
	checkMode(viewer, accessPath, "read_only")
	request(t, c, http.MethodDelete, memberKey, nil, nil, http.StatusNoContent)
	request(t, member, http.MethodGet, messages, nil, nil, http.StatusUnauthorized)
	request(t, owner, http.MethodDelete, sharePath, nil, nil, http.StatusNoContent)
	request(t, viewer, http.MethodGet, messages, nil, nil, http.StatusForbidden, http.StatusNotFound)
	request(t, owner, http.MethodGet, sharePath, nil, nil, http.StatusNotFound)
}
