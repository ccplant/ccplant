//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestSessionRunnerAuthorization(t *testing.T) {
	owner := client(t)
	const inventory = "/admin/session-runners"
	generic, _ := userFileToken(t, owner, "", "session:read", "admin")
	ordinary, _ := userFileToken(t, owner, "", "session_runner:list")
	reader, revoke := userFileToken(t, owner, "", "admin", "session_runner:list")
	request(t, generic, http.MethodGet, inventory, nil, nil, http.StatusForbidden)
	request(t, ordinary, http.MethodGet, inventory, nil, nil, http.StatusForbidden)
	name := apitest.UniqueName()
	var pending struct {
		Manager struct {
			ID string `json:"id"`
		} `json:"manager"`
		Registration string `json:"registration_token"`
	}
	request(t, owner, http.MethodPost, "/session-managers/registration-tokens", map[string]string{"name": name, "scope": "user"}, &pending, http.StatusCreated)
	id := pending.Manager.ID
	if id == "" || pending.Registration == "" {
		t.Fatal("missing test manager")
	}
	cleanupAuthorizationResource(t, owner, "/session-managers/"+url.PathEscape(id))
	var enrolled struct {
		Connection string `json:"connection_token"`
	}
	request(t, owner, http.MethodPost, "/session-managers/enroll", map[string]string{"instance_id": name, "registration_token": pending.Registration}, &enrolled, http.StatusOK)
	if enrolled.Connection == "" {
		t.Fatal("missing manager credential")
	}
	pool := apitest.UniqueName()
	poolPath := "/session-pools/" + url.PathEscape(pool)
	request(t, owner, http.MethodPost, "/session-pools", map[string]string{"name": pool}, nil, http.StatusCreated)
	cleanupAuthorizationResource(t, owner, poolPath)
	supplier := poolPath + "/suppliers/" + url.PathEscape(id)
	request(t, owner, http.MethodPost, supplier, map[string]any{"enabled": true, "max_runners": 1}, nil, http.StatusCreated)
	cleanupAuthorizationResource(t, owner, supplier)
	rid := apitest.UniqueName()
	const register = "/internal/session-runners/register"
	input := map[string]string{"runner_id": rid, "pool": pool}
	managerRunnerRequest(t, owner, enrolled.Connection, apitest.UniqueName(), "", http.MethodPost, register, input, nil, http.StatusUnauthorized)
	managerRunnerRequest(t, owner, enrolled.Connection, id, "", http.MethodPost, register, map[string]string{"runner_id": rid, "pool": apitest.UniqueName()}, nil, http.StatusForbidden)
	var created struct {
		Credential string `json:"runner_token"`
	}
	managerRunnerRequest(t, owner, enrolled.Connection, id, "", http.MethodPost, register, input, &created, http.StatusCreated)
	target := inventory + "/" + url.PathEscape(rid)
	query := "?manager_id=" + url.QueryEscape(id)
	cleanupAuthorizationResource(t, owner, target+query+"&force=true")
	if created.Credential == "" {
		t.Fatal("missing runner credential")
	}
	managerRunnerRequest(t, owner, enrolled.Connection, id, "", http.MethodPost, register, input, nil, http.StatusConflict)
	var list struct {
		Rows []struct {
			ID      string `json:"id"`
			Manager string `json:"manager_id"`
			Pool    string `json:"pool"`
		} `json:"session_runners"`
	}
	request(t, reader, http.MethodGet, inventory, nil, &list, http.StatusOK)
	found := false
	for _, row := range list.Rows {
		if row.ID == rid && row.Manager == id && row.Pool == pool {
			found = true
		}
	}
	if !found {
		t.Fatal("registered runner missing from inventory")
	}
	request(t, reader, http.MethodDelete, target+query, nil, nil, http.StatusForbidden)
	request(t, owner, http.MethodDelete, target+"?manager_id="+url.QueryEscape(apitest.UniqueName())+"&force=true", nil, nil, http.StatusNotFound)
	request(t, generic, http.MethodGet, "/session-runners/"+rid+"/logs", nil, nil, http.StatusForbidden)
	request(t, owner, http.MethodGet, target+"/logs"+query+"&session_id="+url.QueryEscape(apitest.UniqueName()), nil, nil, http.StatusNotFound)
	const next = "/internal/session-runners/allocations/next?wait=0s"
	managerRunnerRequest(t, owner, enrolled.Connection, "", rid, http.MethodGet, next, nil, nil, http.StatusUnauthorized)
	// A valid runner reaches the synthetic offline manager's liveness gate.
	managerRunnerRequest(t, owner, created.Credential, "", rid, http.MethodGet, next, nil, nil, http.StatusServiceUnavailable)
	retire := "/internal/session-managers/" + url.PathEscape(id) + "/runners/" + url.PathEscape(rid) + "/retire"
	managerRunnerRequest(t, owner, enrolled.Connection, id, "", http.MethodPost, retire, nil, nil, http.StatusNoContent)
	managerRunnerRequest(t, owner, created.Credential, "", rid, http.MethodGet, next, nil, nil, http.StatusUnauthorized)
	managerRunnerRequest(t, owner, enrolled.Connection, id, "", http.MethodPost, register, input, nil, http.StatusConflict)
	t.Run("disabled supplier retires fresh idle runner", func(t *testing.T) {
		heartbeat := func() {
			managerRunnerRequest(t, owner, enrolled.Connection, id, "", http.MethodPost, "/internal/session-managers/"+url.PathEscape(id)+"/heartbeat", map[string]any{}, nil, http.StatusOK)
		}
		heartbeat()
		idle := apitest.UniqueName()
		var runner struct {
			Credential string `json:"runner_token"`
		}
		managerRunnerRequest(t, owner, enrolled.Connection, id, "", http.MethodPost, register, map[string]string{"runner_id": idle, "pool": pool}, &runner, http.StatusCreated)
		cleanupAuthorizationResource(t, owner, inventory+"/"+url.PathEscape(idle)+query+"&force=true")
		poll := func(want int) {
			t.Helper()
			managerRunnerRequest(t, owner, runner.Credential, "", idle, http.MethodGet, next, nil, nil, want)
		}
		poll(http.StatusNoContent)
		request(t, owner, http.MethodPatch, supplier, map[string]bool{"enabled": false}, nil, http.StatusOK)
		poll(http.StatusForbidden)
		heartbeat()
		poll(http.StatusUnauthorized)
	})
	request(t, owner, http.MethodDelete, revoke, nil, nil, http.StatusNoContent)
	request(t, reader, http.MethodGet, inventory, nil, nil, http.StatusUnauthorized)
}
