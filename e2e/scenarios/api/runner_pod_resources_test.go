//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestRunnerPodResources(t *testing.T) {
	namespace, pod := startRunnerPodForInspection(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	raw, err := apitest.KubectlCommand(ctx, namespace, "get", "pod", pod, "-o", "jsonpath={.spec.resources}").Output()
	if err != nil {
		t.Fatalf("read Pod spec.resources: %v", err)
	}
	if len(raw) == 0 {
		t.Fatal("runner Pod has no spec.resources")
	}
	var got map[string]map[string]string
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode Pod spec.resources: %v", err)
	}
	want := map[string]map[string]string{
		"requests": {"cpu": "500m", "memory": "1Gi"},
		"limits":   {"cpu": "2", "memory": "4Gi"},
	}
	for kind, resources := range want {
		for name, quantity := range resources {
			if got[kind][name] != quantity {
				t.Errorf("spec.resources.%s.%s = %q, want %q", kind, name, got[kind][name], quantity)
			}
		}
	}
}

func startRunnerPodForInspection(t *testing.T) (string, string) {
	t.Helper()
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real Kubernetes session")
	}
	pool := os.Getenv("E2E_PARAM_POOL")
	namespace := os.Getenv("E2E_PARAM_MANAGER_NAMESPACE")
	teamID := os.Getenv("E2E_PARAM_TEAM_ID")
	if pool == "" || namespace == "" || teamID == "" {
		t.Fatal("pool, manager_namespace and team_id are required")
	}

	c := client(t)
	tag := apitest.UniqueName()
	var created struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "team", "team_id": teamID,
		"tags": map[string]string{"e2e_run": tag},
		"params": map[string]any{
			"pool": pool, "agent_type": "pi", "session_ttl": "10m",
		},
	}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if created.SessionID == "" {
		t.Fatal("start response did not contain session_id")
	}
	t.Cleanup(func() {
		request(t, c, http.MethodDelete, "/sessions/"+url.PathEscape(created.SessionID), nil, nil,
			http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound)
	})

	waitForTeamSessionStatus(t, c, teamID, tag, created.SessionID, 3*time.Minute, "active", "running", "stable")
	var status struct {
		Managers []struct {
			Pools  []string `json:"pools"`
			Online bool     `json:"online"`
			Status struct {
				UsedRunnerIDs []string `json:"used_runner_ids"`
			} `json:"status"`
		} `json:"session_managers"`
	}
	request(t, c, http.MethodGet, "/session-pools/status", nil, &status, http.StatusOK)
	var runners []string
	for _, manager := range status.Managers {
		if manager.Online && slices.Contains(manager.Pools, pool) {
			runners = append(runners, manager.Status.UsedRunnerIDs...)
		}
	}
	if len(runners) != 1 {
		t.Fatalf("expected one allocated runner in the preview pool, got %v", runners)
	}
	return namespace, networkSandboxPodName(t, namespace, runners[0])
}
