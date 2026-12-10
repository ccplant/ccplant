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

// TestSessionManagerExtraContainers verifies that chart-provided sidecars and
// ConfigMap volumes reach the live Session Manager Deployment and Pods.
func TestSessionManagerExtraContainers(t *testing.T) {
	namespace := requiredExtraContainerEnv(t, "E2E_SESSION_MANAGER_NAMESPACE")
	sidecarName := requiredExtraContainerEnv(t, "E2E_PARAM_SIDECAR_NAME")
	volumeName := requiredExtraContainerEnv(t, "E2E_PARAM_VOLUME_NAME")
	configMapName := requiredExtraContainerEnv(t, "E2E_PARAM_CONFIGMAP_NAME")
	mountPath := requiredExtraContainerEnv(t, "E2E_PARAM_MOUNT_PATH")
	mountedFile := requiredExtraContainerEnv(t, "E2E_PARAM_MOUNTED_FILE")

	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()

	deploymentRaw, err := apitest.KubectlCommand(ctx, namespace, "get", "deployment", "-l", "app.kubernetes.io/component=session-manager", "-o", "json").Output()
	if err != nil {
		t.Fatalf("get Session Manager deployment: %v", err)
	}
	if err := verifySessionManagerExtras(deploymentRaw, sidecarName, volumeName, configMapName, mountPath); err != nil {
		t.Fatal(err)
	}

	podsRaw, err := apitest.KubectlCommand(ctx, namespace, "get", "pods", "-l", "app.kubernetes.io/component=session-manager", "-o", "json").Output()
	if err != nil {
		t.Fatalf("get Session Manager pods: %v", err)
	}
	podName, err := readyExtraContainerPod(podsRaw, sidecarName)
	if err != nil {
		t.Fatal(err)
	}
	if output, err := apitest.KubectlCommand(ctx, namespace, "exec", podName, "-c", sidecarName, "--", "test", "-f", mountedFile).CombinedOutput(); err != nil {
		t.Fatalf("ConfigMap file %s is not mounted in sidecar %s: %v: %s", mountedFile, sidecarName, err, strings.TrimSpace(string(output)))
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

func verifySessionManagerExtras(raw []byte, sidecarName, volumeName, configMapName, mountPath string) error {
	var deployments struct {
		Items []struct {
			Spec struct {
				Template struct {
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
				} `json:"template"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &deployments); err != nil {
		return fmt.Errorf("decode Session Manager deployment: %w", err)
	}
	if len(deployments.Items) != 1 {
		return fmt.Errorf("expected exactly one Session Manager deployment, got %d", len(deployments.Items))
	}
	spec := deployments.Items[0].Spec.Template.Spec
	foundVolume := false
	for _, volume := range spec.Volumes {
		if volume.Name == volumeName && volume.ConfigMap != nil && volume.ConfigMap.Name == configMapName {
			foundVolume = true
			break
		}
	}
	if !foundVolume {
		return fmt.Errorf("volume %q does not reference ConfigMap %q", volumeName, configMapName)
	}
	for _, container := range spec.Containers {
		if container.Name != sidecarName {
			continue
		}
		for _, mount := range container.VolumeMounts {
			if mount.Name == volumeName && mount.MountPath == mountPath && mount.ReadOnly {
				return nil
			}
		}
		return fmt.Errorf("sidecar %q does not mount volume %q read-only at %q", sidecarName, volumeName, mountPath)
	}
	return fmt.Errorf("sidecar %q not found", sidecarName)
}

func readyExtraContainerPod(raw []byte, sidecarName string) (string, error) {
	var pods struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Status struct {
				ContainerStatuses []struct {
					Name  string `json:"name"`
					Ready bool   `json:"ready"`
				} `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &pods); err != nil {
		return "", fmt.Errorf("decode Session Manager pods: %w", err)
	}
	for _, pod := range pods.Items {
		for _, status := range pod.Status.ContainerStatuses {
			if status.Name == sidecarName && status.Ready {
				return pod.Metadata.Name, nil
			}
		}
	}
	return "", fmt.Errorf("no ready Session Manager pod contains sidecar %q", sidecarName)
}
