//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestRunnerPodAnnotations(t *testing.T) {
	namespace := os.Getenv("E2E_PARAM_MANAGER_NAMESPACE")
	if namespace == "" {
		t.Fatal("manager_namespace must identify the dedicated preview namespace")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()

	const key = "example.com/runner-purpose"
	for {
		raw, err := apitest.KubectlCommand(ctx, namespace, "get", "pods", "-l", "agentapi.proxy/session-id", "-o", "json").Output()
		if err != nil {
			t.Fatalf("list runner Pods: %v", err)
		}
		var pods struct {
			Items []struct {
				Metadata struct {
					Name        string            `json:"name"`
					Annotations map[string]string `json:"annotations"`
				} `json:"metadata"`
			} `json:"items"`
		}
		if err := json.Unmarshal(raw, &pods); err != nil {
			t.Fatalf("decode runner Pods: %v", err)
		}
		if len(pods.Items) > 0 {
			for _, pod := range pods.Items {
				if got := pod.Metadata.Annotations[key]; got != "development" {
					t.Errorf("runner Pod %s annotation %q = %q, want development", pod.Metadata.Name, key, got)
				}
			}
			t.Logf("checked annotations on %d runner Pod(s)", len(pods.Items))
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("no runner Pods appeared in the preview namespace")
		case <-time.After(2 * time.Second):
		}
	}
}
