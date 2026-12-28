//go:build e2e

package api_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

// TestWorkerPermissions uses only the normal Preview administrator. Neither
// administrator status nor a named token grants an internal service identity.
func TestWorkerPermissions(t *testing.T) {
	admin := client(t)
	var doc struct {
		Sections map[string]map[string]any `json:"sections"`
	}
	request(t, admin, http.MethodGet, "/admin/system-settings", nil, &doc, http.StatusOK)
	for section := range doc.Sections["workers"] {
		if section != "stock" && section != "schedule" {
			t.Fatal("unexpected worker configuration field")
		}
	}
	var token tokenStateCreateResponse
	request(t, admin, http.MethodPost, "/api-tokens", map[string]any{"name": apitest.UniqueName(), "scope": "personal", "permissions": []string{"session:read", "session:create"}, "expires_at": time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339)}, &token, http.StatusCreated)
	if token.Token.ID == "" || token.PlaintextToken == "" {
		t.Fatal("missing token")
	}
	cleanupAuthorizationResource(t, admin, "/api-tokens/"+url.PathEscape(token.Token.ID))
	for _, actor := range []*apitest.Client{admin, admin.WithBearer(token.PlaintextToken)} {
		for _, op := range []struct{ method, path string }{{"POST", ""}, {"POST", "/messages"}, {"POST", "/stop"}, {"DELETE", ""}} {
			request(t, actor, op.method, "/internal/worker/sessions/worker-boundary"+op.path, map[string]string{"scope": "team", "user_id": "fixture"}, nil, http.StatusUnauthorized)
		}
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
			request(t, actor, method, "/internal/worker/stock?service=worker", nil, nil, http.StatusUnauthorized)
		}
		for _, role := range []string{"worker", "slack-worker"} {
			base := "/internal/" + role
			request(t, actor, http.MethodGet, base+"/slackbots/fixture/credentials", nil, nil, http.StatusUnauthorized)
			request(t, actor, http.MethodPost, base+"/leases/fixture", map[string]string{"action": "release", "identity": "fixture"}, nil, http.StatusUnauthorized)
		}
	}
}

// The deployment job supplies its own short-lived test process with the
// dedicated Slack service credential. Never contend for a live election.
func checkWorkerLeases(t *testing.T, c *apitest.Client, token string) {
	t.Helper()
	endpoint, err := url.Parse(c.BaseURL)
	if err != nil {
		t.Fatal("invalid API endpoint")
	}
	host := endpoint.Hostname()
	namespace := "default"
	if env, ok := strings.CutPrefix(strings.TrimSuffix(host, ".fly.dev"), "ccplant-api-"); ok && strings.HasPrefix(env, "pr-") {
		namespace = "ccplant-fly-" + env
	}
	const path = "/internal/slack-worker/leases/"
	prefix := "agentapi:leader:" + namespace + ":"
	key := prefix + fmt.Sprintf("agentapi-slackbot-socket-qa-%d", time.Now().UnixNano())
	requestSlackWorker(t, c, token, http.MethodGet, "/internal/worker/stock", nil, nil, http.StatusUnauthorized)
	for _, op := range []struct{ method, path string }{{"POST", ""}, {"POST", "/messages"}, {"POST", "/stop"}, {"DELETE", ""}} {
		requestSlackWorker(t, c, token, op.method, "/internal/worker/sessions/worker-boundary"+op.path, nil, nil, http.StatusUnauthorized)
	}
	for _, invalid := range []string{"unrelated", prefix + "agentapi-schedule-worker", "agentapi:leader:other:agentapi-slackbot-socket-default"} {
		requestSlackWorker(t, c, token, http.MethodPost, path+invalid, map[string]any{"action": "release", "identity": "fixture"}, nil, http.StatusForbidden)
	}
	call := func(action, identity string, want bool) {
		t.Helper()
		var result struct {
			Acquired *bool `json:"acquired"`
		}
		requestSlackWorker(t, c, token, http.MethodPost, path+key, map[string]any{"action": action, "identity": identity, "duration_ms": 30000}, &result, http.StatusOK)
		if result.Acquired == nil || *result.Acquired != want {
			t.Fatalf("unexpected lease result for %s", action)
		}
	}
	call("acquire", "first", true)
	call("acquire", "second", false)
	call("renew", "first", true)
	call("release", "second", false)
	call("release", "first", true)
	call("acquire", "second", true)
	call("renew", "first", false)
	call("release", "second", true)
}
