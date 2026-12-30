//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

type runnerInventoryItem struct {
	ManagerID string `json:"manager_id"`
	ID        string `json:"id"`
	SessionID string `json:"session_id"`
	Status    string `json:"status"`
	Pool      string `json:"pool"`
}

// TestRunnerAllocationCoordination observes the composed SM-01/SM-02 result:
// one live allocation has exactly one runner owner and both records converge
// to running before the session is exposed as active.
func TestRunnerAllocationCoordination(t *testing.T) {
	runLiveAllocation(t, false)
}

func TestAllocationGrantBoundary(t *testing.T) {
	runLiveAllocation(t, true)
}

func runLiveAllocation(t *testing.T, checkGrants bool) {
	t.Helper()
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real Kubernetes session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the preview Session Manager pool")
	}

	c := client(t)
	tag := apitest.UniqueName()
	var created struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user",
		"tags":  map[string]string{"e2e_run": tag},
		"params": map[string]any{
			"pool":        pool,
			"agent_type":  envOrDefault("E2E_PARAM_AGENT_TYPE", "codex-acp"),
			"session_ttl": "15m",
			"docker":      map[string]any{"enabled": false},
		},
	}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if created.SessionID == "" {
		t.Fatal("start response did not contain session_id")
	}
	sessionPath := "/sessions/" + url.PathEscape(created.SessionID)
	deleted := false
	t.Cleanup(func() {
		if deleted {
			return
		}
		deleteAndWaitForNoRunnerOwner(t, c, sessionPath, created.SessionID, 2*time.Minute)
	})

	waitForSessionStatus(t, c, tag, created.SessionID, 4*time.Minute, "active", "running", "stable")
	waitForSingleRunningOwner(t, c, created.SessionID, pool, 90*time.Second)

	if checkGrants {
		owners := runnerOwners(t, c, created.SessionID)
		if len(owners) != 1 {
			t.Fatal("missing current runner")
		}
		checkAllocationBoundary(t, c, created.SessionID, owners[0].ID)
		current := runnerOwners(t, c, created.SessionID)
		if len(current) != 1 || current[0].ID != owners[0].ID || current[0].Status != "running" {
			t.Fatal("denied result changed allocation")
		}
	}
	deleteAndWaitForNoRunnerOwner(t, c, sessionPath, created.SessionID, 2*time.Minute)
	deleted = true
}

func runnerOwners(t *testing.T, c *apitest.Client, sessionID string) []runnerInventoryItem {
	t.Helper()
	var inventory struct {
		Runners []runnerInventoryItem `json:"session_runners"`
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	err := c.Do(ctx, http.MethodGet, "/admin/session-runners", nil, &inventory, http.StatusOK)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	owners := make([]runnerInventoryItem, 0, 1)
	for _, runner := range inventory.Runners {
		if runner.SessionID == sessionID {
			owners = append(owners, runner)
		}
	}
	return owners
}

func waitForSingleRunningOwner(t *testing.T, c *apitest.Client, sessionID, pool string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		owners := runnerOwners(t, c, sessionID)
		if len(owners) > 1 {
			t.Fatalf("session %s has multiple runner owners: %+v", sessionID, owners)
		}
		if len(owners) == 1 && owners[0].Status == "running" && owners[0].Pool == pool && owners[0].ID != "" {
			t.Logf("allocation converged to runner %s in running state", owners[0].ID)
			return
		}
		if time.Now().Add(2 * time.Second).After(deadline) {
			t.Fatalf("session %s did not converge to one running owner in pool %s: %+v", sessionID, pool, owners)
		}
		time.Sleep(2 * time.Second)
	}
}

func deleteAndWaitForNoRunnerOwner(t *testing.T, c *apitest.Client, sessionPath, sessionID string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		err := c.Do(ctx, http.MethodDelete, sessionPath, nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNotFound)
		cancel()
		if err != nil {
			t.Errorf("delete coordination test session: %v", err)
			return
		}
		owners := runnerOwners(t, c, sessionID)
		if len(owners) == 0 {
			return
		}
		if time.Now().Add(2 * time.Second).After(deadline) {
			t.Fatalf("deleted session %s still owns runners: %+v", sessionID, owners)
		}
		time.Sleep(2 * time.Second)
	}
}

