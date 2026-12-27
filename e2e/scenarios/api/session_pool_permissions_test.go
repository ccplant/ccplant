//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestSessionPoolPermissions(t *testing.T) {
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
	generic, genericPath := issue(owner, "", "session:read", "session:create")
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
	manager := os.Getenv("E2E_PARAM_MANAGER_ID")
	if manager == "" {
		t.Fatal("missing manager")
	}
	name := apitest.UniqueName()
	path := "/session-pools/" + name
	for _, endpoint := range []string{"/session-pools", "/available-session-pools", "/session-pools/status"} {
		request(t, generic, http.MethodGet, endpoint, nil, nil, 403)
	}
	request(t, generic, http.MethodPost, "/session-pools", map[string]string{"name": name}, nil, 403)
	request(t, owner, http.MethodDelete, genericPath, nil, nil, 204)
	request(t, generic, http.MethodGet, "/session-pools", nil, nil, 401)
	perms := []string{"session_pool:create", "session_pool:update", "session_pool:available", "session_pool:capacity", "session_pool:binding_update", "session_pool:supplier_list", "session_pool:binding_list"}
	admin, _ := issue(owner, a, perms...)
	consumer, _ := issue(owner, b, perms...)
	request(t, admin, http.MethodPost, "/session-pools", map[string]string{"name": name, "team_id": b}, nil, 403)
	request(t, admin, http.MethodPost, "/session-pools", map[string]string{"name": name}, nil, 403)
	request(t, admin, http.MethodPost, "/session-pools", map[string]string{"name": name, "team_id": a}, nil, 201)
	cleanupAuthorizationResource(t, owner, path)
	supplier := path + "/suppliers/" + url.PathEscape(manager)
	request(t, owner, http.MethodPost, supplier, map[string]any{"enabled": true}, nil, 201)
	cleanupAuthorizationResource(t, owner, supplier)
	request(t, admin, http.MethodGet, path+"/suppliers", nil, nil, 200)
	request(t, admin, http.MethodPatch, path, map[string]bool{"enabled": true}, nil, 200)
	var listed struct {
		Bindings []struct {
			ID string `json:"id"`
		} `json:"pool_bindings"`
	}
	request(t, admin, http.MethodGet, path+"/bindings", nil, &listed, 200)
	if len(listed.Bindings) != 1 {
		t.Fatal("missing creator binding")
	}
	request(t, admin, http.MethodPatch, path+"/bindings/"+url.PathEscape(listed.Bindings[0].ID), map[string]bool{"enabled": false}, nil, 409)
	var binding struct {
		ID string `json:"id"`
	}
	request(t, owner, http.MethodPost, path+"/bindings", map[string]any{"subject_type": "team", "subject_id": b, "role": "use", "weight": 1, "enabled": true}, &binding, 201)
	if binding.ID == "" {
		t.Fatal("missing binding")
	}
	bp := path + "/bindings/" + url.PathEscape(binding.ID)
	check := func(c *apitest.Client, endpoint string, want bool) {
		t.Helper()
		var result struct {
			Pools []struct {
				Name string `json:"name"`
			} `json:"session_pools"`
		}
		request(t, c, http.MethodGet, endpoint, nil, &result, 200)
		found := false
		for _, p := range result.Pools {
			if p.Name == name {
				found = true
			}
		}
		if found != want {
			t.Fatalf("unexpected visibility on %s, want %v", endpoint, want)
		}
	}
	available := "/available-session-pools?team_id=" + url.QueryEscape(b)
	request(t, admin, http.MethodGet, available, nil, nil, 403)
	waitForTeamPoolOnline(t, owner, name, manager, 30*time.Second)
	check(consumer, available, true)
	start := map[string]any{"scope": "team", "team_id": b, "params": map[string]any{"pool": name, "agent_type": "pi", "docker": map[string]bool{"enabled": false}}}
	noUse, _ := issue(owner, b, "session:create", "session:read")
	request(t, noUse, http.MethodPost, "/start?dry_run=true", start, nil, 403)
	use, _ := issue(owner, b, "session:create", "session:read", "session_pool:use")
	var preview struct {
		Placement struct {
			Pool string `json:"pool"`
		} `json:"placement"`
	}
	request(t, use, http.MethodPost, "/start?dry_run=true", start, &preview, 200)
	if preview.Placement.Pool != name {
		t.Fatal("unexpected placement")
	}
	check(admin, "/session-pools/status", true)
	check(consumer, "/session-pools/status", false)
	request(t, consumer, http.MethodGet, path+"/suppliers", nil, nil, 403)
	request(t, consumer, http.MethodPatch, path, map[string]bool{"enabled": false}, nil, 403)
	request(t, consumer, http.MethodPatch, bp, map[string]int{"weight": 2}, nil, 403)
	for _, on := range []bool{false, true} {
		request(t, consumer, http.MethodPatch, bp, map[string]bool{"enabled": on}, nil, 200)
		check(consumer, available, on)
	}
	request(t, owner, http.MethodDelete, bp, nil, nil, 204)
	check(consumer, available, false)
}
