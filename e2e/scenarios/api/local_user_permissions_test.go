//go:build e2e

package api_test

import (
	"github.com/ccplant/ccplant/e2e/pkg/apitest"
	"net/http"
	"net/url"
	"testing"
)

func TestLocalUserPermissions(t *testing.T) {
	admin := client(t)
	const root = "/admin/users"
	create := func(name, role string) string {
		t.Helper()
		var u e2eLocalUser
		request(t, admin, http.MethodPost, root, map[string]string{"username": name, "role": role}, &u, http.StatusCreated)
		if u.ID == "" || u.Username != name {
			t.Fatal("invalid fixture identity")
		}
		path := root + "/" + url.PathEscape(u.ID)
		t.Cleanup(func() {
			request(t, admin, http.MethodDelete, path, nil, nil, http.StatusNoContent, http.StatusNotFound)
		})
		return path
	}
	issue := func(path string, ops ...string) (*apitest.Client, string) {
		t.Helper()
		var tok tokenStateCreateResponse
		request(t, admin, http.MethodPost, path+"/api-tokens", map[string]any{"name": apitest.UniqueName(), "expires_in": "10m", "permissions": ops}, &tok, http.StatusCreated)
		if tok.Token.ID == "" || tok.PlaintextToken == "" {
			t.Fatal("missing fixture token")
		}
		endpoint := path + "/api-tokens/" + url.PathEscape(tok.Token.ID)
		t.Cleanup(func() {
			request(t, admin, http.MethodDelete, endpoint, nil, nil, http.StatusNoContent, http.StatusNotFound)
		})
		return admin.WithBearer(tok.PlaintextToken), endpoint
	}
	name := "u-" + apitest.UniqueName()
	path := create(name, "user")
	manager := create("a-"+apitest.UniqueName(), "admin")
	self, ownToken := issue(path, "local_user:read", "local_user:update")
	limited, _ := issue(manager)
	reader, readToken := issue(manager, "local_user:read")
	for _, actor := range []*apitest.Client{self, limited} {
		request(t, actor, http.MethodGet, path, nil, nil, http.StatusForbidden)
		request(t, actor, http.MethodGet, manager, nil, nil, http.StatusForbidden)
		request(t, actor, http.MethodGet, root, nil, nil, http.StatusForbidden)
	}
	var u struct {
		Version     string `json:"version"`
		DisplayName string `json:"display_name"`
		Role        string `json:"role"`
	}
	request(t, reader, http.MethodGet, path, nil, &u, http.StatusOK)
	if u.Version == "" {
		t.Fatal("missing revision")
	}
	request(t, reader, http.MethodGet, root, nil, nil, http.StatusForbidden)
	request(t, reader, http.MethodGet, path+"/api-tokens", nil, nil, http.StatusForbidden)
	request(t, admin, http.MethodGet, path+"/api-tokens", nil, nil, http.StatusOK)
	request(t, admin, http.MethodGet, root, nil, nil, http.StatusOK)
	patch := map[string]string{"expected_version": u.Version, "display_name": "Fixture", "role": "admin"}
	request(t, reader, http.MethodPut, path, patch, nil, http.StatusForbidden)
	request(t, admin, http.MethodPut, path, patch, &u, http.StatusOK)
	if u.DisplayName != "Fixture" || u.Role != "user" || u.Version == patch["expected_version"] {
		t.Fatal("profile update changed wrong fields")
	}
	request(t, admin, http.MethodPut, path, patch, nil, http.StatusConflict)
	transitionUser(t, reader, path, "active", "suspended", http.StatusForbidden)
	request(t, admin, http.MethodDelete, manager+ownToken[len(path):], nil, nil, http.StatusNotFound)
	request(t, admin, http.MethodDelete, readToken, nil, nil, http.StatusNoContent)
	request(t, reader, http.MethodGet, path, nil, nil, http.StatusUnauthorized)
	request(t, admin, http.MethodDelete, path, nil, nil, http.StatusNoContent)
	request(t, admin, http.MethodGet, path, nil, nil, http.StatusNotFound)
	replacement := create(name, "user")
	if replacement == path {
		t.Fatal("principal id reused")
	}
	request(t, self, http.MethodGet, "/user/info", nil, nil, http.StatusUnauthorized)
}