func checkAllocationBoundary(t *testing.T, c *apitest.Client, session, owner string) {
	t.Helper()
	base := "/internal/session-runners/allocations/"
	result := map[string]any{"lease_id": "invalid", "generation": 1, "allocation_id": "wrong"}
	generic, _ := userFileToken(t, c, "", "session:read", "session:create")
	for _, caller := range []*apitest.Client{generic, c} {
		request(t, caller, http.MethodGet, base+"next?wait=0", nil, nil, http.StatusUnauthorized, http.StatusForbidden)
		for _, action := range []string{"ack", "fail"} {
			request(t, caller, http.MethodPost, base+url.PathEscape(session)+"/"+action, result, nil, http.StatusUnauthorized, http.StatusForbidden)
		}
	}
	name := "allocation-grant-" + apitest.UniqueName()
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
	cleanupAuthorizationResource(t, c, poolPath+"/suppliers/"+url.PathEscape(pending.Manager.ID))
	var registered struct {
		RunnerToken string `json:"runner_token"`
		Runner      struct {
			LastSeen time.Time `json:"last_seen"`
		} `json:"runner"`
	}
	managerRunnerRequest(t, c, enrolled.ConnectionToken, pending.Manager.ID, "", http.MethodPost,
		"/internal/session-runners/register", map[string]string{"runner_id": name, "pool": name}, &registered, http.StatusCreated)
	t.Cleanup(func() {
		request(t, c, http.MethodDelete, "/admin/session-runners/"+url.PathEscape(name)+"?manager_id="+url.QueryEscape(pending.Manager.ID)+"&force=true", nil, nil, http.StatusNoContent, http.StatusNotFound)
	})
	if enrolled.ConnectionToken == "" || registered.RunnerToken == "" {
		t.Fatal("missing test credentials")
	}
	// Neither a Manager nor a registered Runner token authorizes runtime persistence.
	persistence := "/internal" + managerPath + "/sessions/" + url.PathEscape(session)
	for _, caller := range []*apitest.Client{generic, c.WithBearer(enrolled.ConnectionToken), c.WithBearer(registered.RunnerToken)} {
		request(t, caller, http.MethodPut, persistence+"/managed-files?generation=1", map[string]any{"files": []any{}}, nil, http.StatusUnauthorized, http.StatusForbidden)
		for _, method := range []string{http.MethodPut, http.MethodGet} {
			request(t, caller, method, persistence+"/template-snapshots/tpl_fixture?generation=1", nil, nil, http.StatusUnauthorized, http.StatusForbidden)
		}
	}

	for _, credential := range []string{enrolled.ConnectionToken, registered.RunnerToken} {
		managerRunnerRequest(t, c, credential, "", owner, http.MethodGet, base+"next?wait=0", nil, nil, http.StatusUnauthorized, http.StatusForbidden)
	}
	for _, action := range []string{"ack", "fail"} {
		managerRunnerRequest(t, c, registered.RunnerToken, "", name, http.MethodPost, base+url.PathEscape(session)+"/"+action, result, nil, http.StatusConflict, http.StatusForbidden)
	}
}

// TestNativeThreeSessions holds all three sessions until all runtimes respond.
func TestNativeThreeSessions(t *testing.T) {
	pool, manager := os.Getenv("E2E_PARAM_POOL"), os.Getenv("E2E_PARAM_MANAGER_ID")
	profile := os.Getenv("E2E_PARAM_SESSION_PROFILE_ID")
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" || pool == "" || manager == "" || profile == "" {
		t.Fatal("set live_session=true, pool, manager_id and session_profile_id")
	}
	c := client(t)
	var inventory struct {
		Managers []struct {
			Online  bool `json:"online"`
			Manager struct {
				ID     string            `json:"id"`
				Labels map[string]string `json:"labels"`
			} `json:"manager"`
		} `json:"session_managers"`
	}
	request(t, c, http.MethodGet, "/session-pools/status", nil, &inventory, http.StatusOK)
	native := false
	for _, m := range inventory.Managers {
		if m.Manager.ID == manager && m.Online && m.Manager.Labels["type"] == "native" {
			native = true
		}
	}
	if !native {
		t.Fatal("expected an online native manager")
	}
	tag := apitest.UniqueName()
	var ids []string
	for range 3 {
		var created struct {
			SessionID string `json:"session_id"`
		}
		request(t, c, http.MethodPost, "/start", map[string]any{
			"scope": "user", "session_profile_id": profile, "tags": map[string]string{"e2e_run": tag},
			"params": map[string]any{"pool": pool, "session_ttl": "15m", "oneshot": false},
		}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
		id := created.SessionID
		if id == "" {
			t.Fatal("missing session ID")
		}
		ids = append(ids, id)
		t.Logf("created %s", id)
		t.Cleanup(func() { deleteAndWaitForNoRunnerOwner(t, c, "/sessions/"+url.PathEscape(id), id, time.Minute) })
	}
	deadline := time.Now().Add(4 * time.Minute)
	for _, id := range ids {
		waitForSessionStatus(t, c, tag, id, time.Until(deadline), "active", "running", "stable")
	}
	for {
		seen := map[string]bool{}
		for _, id := range ids {
			owners := runnerOwners(t, c, id)
			if len(owners) > 1 {
				t.Fatalf("multiple owners for %s", id)
			}
			if len(owners) == 0 || owners[0].Status != "running" {
				continue
			}
			r := owners[0]
			if r.ManagerID != manager || r.Pool != pool || r.ID == "" || seen[r.ID] {
				t.Fatalf("unexpected owner for %s: %+v", id, r)
			}
			var runtime struct {
				Status string `json:"status"`
			}
			err := c.Do(t.Context(), http.MethodGet, "/"+url.PathEscape(id)+"/status", nil, &runtime, http.StatusOK)
			if err == nil && (runtime.Status == "stable" || runtime.Status == "running") {
				seen[r.ID] = true
			}
		}
		if len(seen) == 3 {
			t.Logf("three responsive sessions on manager %s, runners %v", manager, seen)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d of 3 runtimes responded", len(seen))
		}
		time.Sleep(2 * time.Second)
	}
}
