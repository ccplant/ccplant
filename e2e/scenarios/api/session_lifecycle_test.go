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

func TestSessionLifecycleStateMachine(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real Kubernetes session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify a Kubernetes Session Manager pool")
	}

	c := client(t)
	tag := apitest.UniqueName()
	var created struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user",
		"tags":  map[string]string{"e2e_run": tag},
		"params": map[string]any{
			"pool":        pool,
			"agent_type":  envOrDefault("E2E_PARAM_AGENT_TYPE", "codex-acp"),
			"session_ttl": "15m",
			"docker":      map[string]any{"enabled": false},
		},
	}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if created.SessionID == "" {
		t.Fatal("start response did not contain session_id")
	}
	path := "/sessions/" + url.PathEscape(created.SessionID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, path, nil, nil, http.StatusOK,
			http.StatusAccepted, http.StatusNotFound); err != nil {
			t.Errorf("delete lifecycle test session: %v", err)
		}
	})

	waitForSessionStatus(t, c, tag, created.SessionID, 4*time.Minute, "active", "running")
	t.Log("session reached an active runtime state")
	suspendSession(t, c, created.SessionID, 2*time.Minute)
	waitForSessionStatus(t, c, tag, created.SessionID, 2*time.Minute, "suspended")
	t.Log("session reached suspended")
	request(t, c, http.MethodPost, path+"/resume", nil, nil, http.StatusOK, http.StatusAccepted)
	waitForSessionStatus(t, c, tag, created.SessionID, 4*time.Minute, "active", "running")
	t.Log("same session returned to an active runtime state")

	deadline := time.Now().Add(time.Minute)
	for {
		var result struct {
			Status string `json:"status"`
		}
		request(t, c, http.MethodDelete, path, nil, &result, http.StatusOK, http.StatusAccepted)
		if result.Status == "terminated" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("deletion did not complete: last status %q", result.Status)
		}
		time.Sleep(3 * time.Second)
	}
	request(t, c, http.MethodPost, path+"/resume", nil, nil, http.StatusNotFound)
	t.Log("terminated session could not be resumed")
}
