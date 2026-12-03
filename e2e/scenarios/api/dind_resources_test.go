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

// TestDinDSidecarResources proves that the Session Manager's configured DinD
// requests and limits reach the docker-dind container in a real session.
func TestDinDSidecarResources(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real Kubernetes session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	namespace := strings.TrimSpace(os.Getenv("E2E_SESSION_MANAGER_NAMESPACE"))
	if pool == "" || namespace == "" {
		t.Fatal("E2E_PARAM_POOL and E2E_SESSION_MANAGER_NAMESPACE are required")
	}
	expected := make(map[string]string, 4)
	expectedEnv := map[string]string{
		"E2E_PARAM_DIND_CPU_REQUEST":    "requests.cpu",
		"E2E_PARAM_DIND_MEMORY_REQUEST": "requests.memory",
		"E2E_PARAM_DIND_CPU_LIMIT":      "limits.cpu",
		"E2E_PARAM_DIND_MEMORY_LIMIT":   "limits.memory",
	}
	for envName, resourceName := range expectedEnv {
		value := strings.TrimSpace(os.Getenv(envName))
		if value == "" {
			t.Fatalf("%s is required", envName)
		}
		expected[resourceName] = value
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
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, sessionPath, nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNotFound); err != nil {
			t.Errorf("cleanup DinD resource test session: %v", err)
		}
	})

	waitForSessionStatus(t, c, tag, created.SessionID, 4*time.Minute, "active", "running", "stable")
	actual := dindResourcesForSession(t, namespace, created.SessionID)
	for name, want := range expected {
		if got := actual[name]; got != want {
			t.Errorf("docker-dind %s = %q, want %q", name, got, want)
		}
	}
}

func dindResourcesForSession(t *testing.T, namespace, sessionID string) map[string]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := apitest.KubectlCommand(ctx, namespace, "get", "deployment", "-l", "agentapi.proxy/session-id="+sessionID, "-o", "json")
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("get session deployment with E2E_KUBECTL: %v", err)
	}
	var deployments struct {
		Items []struct {
			Spec struct {
				Template struct {
					Spec struct {
						Containers []struct {
							Name      string                       `json:"name"`
							Resources map[string]map[string]string `json:"resources"`
						} `json:"containers"`
					} `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &deployments); err != nil {
		t.Fatalf("decode session deployment: %v", err)
	}
	if len(deployments.Items) != 1 {
		t.Fatalf("expected one deployment for session %s, got %d", sessionID, len(deployments.Items))
	}
	for _, container := range deployments.Items[0].Spec.Template.Spec.Containers {
		if container.Name != "docker-dind" {
			continue
		}
		return map[string]string{
			"requests.cpu":    container.Resources["requests"]["cpu"],
			"requests.memory": container.Resources["requests"]["memory"],
			"limits.cpu":      container.Resources["limits"]["cpu"],
			"limits.memory":   container.Resources["limits"]["memory"],
		}
	}
	t.Fatalf("session %s deployment has no docker-dind container", sessionID)
	return nil
}
