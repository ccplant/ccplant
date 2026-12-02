//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

// TestSessionRestartCoordination is the XSM-08 live composition contract.
// Each subtest owns and cleans its fixtures so a stale resource from one
// boundary cannot satisfy another boundary's observation.
func TestSessionRestartCoordination(t *testing.T) {
	requireRestartCoordinationPrerequisites(t)
	t.Run("checkpoint-settings-owner-revision", TestSessionRestartStateMachine)
	t.Run("suspend-resume-delete-terminal", TestSessionLifecycleStateMachine)
	t.Run("request-generation-owner-stale-completion", TestProvisionRequestStateMachine)
	t.Run("runtime-restart-id-readiness-exit", TestProvisionerServerStateMachine)
}

func requireRestartCoordinationPrerequisites(t *testing.T) {
	t.Helper()
	required := []string{
		"E2E_TARGET_API_URL",
		"E2E_SESSION_MANAGER_API_URL",
		"E2E_SESSION_MANAGER_API_TOKEN",
		"E2E_SESSION_MANAGER_NAMESPACE",
		"E2E_SESSION_MANAGER_PROVISIONER_TOKEN",
		"E2E_PROVISIONER_IMAGE",
		"E2E_PARAM_POOL",
	}
	for _, name := range required {
		if strings.TrimSpace(os.Getenv(name)) == "" {
			t.Fatalf("%s is required by api.session.restart-coordination", name)
		}
	}
	if !strings.EqualFold(strings.TrimSpace(os.Getenv("E2E_PARAM_LIVE_SESSION")), "true") {
		t.Fatal("E2E_PARAM_LIVE_SESSION=true is required by api.session.restart-coordination")
	}
	if backend := strings.ToLower(strings.TrimSpace(os.Getenv("E2E_PARAM_SESSION_MANAGER_PERSISTENCE_BACKEND"))); backend != "volume" {
		t.Fatalf("E2E_PARAM_SESSION_MANAGER_PERSISTENCE_BACKEND=%q is not checkpoint-capable; canonical preview install requires volume", backend)
	}
	if image := strings.TrimSpace(os.Getenv("E2E_PROVISIONER_IMAGE")); !strings.Contains(image, "@sha256:") {
		t.Fatal("E2E_PROVISIONER_IMAGE must use an immutable sha256 digest")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := apitest.KubectlCommand(ctx, os.Getenv("E2E_SESSION_MANAGER_NAMESPACE"), "get", "deployment", "-l", "app.kubernetes.io/component=session-manager", "-o", "json")
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("validate Session Manager persistence with E2E_KUBECTL: %v", err)
	}
	backend, err := checkpointBackendFromDeploymentJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	if backend != "volume" {
		t.Fatalf("deployed Session Manager persistence backend=%q is not checkpoint-capable", backend)
	}
}

func checkpointBackendFromDeploymentJSON(raw []byte) (string, error) {
	var deployments struct {
		Items []struct {
			Spec struct {
				Template struct {
					Spec struct {
						Containers []struct {
							Name string `json:"name"`
							Env  []struct {
								Name  string `json:"name"`
								Value string `json:"value"`
							} `json:"env"`
						} `json:"containers"`
					} `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &deployments); err != nil {
		return "", fmt.Errorf("decode Session Manager deployment: %w", err)
	}
	if len(deployments.Items) != 1 {
		return "", fmt.Errorf("expected exactly one Session Manager deployment, got %d", len(deployments.Items))
	}
	for _, container := range deployments.Items[0].Spec.Template.Spec.Containers {
		if container.Name != "session-manager" {
			continue
		}
		for _, env := range container.Env {
			if env.Name == "AGENTAPI_SESSION_PERSISTENCE_BACKEND" {
				return strings.ToLower(strings.TrimSpace(env.Value)), nil
			}
		}
	}
	return "", fmt.Errorf("Session Manager deployment does not declare AGENTAPI_SESSION_PERSISTENCE_BACKEND")
}
