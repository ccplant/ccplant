//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

// Manual custom identities require no Slack app, DM, delivery or worker token.
func TestSlackIdentityPermissions(t *testing.T) {
	owner := client(t)
	var user struct {
		ID string `json:"principal_id"`
	}
	request(t, owner, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.ID == "" {
		t.Fatal("missing principal")
	}
	settings := "/settings/" + url.PathEscape(user.ID)
	path := settings + "/slack-identity"
	type view struct {
		Identity *struct {
			Connection string `json:"connection_id"`
			Workspace  string `json:"workspace_id"`
			Member     string `json:"member_id"`
		} `json:"slack_identity"`
	}
	var before view
	request(t, owner, http.MethodGet, path, nil, &before, http.StatusOK, http.StatusNotFound)
	if before.Identity != nil {
		t.Fatal("requires an unlinked preview principal")
	}
	issue := func(perms ...string) (*apitest.Client, string) {
		t.Helper()
		var token tokenStateCreateResponse
		request(t, owner, http.MethodPost, "/api-tokens", map[string]any{"scope": "personal", "name": apitest.UniqueName(), "permissions": perms, "expires_at": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339)}, &token, http.StatusCreated)
		if token.Token.ID == "" || token.PlaintextToken == "" {
			t.Fatal("missing test credential")
		}
		tokenPath := "/api-tokens/" + url.PathEscape(token.Token.ID)
		cleanupAuthorizationResource(t, owner, tokenPath)
		return owner.WithBearer(token.PlaintextToken), tokenPath
	}
	link, _ := issue("slack_identity:link")
	read, readerPath := issue("slack_identity:read")
	unlink, _ := issue("slack_identity:unlink")
	legacy, _ := issue("settings:read", "settings:write")
	connection := apitest.UniqueName()
	identity := map[string]string{"connection_id": connection, "workspace_id": "T-TEST", "member_id": "U-TEST"}
	body := map[string]any{"slack_identity": identity}
	request(t, legacy, http.MethodPost, path+"/challenge", map[string]string{}, nil, http.StatusForbidden)
	request(t, legacy, http.MethodPut, path, body, nil, http.StatusForbidden)
	request(t, legacy, http.MethodPut, settings, body, nil, http.StatusForbidden)
	request(t, link, http.MethodPut, "/settings/"+apitest.UniqueName()+"/slack-identity", body, nil, http.StatusForbidden)
	request(t, link, http.MethodPut, path, body, nil, http.StatusNoContent)
	cleanupAuthorizationResource(t, owner, path)
	var linked view
	request(t, read, http.MethodGet, path, nil, &linked, http.StatusOK)
	if linked.Identity == nil || linked.Identity.Connection != connection || linked.Identity.Workspace != "T-TEST" || linked.Identity.Member != "U-TEST" {
		t.Fatal("wrong identity projection")
	}
	var hidden view
	request(t, legacy, http.MethodGet, settings, nil, &hidden, http.StatusOK)
	if hidden.Identity != nil {
		t.Fatal("identity visible without read permission")
	}
	request(t, legacy, http.MethodGet, path, nil, nil, http.StatusForbidden)
	request(t, legacy, http.MethodDelete, path, nil, nil, http.StatusForbidden)
	request(t, read, http.MethodDelete, path, nil, nil, http.StatusForbidden)
	for field, replacement := range map[string]string{"workspace_id": "T-OTHER", "member_id": "U-OTHER", "connection_id": "other-app"} {
		original := identity[field]
		identity[field] = replacement
		request(t, link, http.MethodPut, path, body, nil, http.StatusConflict)
		identity[field] = original
	}
	request(t, unlink, http.MethodDelete, path, nil, nil, http.StatusNoContent)
	var cleared view
	request(t, read, http.MethodGet, path, nil, &cleared, http.StatusOK)
	if cleared.Identity != nil {
		t.Fatal("identity still visible after unlink")
	}
	request(t, owner, http.MethodDelete, readerPath, nil, nil, http.StatusNoContent)
	request(t, read, http.MethodGet, path, nil, nil, http.StatusUnauthorized)
}

// TestManagedSlackWorkspaceAuthorization runs after the restricted deploy job
// registered its workspace. No Slack API or external delivery is required.
func TestManagedSlackWorkspaceAuthorization(t *testing.T) {
	owner := client(t)
	var user struct {
		ID string `json:"principal_id"`
	}
	request(t, owner, http.MethodGet, "/user/info", nil, &user, 200)
	if user.ID == "" {
		t.Fatal("missing principal")
	}
	path := "/settings/" + url.PathEscape(user.ID) + "/slack-identity"
	var before struct {
		Identity any `json:"slack_identity"`
	}
	request(t, owner, http.MethodGet, path, nil, &before, 200, 404)
	if before.Identity != nil {
		t.Fatal("requires an unlinked preview principal")
	}
	generic, _ := userFileToken(t, owner, "", "session:read", "session:create")
	link, revoke := userFileToken(t, owner, "", "slack_identity:link")
	request(t, link, http.MethodPost, "/internal/slack-worker/managed-workspace", map[string]string{"workspace_id": "T-OTHER"}, nil, 401)
	request(t, generic, http.MethodPost, path+"/challenge", map[string]any{}, nil, 403)
	request(t, link, http.MethodPost, "/settings/"+apitest.UniqueName()+"/slack-identity/challenge", map[string]any{}, nil, 403)
	var result struct {
		Workspace string `json:"workspace_id"`
	}
	request(t, link, http.MethodPost, path+"/challenge", map[string]any{}, &result, 202)
	cleanupAuthorizationResource(t, owner, path)
	if result.Workspace == "" {
		t.Fatal("missing trusted workspace")
	}
	request(t, owner, http.MethodDelete, revoke, nil, nil, 204)
	request(t, link, http.MethodPost, path+"/challenge", map[string]any{}, nil, 401)
}
