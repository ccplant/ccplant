//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestRunnerLivenessWrites(t *testing.T) {
	c := client(t)
	name := "runner-liveness-" + apitest.UniqueName()
	var pending struct {
		Manager struct {
			ID string `json:"id"`
		} `json:"manager"`
		RegistrationToken string `json:"registration_token"`
	}
	request(t, c, http.MethodPost, "/session-managers/registration-tokens", map[string]string{
		"name": name, "scope": "user",
	}, &pending, http.StatusCreated)
	managerPath := "/session-managers/" + url.PathEscape(pending.Manager.ID)
	t.Cleanup(func() {
		request(t, c, http.MethodDelete, managerPath, nil, nil, http.StatusNoContent, http.StatusNotFound)
	})
	var enrolled struct {
		ConnectionToken string `json:"connection_token"`
	}
	request(t, c, http.MethodPost, "/session-managers/enroll", map[string]string{
		"instance_id": name, "registration_token": pending.RegistrationToken,
	}, &enrolled, http.StatusOK)

	poolPath := "/session-pools/" + url.PathEscape(name)
	request(t, c, http.MethodPost, "/session-pools", map[string]string{"name": name}, nil, http.StatusCreated)
	t.Cleanup(func() {
		request(t, c, http.MethodDelete, poolPath, nil, nil, http.StatusNoContent, http.StatusNotFound)
	})
	request(t, c, http.MethodPost, poolPath+"/suppliers/"+url.PathEscape(pending.Manager.ID), map[string]any{
		"min_idle": 0, "max_runners": 1, "enabled": true,
	}, nil, http.StatusCreated)
	var registered struct {
		RunnerToken string `json:"runner_token"`
		Runner      struct {
			LastSeen time.Time `json:"last_seen"`
		} `json:"runner"`
	}
	managerRunnerRequest(t, c, enrolled.ConnectionToken, pending.Manager.ID, "", http.MethodPost,
		"/internal/session-runners/register", map[string]string{"runner_id": name, "pool": name}, &registered, http.StatusCreated)
	t.Cleanup(func() {
		request(t, c, http.MethodDelete, "/admin/session-runners/"+url.PathEscape(name)+"?manager_id="+url.QueryEscape(pending.Manager.ID),
			nil, nil, http.StatusNoContent, http.StatusNotFound)
	})

	heartbeat := func() {
		managerRunnerRequest(t, c, enrolled.ConnectionToken, pending.Manager.ID, "", http.MethodPost,
			"/internal"+managerPath+"/heartbeat", map[string]any{"local_runner_ids": []string{name}}, nil, http.StatusOK)
	}
	poll := func() {
		managerRunnerRequest(t, c, registered.RunnerToken, "", name, http.MethodGet,
			"/internal/session-runners/allocations/next?wait=0", nil, nil, http.StatusNoContent)
	}
	lastSeen := func() time.Time {
		var inventory struct {
			Runners []struct {
				ID       string    `json:"id"`
				LastSeen time.Time `json:"last_seen"`
			} `json:"session_runners"`
		}
		request(t, c, http.MethodGet, "/admin/session-runners", nil, &inventory, http.StatusOK)
		for _, runner := range inventory.Runners {
			if runner.ID == name {
				return runner.LastSeen
			}
		}
		t.Fatal("temporary runner is missing from inventory")
		return time.Time{}
	}

	initial := registered.Runner.LastSeen
	if initial.IsZero() {
		t.Fatal("registration did not initialize last_seen")
	}
	heartbeat()
	poll()
	poll()
	if got := lastSeen(); !got.Equal(initial) {
		t.Fatalf("immediate polls changed last_seen from %v to %v", initial, got)
	}

	timer := time.NewTimer(time.Minute)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}

	heartbeat()
	poll()
	refreshed := lastSeen()
	if !refreshed.After(initial) {
		t.Fatal("poll did not refresh last_seen after one minute")
	}
	poll()
	if got := lastSeen(); !got.Equal(refreshed) {
		t.Fatalf("immediate poll changed last_seen from %v to %v", refreshed, got)
	}
}
