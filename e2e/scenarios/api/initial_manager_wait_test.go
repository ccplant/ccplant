//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

// The fixture sends one heartbeat and then goes offline without polling.
// No live manager or existing pool is modified.
func TestInitialManagerWaitRecovery(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true for the isolated pool fixture")
	}
	c := client(t)
	name := apitest.UniqueName()
	var reg struct {
		Manager struct {
			ID string `json:"id"`
		} `json:"manager"`
		Token string `json:"registration_token"`
	}
	request(t, c, http.MethodPost, "/session-managers/registration-tokens", map[string]string{"name": name, "scope": "user"}, &reg, http.StatusCreated)
	if reg.Manager.ID == "" {
		t.Fatal("missing manager ID")
	}
	id := url.PathEscape(reg.Manager.ID)
	cleanup := func(path string) {
		t.Cleanup(func() { request(t, c, http.MethodDelete, path, nil, nil, http.StatusNoContent, http.StatusNotFound) })
	}
	cleanup("/session-managers/" + id)
	var enrolled struct {
		Token string `json:"connection_token"`
	}
	request(t, c, http.MethodPost, "/session-managers/enroll", map[string]any{"instance_id": name, "registration_token": reg.Token, "capabilities": []string{"runner_claim_v1", "direct_session_runtime_v1"}}, &enrolled, http.StatusOK)
	request(t, c, http.MethodPost, "/session-pools", map[string]string{"name": name}, nil, http.StatusCreated)
	pool := "/session-pools/" + name
	cleanup(pool)
	supplier := pool + "/suppliers/" + id
	request(t, c, http.MethodPost, supplier, map[string]any{"enabled": true, "min_idle": 0, "max_runners": 1}, nil, http.StatusCreated)
	cleanup(supplier)
	managerRunnerRequest(t, c, enrolled.Token, reg.Manager.ID, "", http.MethodPost, "/internal/session-managers/"+id+"/heartbeat", map[string]any{}, nil, http.StatusOK)
	var created struct {
		ID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{"scope": "user", "tags": map[string]string{"e2e_run": name}, "params": map[string]any{"pool": name, "agent_type": "pi", "docker": map[string]bool{"enabled": false}}}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if created.ID == "" {
		t.Fatal("missing session ID")
	}
	t.Cleanup(func() {
		request(t, c, http.MethodDelete, "/sessions/"+url.PathEscape(created.ID), nil, nil, http.StatusOK, http.StatusNoContent)
		waitForSessionDeletion(t, c, name, created.ID, 30*time.Second)
	})
	type session struct {
		ID       string    `json:"session_id"`
		Status   string    `json:"status"`
		Deadline time.Time `json:"claim_deadline"`
		Message  string    `json:"error_message"`
	}
	read := func() session {
		var out struct {
			Sessions []session `json:"sessions"`
		}
		request(t, c, http.MethodGet, "/search?scope=user&tag.e2e_run="+name, nil, &out, http.StatusOK)
		for _, s := range out.Sessions {
			if s.ID == created.ID {
				return s
			}
		}
		t.Fatal("fixture session missing")
		return session{}
	}
	waitForSessionStatus(t, c, name, created.ID, 30*time.Second, "creating")
	waiting := read()
	if waiting.Status != "creating" || waiting.Message == "" || !waiting.Deadline.After(time.Now()) || waiting.Deadline.After(time.Now().Add(16*time.Minute)) {
		t.Fatal("missing or invalid initial wait deadline or reason")
	}
	for time.Now().Before(waiting.Deadline.Add(6 * time.Minute)) {
		time.Sleep(15 * time.Second)
		s := read()
		if s.Status == "timeout" {
			if time.Now().Before(waiting.Deadline) || !strings.Contains(s.Message, "再試行") {
				t.Fatal("premature timeout or missing retry guidance")
			}
			return
		}
		if s.Status != "creating" || !s.Deadline.Equal(waiting.Deadline) {
			t.Fatalf("unexpected change during manager outage: %s", s.Status)
		}
	}
	t.Fatal("session remained queued beyond the reconciliation interval")
}
