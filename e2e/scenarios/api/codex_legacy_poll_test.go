//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestCodexLegacyPollWithoutAttempt(t *testing.T) {
	admin := client(t)
	var user e2eLocalUser
	name := "u-" + apitest.UniqueName()
	request(t, admin, http.MethodPost, "/admin/users", map[string]string{"username": name, "role": "user"}, &user, http.StatusCreated)
	if user.ID == "" || user.Username != name {
		t.Fatal("invalid fixture identity")
	}
	path := "/admin/users/" + url.PathEscape(user.ID)
	t.Cleanup(func() {
		request(t, admin, http.MethodDelete, path, nil, nil, http.StatusNoContent, http.StatusNotFound)
	})
	var token tokenStateCreateResponse
	request(t, admin, http.MethodPost, path+"/api-tokens", map[string]any{
		"name": apitest.UniqueName(), "expires_in": "10m", "permissions": []string{"codex_auth:exchange", "codex_auth:read"},
	}, &token, http.StatusCreated)
	if token.Token.ID == "" || token.PlaintextToken == "" {
		t.Fatal("missing fixture token")
	}
	t.Cleanup(func() {
		request(t, admin, http.MethodDelete, path+"/api-tokens/"+url.PathEscape(token.Token.ID), nil, nil, http.StatusNoContent, http.StatusNotFound)
	})

	c := admin.WithBearer(token.PlaintextToken)
	var result map[string]any
	request(t, c, http.MethodPost, "/codex/device-auth/token", nil, &result, http.StatusOK)
	if len(result) != 1 || result["status"] != "pending" {
		t.Fatal("legacy poll without attempts must return only pending status")
	}
	request(t, c, http.MethodGet, "/codex/device-auth/token", nil, nil, http.StatusNotFound)
}
