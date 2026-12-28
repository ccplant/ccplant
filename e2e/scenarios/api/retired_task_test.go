//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestRetiredTaskRoutes(t *testing.T) {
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
	personal, path := issue(owner, "", "session:read", "session:create")
	scoped, _ := issue(owner, team.ID, "session:read", "session:create")
	id := apitest.UniqueName()
	for _, c := range []*apitest.Client{owner, personal, scoped} {
		// Prove the credential works on a live route before testing absence.
		request(t, c, http.MethodGet, "/user/info", nil, nil, 200)
		for _, base := range []string{"/tasks", "/task-groups"} {
			request(t, c, http.MethodGet, base+"?scope=team&team_id="+url.QueryEscape(team.ID), nil, nil, 404)
			request(t, c, http.MethodPost, base, map[string]string{"scope": "user", "title": id}, nil, 404)
			resource := base + "/" + id
			request(t, c, http.MethodGet, resource, nil, nil, 404)
			request(t, c, http.MethodPut, resource, map[string]string{"scope": "team", "team_id": team.ID}, nil, 404)
			request(t, c, http.MethodDelete, resource, nil, nil, 404)
			request(t, c, http.MethodPost, resource+"/retry", nil, nil, 404)
		}
	}
	request(t, owner, http.MethodDelete, path, nil, nil, 204)
	request(t, personal, http.MethodGet, "/user/info", nil, nil, 401)
	request(t, personal, http.MethodGet, "/tasks/"+id, nil, nil, 401, 404)
}
