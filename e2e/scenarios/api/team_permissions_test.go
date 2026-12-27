//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestTeamPermissions(t *testing.T) {
	c := client(t)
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
	generic, _ := issue("", "session:create", "session:read")

	perms := []string{"team:list", "team:read", "team:create", "team:rename", "team:bind", "team:delete"}
	owner, path := issue("", perms...)
	create := func() string {
		var team struct {
			ID string `json:"team_id"`
		}
		request(t, owner, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, http.StatusCreated)
		if team.ID == "" {
			t.Fatal("missing team ID")
		}
		cleanupAuthorizationResource(t, c, "/teams/"+url.PathEscape(team.ID))
		return team.ID
	}
	a, b := create(), create()
	member, _ := issue(a, perms...)
	pa, pb := "/teams/"+url.PathEscape(a), "/teams/"+url.PathEscape(b)
	request(t, member, http.MethodGet, pa+"/config", nil, nil, http.StatusOK)
	request(t, member, http.MethodGet, pb+"/config", nil, nil, http.StatusForbidden, http.StatusNotFound)
	var list struct {
		Teams []struct {
			ID string `json:"team_id"`
		} `json:"teams"`
	}
	request(t, member, http.MethodGet, "/teams", nil, &list, http.StatusOK)
	if len(list.Teams) != 1 || list.Teams[0].ID != a {
		t.Fatal("unexpected team scope")
	}
	name := map[string]string{"name": apitest.UniqueName()}
	empty := map[string]any{"github_teams": []string{}}
	for _, denied := range []*apitest.Client{member, generic} {
		request(t, denied, http.MethodPost, "/teams", name, nil, http.StatusForbidden)
		request(t, denied, http.MethodPatch, pa, name, nil, http.StatusForbidden)
		request(t, denied, http.MethodDelete, pa, nil, nil, http.StatusForbidden)
		request(t, denied, http.MethodPut, pa+"/config", empty, nil, http.StatusForbidden)
	}
	request(t, generic, http.MethodGet, "/teams", nil, nil, http.StatusForbidden)
	request(t, generic, http.MethodGet, pa+"/config", nil, nil, http.StatusForbidden)
	request(t, owner, http.MethodPatch, pa, name, nil, http.StatusOK)
	request(t, owner, http.MethodPut, pa+"/config", map[string]any{"github_teams": []string{"unverified/" + apitest.UniqueName()}}, nil, http.StatusForbidden)
	request(t, owner, http.MethodPut, pa+"/config", empty, nil, http.StatusOK)
	request(t, owner, http.MethodDelete, pb, nil, nil, http.StatusNoContent)
	request(t, owner, http.MethodGet, pb+"/config", nil, nil, http.StatusNotFound)
	request(t, c, http.MethodDelete, path, nil, nil, http.StatusNoContent)
	request(t, owner, http.MethodGet, pa+"/config", nil, nil, http.StatusUnauthorized, http.StatusForbidden)
}
