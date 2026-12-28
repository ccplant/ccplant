//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestCredentialPermissions(t *testing.T) {
	owner := client(t)
	var me struct {
		ID string `json:"principal_id"`
	}
	request(t, owner, http.MethodGet, "/user/info", nil, &me, http.StatusOK)
	if me.ID == "" {
		t.Fatal("missing principal")
	}
	personal := "/credentials/" + url.PathEscape(me.ID)
	var team struct {
		ID string `json:"team_id"`
	}
	request(t, owner, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, http.StatusCreated)
	if team.ID == "" {
		t.Fatal("missing team")
	}
	cleanupAuthorizationResource(t, owner, "/teams/"+url.PathEscape(team.ID))
	path := "/credentials/" + url.PathEscape(team.ID)
	issue := func(teamID string, permissions ...string) (*apitest.Client, string) {
		t.Helper()
		body := map[string]any{"name": apitest.UniqueName(), "scope": "personal", "permissions": permissions, "expires_at": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339)}
		if teamID != "" {
			body["scope"] = "team"
			body["team_id"] = teamID
		}
		var token tokenStateCreateResponse
		request(t, owner, http.MethodPost, "/api-tokens", body, &token, http.StatusCreated)
		if token.Token.ID == "" || token.PlaintextToken == "" {
			t.Fatal("missing token")
		}
		tokenPath := "/api-tokens/" + url.PathEscape(token.Token.ID)
		cleanupAuthorizationResource(t, owner, tokenPath)
		return owner.WithBearer(token.PlaintextToken), tokenPath
	}
	legacy, _ := issue("", "session:read", "session:create")
	payload := map[string]string{"fixture": apitest.UniqueName()}
	request(t, legacy, http.MethodGet, personal, nil, nil, http.StatusForbidden)
	request(t, legacy, http.MethodPut, path, payload, nil, http.StatusForbidden)
	reader, _ := issue("", "credentials:read")
	request(t, reader, http.MethodGet, personal, nil, nil, http.StatusOK, http.StatusNotFound)
	writer, _ := issue(team.ID, "credentials:write")
	request(t, writer, http.MethodPut, personal, payload, nil, http.StatusForbidden)
	var initial struct {
		Version string `json:"version"`
	}
	request(t, writer, http.MethodPut, path, payload, &initial, http.StatusOK)
	cleanupAuthorizationResource(t, owner, path)
	if initial.Version == "" {
		t.Fatal("missing version")
	}
	stale := path + "?expected_version=" + url.QueryEscape(initial.Version)
	request(t, writer, http.MethodPut, stale, payload, nil, http.StatusOK)
	request(t, writer, http.MethodPut, stale, payload, nil, http.StatusConflict)
	request(t, writer, http.MethodGet, path, nil, nil, http.StatusForbidden)
	request(t, writer, http.MethodDelete, path, nil, nil, http.StatusForbidden)
	member, tokenPath := issue(team.ID, "credentials:read")
	request(t, member, http.MethodGet, path, nil, nil, http.StatusOK)
	request(t, member, http.MethodGet, personal, nil, nil, http.StatusForbidden)
	request(t, owner, http.MethodDelete, tokenPath, nil, nil, http.StatusOK, http.StatusNoContent)
	request(t, member, http.MethodGet, path, nil, nil, http.StatusUnauthorized)
	deleter, _ := issue(team.ID, "credentials:delete")
	request(t, deleter, http.MethodDelete, stale, nil, nil, http.StatusConflict)
	request(t, deleter, http.MethodDelete, path, nil, nil, http.StatusOK)
	request(t, owner, http.MethodGet, path, nil, nil, http.StatusNotFound)
}
