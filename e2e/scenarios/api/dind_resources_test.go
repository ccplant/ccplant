//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

// TestDinDSidecarResources verifies resources on the docker-dind sidecar and,
// when expected values are supplied, the main agentapi container.
func TestDinDSidecarResources(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real Kubernetes session")
	}
	expected := make(map[string]string, 8)
	expectedEnv := map[string]string{
		"E2E_PARAM_AGENTAPI_CPU_REQUEST":    "agentapi.requests.cpu",
		"E2E_PARAM_DIND_CPU_REQUEST":        "docker-dind.requests.cpu",
		"E2E_PARAM_AGENTAPI_MEMORY_REQUEST": "agentapi.requests.memory",
		"E2E_PARAM_DIND_MEMORY_REQUEST":     "docker-dind.requests.memory",
		"E2E_PARAM_AGENTAPI_CPU_LIMIT":      "agentapi.limits.cpu",
		"E2E_PARAM_DIND_CPU_LIMIT":          "docker-dind.limits.cpu",
		"E2E_PARAM_AGENTAPI_MEMORY_LIMIT":   "agentapi.limits.memory",
		"E2E_PARAM_DIND_MEMORY_LIMIT":       "docker-dind.limits.memory",
	}
	for envName, resourceName := range expectedEnv {
		value := strings.TrimSpace(os.Getenv(envName))
		if value == "" {
			if strings.HasPrefix(resourceName, "agentapi.") {
				continue
			}
			t.Fatalf("%s is required", envName)
		}
		if value == "absent" {
			value = ""
		}
		expected[resourceName] = value
	}

	actual := inspectDinDSession(t)
	for name, want := range expected {
		if got := actual[name]; got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestDinDSidecarImage(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real Kubernetes session")
	}
	want := strings.TrimSpace(os.Getenv("E2E_PARAM_DIND_IMAGE"))
	if want == "" {
		t.Fatal("E2E_PARAM_DIND_IMAGE is required")
	}
	if got := inspectDinDSession(t)["docker-dind.image"]; got != want {
		t.Errorf("docker-dind image = %q, want %q", got, want)
	}
}

func inspectDinDSession(t *testing.T) map[string]string {
	t.Helper()
	namespace, runnerID := startDinDRunner(t)
	return sessionContainersForRunner(t, namespace, runnerID)
}

func startDinDRunner(t *testing.T) (string, string) {
	t.Helper()
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	namespace := strings.TrimSpace(os.Getenv("E2E_SESSION_MANAGER_NAMESPACE"))
	if pool == "" || namespace == "" {
		t.Fatal("E2E_PARAM_POOL and E2E_SESSION_MANAGER_NAMESPACE are required")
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
			"agent_type":  envOrDefault("E2E_PARAM_AGENT_TYPE", "pi"),
			"session_ttl": "10m",
			"docker":      map[string]any{"enabled": true},
		},
	}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if created.SessionID == "" {
		t.Fatal("start response did not contain session_id")
	}
	sessionPath := "/sessions/" + url.PathEscape(created.SessionID)
	t.Cleanup(func() {
		deleteAndWaitForNoRunnerOwner(t, c, sessionPath, created.SessionID, 2*time.Minute)
	})

	waitForSessionStatus(t, c, tag, created.SessionID, 4*time.Minute, "active", "running", "stable")
	runnerID := waitForDinDRunnerID(t, c, created.SessionID, pool, 90*time.Second)
	return namespace, runnerID
}

func waitForDinDRunnerID(t *testing.T, c *apitest.Client, sessionID, pool string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		owners := runnerOwners(t, c, sessionID)
		if len(owners) == 1 && owners[0].Status == "running" && owners[0].Pool == pool && owners[0].ID != "" {
			return owners[0].ID
		}
		if len(owners) > 1 {
			t.Fatalf("session %s has multiple runner owners: %+v", sessionID, owners)
		}
		if time.Now().Add(2 * time.Second).After(deadline) {
			t.Fatalf("session %s did not acquire one running runner in pool %s: %+v", sessionID, pool, owners)
		}
		time.Sleep(2 * time.Second)
	}
}

func sessionContainersForRunner(t *testing.T, namespace, runnerID string) map[string]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	serviceRaw, err := apitest.KubectlCommand(ctx, namespace, "get", "service", "-l", "agentapi.proxy/session-id="+runnerID, "-o", "json").Output()
	if err != nil {
		t.Fatalf("get runner service with E2E_KUBECTL: %v", err)
	}
	var services struct {
		Items []struct {
			Spec struct {
				Selector map[string]string `json:"selector"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(serviceRaw, &services); err != nil {
		t.Fatalf("decode runner service: %v", err)
	}
	if len(services.Items) != 1 {
		t.Fatalf("expected one service for runner %s, got %d", runnerID, len(services.Items))
	}
	podRaw, err := apitest.KubectlCommand(ctx, namespace, "get", "pods", "-o", "json").Output()
	if err != nil {
		t.Fatalf("get runner pods with E2E_KUBECTL: %v", err)
	}
	var pods struct {
		Items []struct {
			Metadata struct {
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Spec struct {
				Containers []struct {
					Name      string                       `json:"name"`
					Image     string                       `json:"image"`
					Resources map[string]map[string]string `json:"resources"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(podRaw, &pods); err != nil {
		t.Fatalf("decode runner pods: %v", err)
	}
	matching := pods.Items[:0]
	for _, pod := range pods.Items {
		matches := true
		for key, value := range services.Items[0].Spec.Selector {
			if pod.Metadata.Labels[key] != value {
				matches = false
				break
			}
		}
		if matches {
			matching = append(matching, pod)
		}
	}
	if len(matching) != 1 {
		t.Fatalf("runner %s service selector matched %d pods", runnerID, len(matching))
	}
	actual := make(map[string]string, 8)
	for _, container := range matching[0].Spec.Containers {
		if container.Name != "agentapi" && container.Name != "docker-dind" {
			continue
		}
		actual[container.Name+".image"] = container.Image
		for _, kind := range []string{"requests", "limits"} {
			for _, resource := range []string{"cpu", "memory"} {
				actual[container.Name+"."+kind+"."+resource] = container.Resources[kind][resource]
			}
		}
	}
	for _, name := range []string{"agentapi", "docker-dind"} {
		if _, ok := actual[name+".requests.cpu"]; !ok {
			t.Fatalf("runner %s pod has no %s container", runnerID, name)
		}
	}
	return actual
}
