//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestScheduleAuthorization(t *testing.T) {
	owner := client(t)
	var team struct {
		ID string `json:"team_id"`
	}
	request(t, owner, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, http.StatusCreated)
	if team.ID == "" {
		t.Fatal("missing team")
	}
	cleanupAuthorizationResource(t, owner, "/teams/"+url.PathEscape(team.ID))
	generic, _ := userFileToken(t, owner, "", "session:read", "session:create")
	reader, revoke := userFileToken(t, owner, "", "schedule:read")
	editor, _ := userFileToken(t, owner, "", "schedule:update")
	service, _ := userFileToken(t, owner, team.ID, "schedule:create_team", "schedule:read", "schedule:trigger", "schedule:update", "schedule:delete")
	creator, _ := userFileToken(t, owner, "", "schedule:create")
	body := map[string]any{"name": apitest.UniqueName(), "scheduled_at": time.Now().UTC().Add(time.Hour), "status": "paused", "session_config": map[string]any{"environment": map[string]string{"CHECK": "fixture"}}}
	var item struct {
		ID      string `json:"id"`
		Version int    `json:"config_version"`
		Config  struct {
			Keys []string          `json:"environment_keys"`
			Env  map[string]string `json:"environment"`
		} `json:"session_config"`
	}
	var created scheduleState
	request(t, service, http.MethodPost, "/schedules", body, &created, 201)
	if created.ID == "" {
		t.Fatal("missing team schedule")
	}
	teamPath := "/schedules/" + url.PathEscape(created.ID)
	t.Cleanup(func() { request(t, owner, http.MethodDelete, teamPath, nil, nil, 200, 404) })
	request(t, service, http.MethodGet, teamPath, nil, nil, 200)
	request(t, owner, http.MethodGet, teamPath, nil, nil, 200)
	request(t, generic, http.MethodPost, "/schedules", body, nil, 403)
	request(t, creator, http.MethodPost, "/schedules", body, &item, 201)
	if item.ID == "" {
		t.Fatal("missing schedule")
	}
	path := "/schedules/" + url.PathEscape(item.ID)
	t.Cleanup(func() { request(t, owner, http.MethodDelete, path, nil, nil, 200, 404) })
	request(t, reader, http.MethodGet, path, nil, &item, 200)
	if item.Version != 1 || len(item.Config.Env) != 0 || len(item.Config.Keys) != 1 {
		t.Fatal("invalid public schedule")
	}
	denied := func(c *apitest.Client, want ...int) {
		t.Helper()
		request(t, c, http.MethodGet, path, nil, nil, want...)
		request(t, c, http.MethodPut, path, body, nil, want...)
		request(t, c, http.MethodPost, path+"/trigger", nil, nil, want...)
		request(t, c, http.MethodDelete, path, nil, nil, want...)
	}
	denied(generic, http.StatusForbidden)
	// The tenant filter may hide a foreign row before handler authorization.
	denied(service, http.StatusForbidden, http.StatusNotFound)
	request(t, owner, http.MethodGet, path, nil, nil, http.StatusOK)
	request(t, reader, http.MethodGet, "/schedules", nil, nil, 403)
	update := map[string]any{"expected_version": 1, "session_config": map[string]any{"params": map[string]string{"message": "prompt"}}}
	request(t, editor, http.MethodPut, path, update, &item, 200)
	if item.Version != 2 || len(item.Config.Keys) != 1 {
		t.Fatal("configuration was lost")
	}
	request(t, editor, http.MethodPut, path, update, nil, 409)
	request(t, editor, http.MethodPut, path, map[string]any{"session_config": map[string]string{"session_profile_id": apitest.UniqueName()}}, nil, 403)
	request(t, owner, http.MethodDelete, revoke, nil, nil, 204)
	request(t, reader, http.MethodGet, path, nil, nil, 401)
}
