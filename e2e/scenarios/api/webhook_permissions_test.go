//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestWebhookPermissions(t *testing.T) {
	owner := client(t)
	const base = "/api-tokens"
	input := func(team string, perms ...string) map[string]any {
		body := map[string]any{"scope": "personal", "name": apitest.UniqueName(), "permissions": perms, "expires_at": time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339)}
		if team != "" {
			body["scope"] = "team"
			body["team_id"] = team
		}
		return body
	}
	issue := func(c *apitest.Client, team string, perms ...string) (*apitest.Client, string) {
		t.Helper()
		var token tokenStateCreateResponse
		request(t, c, http.MethodPost, base, input(team, perms...), &token, http.StatusCreated)
		if token.Token.ID == "" || token.PlaintextToken == "" {
			t.Fatal("missing issued token")
		}
		path := base + "/" + url.PathEscape(token.Token.ID)
		cleanupAuthorizationResource(t, owner, path)
		return owner.WithBearer(token.PlaintextToken), path
	}
	var team struct {
		ID string `json:"team_id"`
	}
	request(t, owner, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, 201)
	if team.ID == "" {
		t.Fatal("missing team")
	}
	cleanupAuthorizationResource(t, owner, "/teams/"+url.PathEscape(team.ID))
	generic, _ := issue(owner, "", "session:create", "session:read")
	editor, path := issue(owner, "", "webhook:create", "webhook:update", "webhook:read", "webhook:test", "webhook:list")
	scoped, _ := issue(owner, team.ID, "webhook:read", "webhook:list", "webhook:delete")
	body := map[string]any{"name": apitest.UniqueName(), "scope": "user", "type": "custom", "status": "active", "signature_type": "static", "signature_header": "X-E2E-Token", "triggers": []any{map[string]any{"name": "skip", "enabled": true, "conditions": map[string]any{"go_template": "{{ false }}"}}}}
	request(t, generic, http.MethodPost, "/webhooks", body, nil, 403)
	var hook struct{ ID, Secret string }
	request(t, editor, http.MethodPost, "/webhooks", body, &hook, 201)
	if hook.ID == "" || hook.Secret == "" {
		t.Fatal("missing webhook identity")
	}
	resource := "/webhooks/" + url.PathEscape(hook.ID)
	cleanupAuthorizationResource(t, owner, resource)
	receiver := "/hooks/custom/" + url.PathEscape(hook.ID)
	for _, c := range []*apitest.Client{generic, scoped} {
		request(t, c, http.MethodGet, resource, nil, nil, 403, 404)
		request(t, c, http.MethodDelete, resource, nil, nil, 403, 404)
	}
	request(t, editor, http.MethodGet, resource, nil, nil, 200)
	request(t, editor, http.MethodGet, "/webhooks", nil, nil, 200)
	request(t, editor, http.MethodPut, resource, map[string]string{"name": apitest.UniqueName()}, nil, 200)
	request(t, editor, http.MethodPut, resource, map[string]string{"secret": apitest.UniqueName()}, nil, 403)
	request(t, editor, http.MethodPut, resource, map[string]any{"session_config": map[string]any{"session_profile_id": apitest.UniqueName()}}, nil, 403)
	trigger := map[string]any{"dry_run": true, "payload": map[string]string{"event": "test"}}
	request(t, editor, http.MethodPost, resource+"/trigger", trigger, nil, 200)
	trigger["dry_run"] = false
	request(t, editor, http.MethodPost, resource+"/trigger", trigger, nil, 403)
	request(t, editor, http.MethodPost, resource+"/regenerate-secret", nil, nil, 403)
	payload := []byte(`{"event":"ignored"}`)
	deliverCustomWebhook(t, owner, receiver, hook.Secret, payload, 200)
	request(t, owner, http.MethodPost, resource+"/regenerate-secret", nil, nil, 200)
	deliverCustomWebhook(t, owner, receiver, hook.Secret, payload, 401)
	transfer := map[string]string{"resource_type": "webhook", "resource_id": hook.ID, "target_scope": "team", "target_team_id": team.ID}
	request(t, generic, http.MethodPost, "/resources/transfer", transfer, nil, 403)
	request(t, owner, http.MethodPost, "/resources/transfer", transfer, nil, 200)
	request(t, scoped, http.MethodGet, resource, nil, nil, 200)
	request(t, owner, http.MethodDelete, path, nil, nil, 204)
	request(t, editor, http.MethodGet, resource, nil, nil, 401)
	request(t, scoped, http.MethodDelete, resource, nil, nil, 200)
}
