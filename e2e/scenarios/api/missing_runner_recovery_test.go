//go:build e2e

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

// TestMissingRunnerRecovery verifies that an acknowledged runtime which never
// appears in manager inventory is requeued and its old runner registration is
// hidden behind a draining tombstone instead of accumulating indefinitely.
func TestMissingRunnerRecovery(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to create a runner allocation")
	}
	managerID := strings.TrimSpace(os.Getenv("E2E_PARAM_MANAGER_ID"))
	managerToken := strings.TrimSpace(os.Getenv("E2E_SESSION_MANAGER_CONNECTION_TOKEN"))
	if managerID == "" || managerToken == "" {
		t.Fatal("E2E_PARAM_MANAGER_ID and E2E_SESSION_MANAGER_CONNECTION_TOKEN are required")
	}

	c := client(t)
	tag := apitest.UniqueName()
	pool := "missing-runner-" + tag
	runnerID := "missing-" + tag

	request(t, c, http.MethodPost, "/session-pools", map[string]any{"name": pool}, nil, http.StatusCreated)
	t.Cleanup(func() {
		request(t, c, http.MethodDelete, "/session-pools/"+url.PathEscape(pool), nil, nil, http.StatusNoContent, http.StatusNotFound)
	})
	request(t, c, http.MethodPost, "/session-pools/"+url.PathEscape(pool)+"/suppliers/"+url.PathEscape(managerID), map[string]any{
		"pool": pool, "min_idle": 0, "max_runners": 1, "enabled": true,
	}, nil, http.StatusCreated)

	var registration struct {
		RunnerToken string `json:"runner_token"`
	}
	managerRunnerRequest(t, c, managerToken, managerID, "", http.MethodPost, "/internal/session-runners/register", map[string]any{
		"runner_id": runnerID, "pool": pool,
	}, &registration, http.StatusCreated)
	if registration.RunnerToken == "" {
		t.Fatal("runner registration did not return a token")
	}
	t.Cleanup(func() {
		path := "/admin/session-runners/" + url.PathEscape(runnerID) + "?manager_id=" + url.QueryEscape(managerID)
		request(t, c, http.MethodDelete, path, nil, nil, http.StatusNoContent, http.StatusNotFound)
	})

	var started struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user",
		"tags":  map[string]string{"e2e_run": tag},
		"params": map[string]any{
			"pool": pool, "agent_type": "pi", "session_ttl": "15m", "docker": map[string]any{"enabled": false},
		},
	}, &started, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if started.SessionID == "" {
		t.Fatal("start response did not contain session_id")
	}
	sessionID := started.SessionID
	t.Cleanup(func() {
		deleteAndWaitForNoRunnerOwner(t, c, "/sessions/"+url.PathEscape(sessionID), sessionID, 45*time.Second)
		waitForSessionDeletion(t, c, tag, sessionID, 30*time.Second)
	})

	var claim struct {
		LeaseID    string `json:"lease_id"`
		Allocation struct {
			AllocationID string `json:"allocation_id"`
			Generation   int64  `json:"generation"`
			SessionID    string `json:"session_id"`
		} `json:"allocation"`
	}
	managerRunnerRequest(t, c, registration.RunnerToken, "", runnerID, http.MethodGet, "/internal/session-runners/allocations/next?wait=20s", nil, &claim, http.StatusOK)
	if claim.Allocation.Generation <= 0 || claim.Allocation.AllocationID == "" || claim.LeaseID == "" || claim.Allocation.SessionID != sessionID {
		t.Fatalf("runner did not claim the expected session: got session=%q", claim.Allocation.SessionID)
	}
	path := "/internal/session-runners/allocations/" + url.PathEscape(sessionID)
	result := func(action string, id string, gen int64, lease string, code int) {
		t.Helper()
		managerRunnerRequest(t, c, registration.RunnerToken, "", runnerID, http.MethodPost, path+"/"+action, map[string]any{
			"lease_id": lease, "allocation_id": id, "generation": gen}, nil, code)
	}
	first := claim
	for _, action := range []string{"ack", "fail"} {
		result(action, first.Allocation.AllocationID+"-other", first.Allocation.Generation, first.LeaseID, http.StatusConflict)
		result(action, first.Allocation.AllocationID, first.Allocation.Generation+1, first.LeaseID, http.StatusConflict)
	}
	result("fail", first.Allocation.AllocationID, first.Allocation.Generation, first.LeaseID, http.StatusOK)
	managerRunnerRequest(t, c, registration.RunnerToken, "", runnerID, http.MethodGet, "/internal/session-runners/allocations/next?wait=20s", nil, &claim, http.StatusOK)
	if first.Allocation.AllocationID != claim.Allocation.AllocationID || claim.Allocation.SessionID != sessionID || first.Allocation.Generation >= claim.Allocation.Generation || first.LeaseID == claim.LeaseID {
		t.Fatal("retry did not rotate lease and generation")
	}
	result("ack", first.Allocation.AllocationID, first.Allocation.Generation, first.LeaseID, http.StatusConflict)
	result("ack", claim.Allocation.AllocationID, claim.Allocation.Generation, claim.LeaseID, http.StatusOK)
	deadline := time.Now().Add(3 * time.Minute)
	for {
		if !runnerInventoryContains(t, c, runnerID) {
			t.Logf("missing runner %s was fenced from active inventory", runnerID)
			break
		}
		if time.Now().Add(2 * time.Second).After(deadline) {
			t.Fatalf("missing runner %s remained visible after allocation recovery", runnerID)
		}
		time.Sleep(2 * time.Second)
	}
	// Fencing precedes reassignment. Deleting during that gap can race the
	// replacement claim and leave the new workload attached to the pool.
	waitForSingleRunningOwner(t, c, sessionID, pool, time.Until(deadline))
	if runnerInventoryContains(t, c, runnerID) {
		t.Fatal("fenced runner returned to active inventory after reassignment")
	}
}

func runnerInventoryContains(t *testing.T, c *apitest.Client, runnerID string) bool {
	t.Helper()
	var inventory struct {
		Runners []runnerInventoryItem `json:"session_runners"`
	}
	request(t, c, http.MethodGet, "/admin/session-runners", nil, &inventory, http.StatusOK)
	for _, runner := range inventory.Runners {
		if runner.ID == runnerID {
			return true
		}
	}
	return false
}

func managerRunnerRequest(t *testing.T, c *apitest.Client, token, managerID, runnerID, method, path string, input, output any, want ...int) {
	t.Helper()
	var body io.Reader
	if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil {
			t.Fatal("encode manager/runner request")
		}
		body = bytes.NewReader(encoded)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		t.Fatal("create manager/runner request")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if managerID != "" {
		req.Header.Set("X-Session-Manager-ID", managerID)
	}
	if runnerID != "" {
		req.Header.Set("X-Session-Runner-ID", runnerID)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		t.Fatalf("%s manager/runner request failed", method)
	}
	defer resp.Body.Close()
	for _, status := range want {
		if resp.StatusCode == status {
			if output != nil && json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(output) != nil {
				t.Fatal("decode manager/runner response")
			}
			return
		}
	}
	t.Fatalf("%s manager/runner request returned HTTP %d; expected %v", method, resp.StatusCode, want)
}
