//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestGoogleConnectionPermissions(t *testing.T) {
	admin := client(t)
	const root = "/admin/google-connections"
	const identities = "/users/me/google-identities"
	// No existing user participates in linking, even when running as an administrator.
	fixture := func(role string) string {
		t.Helper()
		name := "g-" + apitest.UniqueName()
		var u e2eLocalUser
		request(t, admin, http.MethodPost, "/admin/users", map[string]string{"username": name, "role": role}, &u, http.StatusCreated)
		if u.ID == "" || u.Username != name {
			t.Fatal("invalid Google fixture user")
		}
		path := "/admin/users/" + url.PathEscape(u.ID)
		cleanupAuthorizationResource(t, admin, path)
		return path
	}
	issue := func(path string, permissions ...string) (*apitest.Client, string) {
		t.Helper()
		var token tokenStateCreateResponse
		request(t, admin, http.MethodPost, path+"/api-tokens", map[string]any{"name": apitest.UniqueName(), "expires_in": "10m", "permissions": permissions}, &token, http.StatusCreated)
		if token.Token.ID == "" || token.PlaintextToken == "" {
			t.Fatal("missing Google fixture token")
		}
		endpoint := path + "/api-tokens/" + url.PathEscape(token.Token.ID)
		cleanupAuthorizationResource(t, admin, endpoint)
		return admin.WithBearer(token.PlaintextToken), endpoint
	}
	user := fixture("user")
	manager := fixture("admin")
	old, _ := issue(user)
	limited, _ := issue(manager)
	member, revoke := issue(user, "google_connection:list_available", "google_identity:list", "google_identity:link", "google_connection:list")
	reader, _ := issue(manager, "google_connection:read")
	for _, c := range []*apitest.Client{old, limited, member, reader} {
		request(t, c, http.MethodGet, root, nil, nil, http.StatusForbidden)
		request(t, c, http.MethodPost, root, map[string]string{}, nil, http.StatusForbidden)
	}
	request(t, old, http.MethodGet, "/google-connections", nil, nil, http.StatusForbidden)
	request(t, old, http.MethodPost, identities+"/link", map[string]string{}, nil, http.StatusForbidden)
	request(t, member, http.MethodDelete, identities+"/missing", nil, nil, http.StatusForbidden)
	request(t, admin, http.MethodGet, root, nil, nil, http.StatusOK)
	var conn struct {
		ID string `json:"id"`
	}
	request(t, admin, http.MethodPost, root, map[string]any{"name": apitest.UniqueName(), "oauth_client_id": apitest.UniqueName(), "show_on_login": false, "oauth_client_secret": map[string]string{"source": "encrypted", "value": apitest.UniqueName()}}, &conn, http.StatusCreated)
	if conn.ID == "" {
		t.Fatal("missing fixture connection")
	}
	path := root + "/" + url.PathEscape(conn.ID)
	cleanupAuthorizationResource(t, admin, path)
	request(t, reader, http.MethodGet, path, nil, nil, http.StatusOK)
	request(t, reader, http.MethodDelete, path+"/secret", nil, nil, http.StatusForbidden)
	request(t, member, http.MethodGet, path, nil, nil, http.StatusForbidden)
	request(t, member, http.MethodGet, "/google-connections", nil, nil, http.StatusOK)
	var before struct {
		Principal string `json:"principal_id"`
	}
	request(t, member, http.MethodGet, identities, nil, &before, http.StatusOK)
	if before.Principal != "" {
		t.Fatal("fixture must not be linked")
	}
	input := map[string]string{"connection_id": conn.ID, "callback_url": "https://fixture.invalid/api/v1/auth/google-connections/callback"}
	var link struct {
		URL string `json:"authorization_url"`
	}
	request(t, member, http.MethodPost, identities+"/link", input, &link, http.StatusOK)
	var after struct {
		Principal string `json:"principal_id"`
	}
	request(t, member, http.MethodGet, identities, nil, &after, http.StatusOK)
	if after.Principal == "" {
		t.Fatal("missing new fixture principal")
	}
	cleanupAuthorizationResource(t, admin, "/admin/principals/"+url.PathEscape(after.Principal))
	u, err := url.Parse(link.URL)
	if err != nil || u.Query().Get("state") == "" {
		t.Fatal("missing link state")
	}
	var login struct {
		State string `json:"state"`
	}
	request(t, admin, http.MethodPost, "/google-connections/login", input, &login, http.StatusOK)
	if login.State == "" {
		t.Fatal("missing login state")
	}
	request(t, admin, http.MethodPatch, path, map[string]any{"enabled": false}, nil, http.StatusOK)
	// Disabled connection must stop both flows before provider exchange.
	callback := func(state string, status int) {
		t.Helper()
		if err := admin.Do(t.Context(), http.MethodGet, "/auth/google-connections/callback?code=fixture&state="+url.QueryEscape(state), nil, nil, status); err != nil {
			t.Fatalf("Google callback did not return %d", status)
		}
	}
	callback(login.State, http.StatusUnauthorized)
	callback(login.State, http.StatusBadRequest)
	callback(u.Query().Get("state"), http.StatusFound)
	callback(u.Query().Get("state"), http.StatusBadRequest)
	request(t, admin, http.MethodDelete, path+"/secret", nil, nil, http.StatusNoContent)
	request(t, admin, http.MethodDelete, revoke, nil, nil, http.StatusNoContent)
	request(t, member, http.MethodGet, identities, nil, nil, http.StatusUnauthorized)
}
