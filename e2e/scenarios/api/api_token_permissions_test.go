//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestAPITokenPermissions(t *testing.T) {
	checkAPITokenPermissions(t, client(t))
}

func checkAPITokenPermissions(t *testing.T, owner *apitest.Client) {
	t.Helper()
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
	generic, p := issue(owner, "", "session:read", "session:create")
	request(t, generic, http.MethodPost, base, input("", "session:read"), nil, http.StatusForbidden)
	request(t, generic, http.MethodGet, base, nil, nil, http.StatusForbidden)
	request(t, generic, http.MethodGet, p, nil, nil, http.StatusForbidden)
	request(t, generic, http.MethodDelete, p, nil, nil, http.StatusForbidden)
	permissions := []string{"api_token:issue", "api_token:list", "api_token:read", "api_token:revoke", "session:read"}
	issuer, _ := issue(owner, "", permissions...)
	child, childPath := issue(issuer, "", "session:read")
	request(t, issuer, http.MethodPost, base, input("", "session:create"), nil, http.StatusForbidden)
	request(t, issuer, http.MethodGet, base, nil, nil, http.StatusOK)
	var metadata map[string]any
	request(t, issuer, http.MethodGet, childPath, nil, &metadata, http.StatusOK)
	for _, field := range []string{"secret", "plaintext_token"} {
		if _, ok := metadata[field]; ok {
			t.Fatal("credential exposed in metadata")
		}
	}
	request(t, child, http.MethodGet, "/user/info", nil, nil, http.StatusOK)
	request(t, issuer, http.MethodDelete, childPath, nil, nil, http.StatusNoContent)
	request(t, child, http.MethodGet, "/user/info", nil, nil, http.StatusUnauthorized)
	request(t, issuer, http.MethodGet, childPath, nil, nil, http.StatusNotFound)
	createTeam := func() string {
		var team struct {
			ID string `json:"team_id"`
		}
		request(t, owner, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, http.StatusCreated)
		if team.ID == "" {
			t.Fatal("missing team")
		}
		cleanupAuthorizationResource(t, owner, "/teams/"+url.PathEscape(team.ID))
		return team.ID
	}
	a, b := createTeam(), createTeam()
	service, servicePath := issue(owner, a, permissions...)
	_, otherPath := issue(owner, b, "session:read")
	request(t, service, http.MethodGet, base+"?scope=team&team_id="+url.QueryEscape(a), nil, nil, http.StatusOK)
	request(t, service, http.MethodGet, base+"?scope=team&team_id="+url.QueryEscape(b), nil, nil, http.StatusForbidden)
	request(t, service, http.MethodPost, base, input(b, "session:read"), nil, http.StatusForbidden)
	request(t, service, http.MethodPost, base, input("", "session:read"), nil, http.StatusForbidden)
	request(t, service, http.MethodGet, p, nil, nil, http.StatusNotFound)
	request(t, service, http.MethodGet, otherPath, nil, nil, http.StatusNotFound)
	request(t, service, http.MethodDelete, otherPath, nil, nil, http.StatusNoContent)
	request(t, owner, http.MethodGet, otherPath, nil, nil, http.StatusOK)
	request(t, service, http.MethodDelete, servicePath, nil, nil, http.StatusNoContent)
	request(t, service, http.MethodGet, servicePath, nil, nil, http.StatusOK)
	_, teamChild := issue(service, a, "session:read")
	request(t, service, http.MethodDelete, teamChild, nil, nil, http.StatusNoContent)
	request(t, owner, http.MethodGet, teamChild, nil, nil, http.StatusNotFound)
	restricted, _ := issue(owner, "", "local_user:token_list")
	request(t, restricted, http.MethodGet, "/admin/users/unrelated/api-tokens", nil, nil, http.StatusForbidden)
}

// TestUnifiedTokenAPI uses the compiled server and disposable local stores.
// A real deployment's credentials and team membership are never modified.
func TestUnifiedTokenAPI(t *testing.T) {
	fixture, _ := githubFixtureServer(t)
	owner := fixture.WithBearer("gho_fixture_admin")
	request(t, owner, http.MethodGet, "/user/info", nil, nil, http.StatusOK)
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		request(t, owner, method, "/users/me/api-key", nil, nil, http.StatusNotFound)
	}
	for _, op := range []string{"read", "issue", "revoke"} {
		request(t, owner, http.MethodPost, "/api-tokens", map[string]any{"scope": "personal", "name": apitest.UniqueName(), "permissions": []string{"personal_api_key:" + op}}, nil, http.StatusForbidden)
	}
	t.Run("permissions", func(t *testing.T) { checkAPITokenPermissions(t, owner) })
	t.Run("lifecycle", func(t *testing.T) { checkTokenStateMachine(t, owner) })
}
