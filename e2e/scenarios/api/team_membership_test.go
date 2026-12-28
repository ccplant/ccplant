//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestTeamMembershipAuthorization(t *testing.T) {
	admin := client(t)
	var user e2eLocalUser
	request(t, admin, http.MethodPost, "/admin/users", map[string]string{"username": "m-" + apitest.UniqueName(), "role": "user"}, &user, http.StatusCreated)
	if user.ID == "" {
		t.Fatal("missing fixture principal")
	}
	root := "/admin/users/" + url.PathEscape(user.ID)
	cleanupAuthorizationResource(t, admin, root)
	issue := func(base string, permissions ...string) (*apitest.Client, string) {
		t.Helper()
		body := map[string]any{"name": apitest.UniqueName(), "permissions": permissions}
		if base == "" {
			body["scope"] = "personal"
			body["expires_at"] = time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339)
		} else {
			body["expires_in"] = "10m"
		}
		var token tokenStateCreateResponse
		request(t, admin, http.MethodPost, base+"/api-tokens", body, &token, http.StatusCreated)
		if token.Token.ID == "" || token.PlaintextToken == "" {
			t.Fatal("missing fixture credential")
		}
		path := base + "/api-tokens/" + url.PathEscape(token.Token.ID)
		cleanupAuthorizationResource(t, admin, path)
		return admin.WithBearer(token.PlaintextToken), path
	}
	owner, _ := issue("", "team:create", "team:delete", "team_membership:read", "team_membership:grant", "team_membership:role", "team_membership:revoke")
	legacy, _ := issue("", "session:read", "session:create")
	member, key := issue(root, "team_membership:read", "team_membership:grant", "team_membership:role", "team_membership:sync")
	var team struct {
		ID string `json:"team_id"`
	}
	request(t, owner, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, http.StatusCreated)
	if team.ID == "" {
		t.Fatal("missing fixture team")
	}
	teamPath := "/teams/" + url.PathEscape(team.ID)
	cleanupAuthorizationResource(t, owner, teamPath)
	path := teamPath + "/members"
	target := path + "/" + url.PathEscape(user.ID)
	type state struct {
		Generation int64 `json:"generation"`
		Members    []struct {
			ID     string `json:"principal_id"`
			Role   string `json:"role"`
			Direct bool   `json:"direct"`
		} `json:"members"`
	}
	read := func(c *apitest.Client, role string) int64 {
		t.Helper()
		var current state
		request(t, c, http.MethodGet, path, nil, &current, http.StatusOK)
		got := ""
		for _, m := range current.Members {
			if m.ID == user.ID && m.Direct {
				got = m.Role
			}
		}
		if got != role {
			t.Fatal("unexpected direct membership role")
		}
		return current.Generation
	}
	// Observe the same principal without granting the membership key session access.
	request(t, member, http.MethodGet, "/user/info", nil, nil, http.StatusForbidden)
	// Local issuance includes legacy session:read only in the default permission set.
	observer, _ := issue(root)
	checkScope := func(want bool) {
		t.Helper()
		var info struct {
			PrincipalID string   `json:"principal_id"`
			Teams       []string `json:"teams"`
		}
		request(t, observer, http.MethodGet, "/user/info", nil, &info, http.StatusOK)
		if info.PrincipalID != user.ID || slices.Contains(info.Teams, team.ID) != want {
			t.Fatal("team scope did not reflect membership")
		}
	}
	checkScope(false)
	request(t, legacy, http.MethodGet, path, nil, nil, http.StatusForbidden)
	request(t, legacy, http.MethodPost, path+"/sync", nil, nil, http.StatusForbidden)
	// Scoped storage can hide the team before the controller checks membership.
	request(t, member, http.MethodGet, path, nil, nil, http.StatusForbidden, http.StatusNotFound)
	add := map[string]any{"principal_id": user.ID, "expected_generation": read(owner, "")}
	request(t, member, http.MethodPost, path, add, nil, http.StatusForbidden, http.StatusNotFound)
	request(t, owner, http.MethodPost, path, add, nil, http.StatusNoContent)
	request(t, owner, http.MethodPost, path, add, nil, http.StatusConflict)
	checkScope(true)
	role := map[string]any{"role": "admin", "expected_generation": read(member, "member")}
	request(t, member, http.MethodPatch, target, role, nil, http.StatusForbidden)
	request(t, member, http.MethodPost, path+"/sync", nil, nil, http.StatusForbidden)
	request(t, owner, http.MethodPatch, target, role, nil, http.StatusNoContent)
	request(t, owner, http.MethodPatch, target, role, nil, http.StatusConflict)
	generation := read(member, "admin")
	request(t, owner, http.MethodDelete, target+"?expected_generation=0", nil, nil, http.StatusConflict)
	request(t, owner, http.MethodDelete, target+"?expected_generation="+strconv.FormatInt(generation, 10), nil, nil, http.StatusNoContent)
	checkScope(false)
	request(t, member, http.MethodGet, path, nil, nil, http.StatusForbidden, http.StatusNotFound)
	read(owner, "")
	request(t, admin, http.MethodDelete, key, nil, nil, http.StatusNoContent)
	request(t, member, http.MethodGet, path, nil, nil, http.StatusUnauthorized)
}
