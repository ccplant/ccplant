//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestInternalProxyAliases(t *testing.T) {
	frontend := strings.TrimRight(os.Getenv("E2E_TARGET_FRONTEND_URL"), "/")
	if frontend == "" {
		t.Fatal("E2E_TARGET_FRONTEND_URL must select the preview frontend")
	}
	frontendHost := os.Getenv("E2E_PARAM_FRONTEND_HOST")
	client := &http.Client{Timeout: 15 * time.Second}
	for _, prefix := range []string{"/api/v1", "/api/proxy"} {
		t.Run(prefix, func(t *testing.T) {
			id := uuid.NewString()
			url := frontend + prefix + "/internal/session-managers/" + id + "/heartbeat"
			req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, nil)
			if err != nil {
				t.Fatal(err)
			}
			if frontendHost != "" {
				req.Host = frontendHost
			}
			req.Header.Set("X-Heartbeat-Request-ID", id)

			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("unauthenticated heartbeat status = %d, want 401", resp.StatusCode)
			}
			// A frontend authentication error also returns 401, but does not echo this ID.
			if got := resp.Header.Get("X-Heartbeat-Request-ID"); got != id {
				t.Fatalf("backend correlation header = %q, want %q", got, id)
			}
		})
	}
}
