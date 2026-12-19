//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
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
	frontendDenied := os.Getenv("E2E_PARAM_EXPECT_FRONTEND_IP_DENIED") == "true"
	ipDenied := frontendDenied || os.Getenv("E2E_PARAM_EXPECT_IP_DENIED") == "true"
	forwardedFor := os.Getenv("E2E_PARAM_FORWARDED_FOR")
	client := &http.Client{Timeout: 15 * time.Second}
	t.Run("frontend configuration", func(t *testing.T) {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, frontend+"/api/config", nil)
		if err != nil {
			t.Fatal(err)
		}
		if frontendHost != "" {
			req.Host = frontendHost
		}
		if forwardedFor != "" {
			req.Header.Set("X-Forwarded-For", forwardedFor)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if frontendDenied {
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("frontend configuration status = %d, want 403", resp.StatusCode)
			}
			return
		}
		var config struct {
			LoginTitle string `json:"loginTitle"`
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("frontend configuration status = %d, want 200", resp.StatusCode)
		}
		if err := json.NewDecoder(resp.Body).Decode(&config); err != nil || config.LoginTitle == "" {
			t.Fatalf("expected frontend login configuration, got %+v (decode error: %v)", config, err)
		}
	})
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
			if forwardedFor != "" {
				req.Header.Set("X-Forwarded-For", forwardedFor)
			}

			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if ipDenied {
				if resp.StatusCode != http.StatusForbidden || resp.Header.Get("X-Heartbeat-Request-ID") != "" {
					t.Fatalf("expected nginx to reject the source IP before it reaches Go, got HTTP %d", resp.StatusCode)
				}
				return
			}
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
