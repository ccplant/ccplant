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
	ID        string `json:"id"`
	SessionID string `json:"session_id"`
	Status    string `json:"status"`
	Pool      string `json:"pool"`
}

// TestRunnerAllocationCoordination observes the composed SM-01/SM-02 result:
// one live allocation has exactly one runner owner and both records converge
// to running before the session is exposed as active.
func TestRunnerAllocationCoordination(t *testing.T) {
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
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, sessionPath, nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNotFound); err != nil {
			t.Errorf("delete coordination test session: %v", err)
		}
	})

	waitForSessionStatus(t, c, tag, created.SessionID, 4*time.Minute, "active", "running", "stable")
	waitForSingleRunningOwner(t, c, created.SessionID, pool, 90*time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	err := c.Do(ctx, http.MethodDelete, sessionPath, nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNotFound)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	deleted = true
	waitForNoRunnerOwner(t, c, created.SessionID, 2*time.Minute)
}

func runnerOwners(t *testing.T, c *apitest.Client, sessionID string) []runnerInventoryItem {
	t.Helper()
	var inventory struct {
		Runners []runnerInventoryItem `json:"session_runners"`
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	err := c.Do(ctx, http.MethodGet, "/admin/session-runners?scope=system", nil, &inventory, http.StatusOK)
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

func waitForNoRunnerOwner(t *testing.T, c *apitest.Client, sessionID string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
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
