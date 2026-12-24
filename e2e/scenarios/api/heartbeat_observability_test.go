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

func TestHeartbeatObservability(t *testing.T) {
	base := strings.TrimRight(os.Getenv("E2E_TARGET_API_URL"), "/")
	if base == "" {
		t.Fatal("E2E_TARGET_API_URL must select the preview API")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	httpClient := &http.Client{Timeout: 15 * time.Second}
	targetID := uuid.NewString()
	for _, endpoint := range []struct {
		name, method, path string
	}{
		{"manager", http.MethodPost, "/internal/session-managers/" + targetID + "/heartbeat"},
		{"runner", http.MethodGet, "/internal/session-runners/allocations/next?wait=0s"},
		{"runtime", http.MethodGet, "/internal/session-runtime/" + targetID + "/requests?generation=1&wait=0s"},
	} {
		t.Run(endpoint.name, func(t *testing.T) {
			for _, id := range []string{uuid.NewString(), "invalid-correlation-id"} {
				req, err := http.NewRequestWithContext(ctx, endpoint.method, base+endpoint.path, nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("X-Heartbeat-Request-ID", id)
				req.Header.Set("X-Session-Runner-ID", targetID)
				// The diagnostic must survive handler rejection without authenticating a workload.
				resp, err := httpClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusUnauthorized {
					t.Fatalf("expected HTTP 401, got %d", resp.StatusCode)
				}
				want := id
				if id == "invalid-correlation-id" {
					want = ""
				}
				if got := resp.Header.Get("X-Heartbeat-Request-ID"); got != want {
					t.Fatalf("correlation header = %q, want %q", got, want)
				}
			}
		})
	}
}
