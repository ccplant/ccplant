//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestRunnerPodAnnotations(t *testing.T) {
	namespace, pod := startRunnerPodForInspection(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	raw, err := apitest.KubectlCommand(ctx, namespace, "get", "pod", pod, "-o", "jsonpath={.metadata.annotations}").Output()
	if err != nil {
		t.Fatalf("read runner Pod annotations: %v", err)
	}
	var annotations map[string]string
	if err := json.Unmarshal(raw, &annotations); err != nil {
		t.Fatalf("decode runner Pod annotations: %v", err)
	}
	const key = "example.com/runner-purpose"
	if got := annotations[key]; got != "development" {
		t.Errorf("runner Pod annotation %q = %q, want development", key, got)
	}
}
