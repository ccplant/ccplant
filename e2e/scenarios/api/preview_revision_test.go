//go:build e2e

package api_test

import (
	"os"
	"regexp"
	"testing"
)

func TestPreviewRevision(t *testing.T) {
	assertPreviewRevision(t)
}

func assertPreviewRevision(t *testing.T) {
	t.Helper()
	want := os.Getenv("E2E_PARAM_EXPECTED_VERSION")
	if !regexp.MustCompile(`^preview\.(pr-[1-9][0-9]*|manual-[a-z][a-z0-9-]*)\.[a-f0-9]{40}$`).MatchString(want) {
		t.Fatal("E2E_PARAM_EXPECTED_VERSION must identify the exact preview release")
	}

	var health struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	request(t, client(t), "GET", "/health", nil, &health, 200)
	if health.Status != "ok" || health.Version != want {
		t.Fatalf("health returned status %q and version %q, want ok and %q", health.Status, health.Version, want)
	}
}
