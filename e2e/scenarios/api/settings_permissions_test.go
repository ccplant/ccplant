//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestSettingsPermissions(t *testing.T) {
	owner := client(t)
	var user struct {
		ID string `json:"principal_id"`
	}
	request(t, owner, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.ID == "" {
		t.Fatal("missing principal")
	}
	personal := "/settings/" + url.PathEscape(user.ID)
	legacy, _ := userFileToken(t, owner, "", "session:read", "session:create")
	request(t, legacy, http.MethodGet, personal, nil, nil, http.StatusForbidden)
	request(t, legacy, http.MethodGet, "/settings/managers", nil, nil, http.StatusForbidden)
	request(t, legacy, http.MethodPut, personal, map[string]any{}, nil, http.StatusForbidden)
	reader, path := userFileToken(t, owner, "", "settings:read")
	request(t, reader, http.MethodGet, personal, nil, nil, http.StatusOK, http.StatusNotFound)
	request(t, reader, http.MethodGet, "/settings/"+apitest.UniqueName(), nil, nil, http.StatusForbidden)
	request(t, reader, http.MethodGet, "/settings/managers", nil, nil, http.StatusForbidden)
	list, _ := userFileToken(t, owner, "", "settings:list")
	request(t, list, http.MethodGet, "/settings/managers", nil, nil, http.StatusForbidden)
	available, _ := userFileToken(t, owner, "", "session_manager:available")
	request(t, available, http.MethodGet, "/settings/managers", nil, nil, http.StatusForbidden)
	managers, _ := userFileToken(t, owner, "", "settings:list", "session_manager:available")
	request(t, managers, http.MethodGet, "/settings/managers", nil, nil, http.StatusOK)
	request(t, managers, http.MethodGet, personal, nil, nil, http.StatusForbidden)
	request(t, list, http.MethodGet, personal, nil, nil, http.StatusForbidden)
	request(t, owner, http.MethodGet, "/settings/base", nil, nil, http.StatusOK, http.StatusNotFound)
	request(t, owner, http.MethodDelete, path, nil, nil, http.StatusOK, http.StatusNoContent)
	request(t, reader, http.MethodGet, personal, nil, nil, http.StatusUnauthorized)

	var team struct {
		ID string `json:"team_id"`
	}
	request(t, owner, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, http.StatusCreated)
	if team.ID == "" {
		t.Fatal("missing team")
	}
	cleanupAuthorizationResource(t, owner, "/teams/"+url.PathEscape(team.ID))
	target := "/settings/" + url.PathEscape(team.ID)
	t.Cleanup(func() { request(t, owner, http.MethodDelete, target, nil, nil, http.StatusOK, http.StatusNotFound) })
	member, _ := userFileToken(t, owner, team.ID, "settings:read", "settings:write", "settings:delete")
	request(t, member, http.MethodGet, "/settings/base", nil, nil, http.StatusForbidden)
	request(t, member, http.MethodGet, personal, nil, nil, http.StatusForbidden)
	data := map[string]any{}
	request(t, member, http.MethodPut, target, data, nil, http.StatusOK)
	tr := &userFileTransport{}
	transport := *member.HTTP
	transport.Transport = tr
	member.HTTP = &transport
	request(t, member, http.MethodGet, target, nil, nil, http.StatusOK)
	if tr.etag == "" {
		t.Fatal("missing settings revision")
	}
	request(t, member, http.MethodPut, target, data, nil, http.StatusOK)
	request(t, member, http.MethodPut, target, data, nil, http.StatusPreconditionFailed)
	request(t, member, http.MethodDelete, target, nil, nil, http.StatusPreconditionFailed)
	request(t, member, http.MethodGet, target, nil, nil, http.StatusOK)
	request(t, member, http.MethodDelete, target, nil, nil, http.StatusOK)
}
