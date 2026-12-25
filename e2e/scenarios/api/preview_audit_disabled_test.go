//go:build e2e

package api_test

import (
	"net/http"
	"testing"
)

func TestPreviewAuditDisabled(t *testing.T) {
	assertPreviewRevision(t)

	c := client(t)
	path := "/internal/external-session-managers/preview-audit-check/control/commands?wait=100ms"
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		t.Fatalf("build poll request: %v", err)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		t.Fatalf("poll preview API: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("poll HTTP %d, want %d", resp.StatusCode, http.StatusUnauthorized)
	}
	if resp.Header.Get("X-Audit-Event-ID") != "" {
		t.Fatal("preview poll returned an audit event ID")
	}
}
