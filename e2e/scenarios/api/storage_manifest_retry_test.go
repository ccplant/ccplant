//go:build e2e

package api_test

import (
	"os/exec"
	"testing"
)

func TestStorageManifestRetry(t *testing.T) {
	// Run the package-private provisioner worker against the target API.
	cmd := exec.CommandContext(t.Context(), "go", "test", "-tags=e2e", "./pkg/provisioner", "-run", "^TestPreviewManifestRetry$", "-count=1", "-timeout=1m")
	cmd.Dir = "../../../backend"
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("manifest retry: %v\n%s", err, output)
	}
}
