//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

// TestRunnerExtraContainers verifies that chart-provided sidecars and volumes
// reach real runner Pods without being attached to the Session Manager Pod.
func TestRunnerExtraContainers(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real Kubernetes session")
	}
	namespace := requiredExtraContainerEnv(t, "E2E_SESSION_MANAGER_NAMESPACE")
	pool := requiredExtraContainerEnv(t, "E2E_PARAM_POOL")
	sidecarName := requiredExtraContainerEnv(t, "E2E_PARAM_SIDECAR_NAME")
	volumeName := requiredExtraContainerEnv(t, "E2E_PARAM_VOLUME_NAME")
	configMapName := requiredExtraContainerEnv(t, "E2E_PARAM_CONFIGMAP_NAME")
	mountPath := requiredExtraContainerEnv(t, "E2E_PARAM_MOUNT_PATH")
	mountedFile := requiredExtraContainerEnv(t, "E2E_PARAM_MOUNTED_FILE")

	assertManagerHasNoRunnerExtras(t, namespace, sidecarName, volumeName)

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
	pod := runnerExtraContainerPod(t, namespace, runnerID)
	if err := verifyRunnerExtras(pod, sidecarName, volumeName, configMapName, mountPath); err != nil {
		t.Fatal(err)
	}
	if output, err := apitest.KubectlCommand(t.Context(), namespace, "exec", pod.Metadata.Name, "-c", sidecarName, "--", "test", "-f", mountedFile).CombinedOutput(); err != nil {
		t.Fatalf("ConfigMap file %s is not mounted in runner sidecar %s: %v: %s", mountedFile, sidecarName, err, strings.TrimSpace(string(output)))
	}
}

func requiredExtraContainerEnv(t *testing.T, name string) string {
	t.Helper()
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		t.Fatalf("%s is required", name)
	}
	return value
}

func assertManagerHasNoRunnerExtras(t *testing.T, namespace, sidecarName, volumeName string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	raw, err := apitest.KubectlCommand(ctx, namespace, "get", "deployment", "-l", "app.kubernetes.io/component=session-manager", "-o", "json").Output()
	if err != nil {
		t.Fatalf("get Session Manager deployment: %v", err)
	}
	var deployments struct {
		Items []struct {
			Spec struct {
				Template struct {
					Spec struct {
						Containers []struct {
							Name string `json:"name"`
						} `json:"containers"`
						Volumes []struct {
							Name string `json:"name"`
						} `json:"volumes"`
					} `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &deployments); err != nil {
		t.Fatalf("decode Session Manager deployment: %v", err)
	}
	if len(deployments.Items) != 1 {
		t.Fatalf("expected exactly one Session Manager deployment, got %d", len(deployments.Items))
	}
	for _, container := range deployments.Items[0].Spec.Template.Spec.Containers {
		if container.Name == sidecarName {
			t.Fatalf("runner sidecar %q is attached to the Session Manager Deployment", sidecarName)
		}
	}
	for _, volume := range deployments.Items[0].Spec.Template.Spec.Volumes {
		if volume.Name == volumeName {
			t.Fatalf("runner volume %q is attached to the Session Manager Deployment", volumeName)
		}
	}
}

type extraContainerPod struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Containers []struct {
			Name         string `json:"name"`
			VolumeMounts []struct {
				Name      string `json:"name"`
				MountPath string `json:"mountPath"`
				ReadOnly  bool   `json:"readOnly"`
			} `json:"volumeMounts"`
		} `json:"containers"`
		Volumes []struct {
			Name      string `json:"name"`
			ConfigMap *struct {
				Name string `json:"name"`
			} `json:"configMap"`
		} `json:"volumes"`
	} `json:"spec"`
	Status struct {
		ContainerStatuses []struct {
			Name  string `json:"name"`
			Ready bool   `json:"ready"`
		} `json:"containerStatuses"`
	} `json:"status"`
}

func runnerExtraContainerPod(t *testing.T, namespace, runnerID string) extraContainerPod {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	raw, err := apitest.KubectlCommand(ctx, namespace, "get", "pods", "-l", "agentapi.proxy/session-id="+runnerID, "-o", "json").Output()
	if err != nil {
		t.Fatalf("get runner pod: %v", err)
	}
	var list struct {
		Items []extraContainerPod `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("decode runner pods: %v", err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("runner %s matched %d pods, want 1", runnerID, len(list.Items))
	}
	return list.Items[0]
}

func verifyRunnerExtras(pod extraContainerPod, sidecarName, volumeName, configMapName, mountPath string) error {
	foundVolume := false
	for _, volume := range pod.Spec.Volumes {
		if volume.Name == volumeName && volume.ConfigMap != nil && volume.ConfigMap.Name == configMapName {
			foundVolume = true
			break
		}
	}
	if !foundVolume {
		return fmt.Errorf("runner volume %q does not reference ConfigMap %q", volumeName, configMapName)
	}
	for _, container := range pod.Spec.Containers {
		if container.Name != sidecarName {
			continue
		}
		ready := false
		for _, status := range pod.Status.ContainerStatuses {
			if status.Name == sidecarName {
				ready = status.Ready
			}
		}
		if !ready {
			return fmt.Errorf("runner sidecar %q is not Ready", sidecarName)
		}
		for _, mount := range container.VolumeMounts {
			if mount.Name == volumeName && mount.MountPath == mountPath && mount.ReadOnly {
				return nil
			}
		}
		return fmt.Errorf("runner sidecar %q does not mount volume %q read-only at %q", sidecarName, volumeName, mountPath)
	}
	return fmt.Errorf("runner sidecar %q not found", sidecarName)
}
