//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestStorageGrant(t *testing.T) {
	c := client(t)
	var team struct {
		ID string `json:"team_id"`
	}
	request(t, c, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, http.StatusCreated)
	if team.ID == "" {
		t.Fatal("team missing")
	}
	cleanupAuthorizationResource(t, c, "/teams/"+url.PathEscape(team.ID))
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
	perms := []string{"storage:list", "storage:read", "storage:create", "storage:update", "storage:delete", "storage:file_list", "storage:file_put", "storage:file_read", "storage:file_delete"}
	owner, tokenPath := issue("", perms...)
	member, _ := issue(team.ID, perms...)
	create := func(actor *apitest.Client, scope string, teamID string) string {
		t.Helper()
		var storage storageNamespaceResource
		request(t, actor, http.MethodPost, "/storages", map[string]string{"name": apitest.UniqueName(), "kind": "object_snapshot", "scope": scope, "team_id": teamID}, &storage, http.StatusCreated)
		if storage.ID == "" {
			t.Fatal("storage missing")
		}
		path := "/storages/" + url.PathEscape(storage.ID)
		cleanupAuthorizationResource(t, c, path)
		return path
	}
	personal := create(owner, "user", "")
	shared := create(member, "team", team.ID)
	request(t, member, http.MethodGet, shared, nil, nil, http.StatusOK)
	request(t, owner, http.MethodPatch, personal, map[string]string{"name": apitest.UniqueName()}, nil, http.StatusOK)
	file := personal + "/files/a.txt"
	request(t, owner, http.MethodPut, file, []byte("sample"), nil, http.StatusOK)
	request(t, owner, http.MethodGet, file, nil, nil, http.StatusOK)
	request(t, owner, http.MethodGet, personal+"/files", nil, nil, http.StatusOK)
	request(t, generic, http.MethodGet, "/storages", nil, nil, http.StatusForbidden)
	request(t, generic, http.MethodPost, "/storages", map[string]string{"name": apitest.UniqueName(), "kind": "object_snapshot"}, nil, http.StatusForbidden)
	for _, denied := range []*apitest.Client{generic, member} {
		for _, path := range []string{personal, personal + "/files", file} {
			request(t, denied, http.MethodGet, path, nil, nil, http.StatusForbidden, http.StatusNotFound)
		}
		request(t, denied, http.MethodPut, file, []byte("blocked"), nil, http.StatusForbidden, http.StatusNotFound)
		request(t, denied, http.MethodDelete, personal, nil, nil, http.StatusForbidden, http.StatusNotFound)
	}
	var list struct {
		Storages []storageNamespaceResource `json:"storages"`
	}
	request(t, member, http.MethodGet, "/storages?scope=team&team_id="+url.QueryEscape(team.ID), nil, &list, http.StatusOK)
	if len(list.Storages) != 1 || "/storages/"+list.Storages[0].ID != shared {
		t.Fatal("unexpected team storage list")
	}
	start := map[string]any{"scope": "user", "params": map[string]any{"storages": []map[string]string{{"storage_id": personal[len("/storages/"):], "mount_path": "/home/agentapi/data"}}}}
	request(t, generic, http.MethodPost, "/start?dry_run=true", start, nil, http.StatusForbidden)
	request(t, owner, http.MethodDelete, file, nil, nil, http.StatusOK)
	request(t, owner, http.MethodPut, file, []byte("late"), nil, http.StatusConflict)
	request(t, member, http.MethodDelete, shared, nil, nil, http.StatusNoContent)
	request(t, c, http.MethodDelete, tokenPath, nil, nil, http.StatusNoContent)
	request(t, owner, http.MethodGet, personal, nil, nil, http.StatusUnauthorized)
}
