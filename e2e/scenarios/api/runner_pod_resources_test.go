//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestRunnerPodResources(t *testing.T) {
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real Kubernetes session")
	}
	pool := os.Getenv("E2E_PARAM_POOL")
	namespace := os.Getenv("E2E_PARAM_MANAGER_NAMESPACE")
	if pool == "" || namespace == "" {
		t.Fatal("pool and manager_namespace are required")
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
			"pool": pool, "agent_type": "pi", "session_ttl": "10m",
		},
	}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if created.SessionID == "" {
		t.Fatal("start response did not contain session_id")
	}
	t.Cleanup(func() {
		deleteAndWaitForNoRunnerOwner(t, c, "/sessions/"+url.PathEscape(created.SessionID), created.SessionID, 2*time.Minute)
	})

	status := waitForSessionStatus(t, c, tag, created.SessionID, 3*time.Minute, "active", "running", "stable", "error", "failed")
	if status == "error" || status == "failed" {
		t.Fatalf("session reached %s before becoming ready", status)
	}
	runnerID := waitForDinDRunnerID(t, c, created.SessionID, pool, 30*time.Second)
	pod := networkSandboxPodName(t, namespace, runnerID)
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
		"requests": {"cpu": "250m", "memory": "1Gi"},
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
