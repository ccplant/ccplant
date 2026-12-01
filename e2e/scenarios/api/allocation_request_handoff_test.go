//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

// TestAllocationRequestHandoff observes the composed boundary through the
// public request: one accepted request must converge through a runner claim to
// one runtime under the same public ID, without a duplicate search record.
func TestAllocationRequestHandoff(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to exercise the allocation handoff")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the dedicated preview pool")
	}
	c := client(t)
	tag := apitest.UniqueName()
	var created struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user",
		"tags":  map[string]string{"e2e_run": tag, "state_machine": "xsm-02"},
		"params": map[string]any{
			"pool": pool, "agent_type": envOrDefault("E2E_PARAM_AGENT_TYPE", "codex-acp"),
			"session_ttl": "10m", "docker": map[string]any{"enabled": false},
		},
	}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if created.SessionID == "" {
		t.Fatal("handoff request did not return a public session ID")
	}
	path := "/sessions/" + url.PathEscape(created.SessionID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, path, nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNotFound); err != nil {
			t.Errorf("cleanup XSM-02 session: %v", err)
		}
	})

	waitForSessionStatus(t, c, tag, created.SessionID, 4*time.Minute, "active", "running")
	var found struct {
		Sessions []searchSession `json:"sessions"`
	}
	request(t, c, http.MethodGet, "/search?scope=user&tag.e2e_run="+url.QueryEscape(tag), nil, &found, http.StatusOK)
	count := 0
	for _, session := range found.Sessions {
		if session.SessionID == created.SessionID {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("handoff must expose exactly one target for public ID %q; got %d", created.SessionID, count)
	}
	t.Log("request converged through runner allocation to exactly one active public session")
}
