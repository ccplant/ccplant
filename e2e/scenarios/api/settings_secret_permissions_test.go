//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestSettingsSecretPermissions(t *testing.T) {
	owner := client(t)
	var user struct {
		ID string `json:"principal_id"`
	}
	request(t, owner, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.ID == "" {
		t.Fatal("missing principal")
	}
	issue := func(team string, permissions ...string) (*apitest.Client, string) {
		t.Helper()
		input := map[string]any{"name": apitest.UniqueName(), "scope": "personal", "permissions": permissions, "expires_at": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339)}
		if team != "" {
			input["scope"] = "team"
			input["team_id"] = team
		}
		var token tokenStateCreateResponse
		request(t, owner, http.MethodPost, "/api-tokens", input, &token, http.StatusCreated)
		if token.Token.ID == "" || token.PlaintextToken == "" {
			t.Fatal("missing token")
		}
		path := "/api-tokens/" + url.PathEscape(token.Token.ID)
		cleanupAuthorizationResource(t, owner, path)
		return owner.WithBearer(token.PlaintextToken), path
	}
	collection := func(id string) string { return "/settings/" + url.PathEscape(id) + "/secrets" }
	personal := collection(user.ID)
	create := func(c *apitest.Client, path string) string {
		t.Helper()
		var item settingsSecretMetadata
		request(t, c, http.MethodPost, path, map[string]any{"name": apitest.UniqueName(), "values": map[string]string{"key": "fixture"}}, &item, http.StatusCreated)
		if item.ID == "" {
			t.Fatal("missing secret ID")
		}
		target := path + "/" + url.PathEscape(item.ID)
		cleanupAuthorizationResource(t, owner, target)
		return target
	}
	legacy, _ := issue("", "session:read", "session:create")
	request(t, legacy, http.MethodGet, personal, nil, nil, http.StatusForbidden)
	request(t, legacy, http.MethodPost, personal, nil, nil, http.StatusForbidden)
	writer, _ := issue("", "settings_secret:create", "settings_secret:update_values")
	target := create(writer, personal)
	request(t, writer, http.MethodGet, personal, nil, nil, http.StatusForbidden)
	reader, path := issue("", "settings_secret:list")
	request(t, reader, http.MethodGet, personal, nil, nil, http.StatusOK)
	request(t, reader, http.MethodGet, collection(apitest.UniqueName()), nil, nil, http.StatusForbidden)
	request(t, reader, http.MethodGet, collection("base"), nil, nil, http.StatusForbidden)
	patch := map[string]any{"base_version": 1, "values": map[string]string{"key": "new"}}
	request(t, reader, http.MethodPatch, target+"/values", patch, nil, http.StatusForbidden)
	request(t, writer, http.MethodPatch, target+"/values", patch, nil, http.StatusOK)
	request(t, writer, http.MethodPatch, target+"/values", patch, nil, http.StatusConflict)
	request(t, owner, http.MethodDelete, path, nil, nil, http.StatusOK, http.StatusNoContent)
	request(t, reader, http.MethodGet, personal, nil, nil, http.StatusUnauthorized)
	metadata, _ := issue("", "settings_secret:update")
	rename := map[string]any{"base_version": 2, "name": apitest.UniqueName()}
	request(t, writer, http.MethodPatch, target, rename, nil, http.StatusForbidden)
	request(t, metadata, http.MethodPatch, target, rename, nil, http.StatusOK)
	profile := map[string]any{"name": apitest.UniqueName(), "scope": "user", "config": map[string]any{"secret_ids": []string{strings.TrimPrefix(target, personal+"/")}}}
	listOnly, _ := issue("", "session_profile:create", "settings_secret:list")
	request(t, listOnly, http.MethodPost, "/session-profiles", profile, nil, http.StatusForbidden)
	use, _ := issue("", "session_profile:create", "settings_secret:use")
	request(t, use, http.MethodGet, personal, nil, nil, http.StatusForbidden)
	var created struct {
		ID string `json:"id"`
	}
	request(t, use, http.MethodPost, "/session-profiles", profile, &created, http.StatusCreated)
	if created.ID == "" {
		t.Fatal("missing profile")
	}
	cleanupAuthorizationResource(t, owner, "/session-profiles/"+url.PathEscape(created.ID))
	deleteOnly, _ := issue("", "settings_secret:delete")
	request(t, deleteOnly, http.MethodDelete, target, nil, nil, http.StatusForbidden)
	both, _ := issue("", "settings_secret:delete", "session_profile:secret_detach")
	request(t, both, http.MethodDelete, target, nil, nil, http.StatusNoContent)
	var team struct {
		ID string `json:"team_id"`
	}
	request(t, owner, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, http.StatusCreated)
	if team.ID == "" {
		t.Fatal("missing team")
	}
	cleanupAuthorizationResource(t, owner, "/teams/"+url.PathEscape(team.ID))
	t.Cleanup(func() {
		request(t, owner, http.MethodDelete, "/settings/"+url.PathEscape(team.ID), nil, nil, http.StatusOK, http.StatusNotFound)
	})
	member, _ := issue(team.ID, "settings_secret:create", "settings_secret:list")
	create(member, collection(team.ID))
	request(t, member, http.MethodGet, collection(team.ID), nil, nil, http.StatusOK)
	request(t, member, http.MethodGet, personal, nil, nil, http.StatusForbidden)
}
