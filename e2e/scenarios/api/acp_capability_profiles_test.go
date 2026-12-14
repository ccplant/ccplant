//go:build e2e

package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

// TestACPCapabilityProfiles verifies that every supported ACP adapter selects
// its intended initialize capability profile and completes a live handshake.
// The exact wire payloads are pinned by backend/pkg/acp fixture tests.
func TestACPCapabilityProfiles(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate real ACP sessions")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	namespace := strings.TrimSpace(os.Getenv("E2E_SESSION_MANAGER_NAMESPACE"))
	if pool == "" || namespace == "" {
		t.Fatal("E2E_PARAM_POOL and E2E_SESSION_MANAGER_NAMESPACE are required")
	}

	for _, adapter := range []struct {
		agentType string
		profile   string
	}{
		{agentType: "codex-acp", profile: "codex"},
		{agentType: "claude-acp", profile: "claude"},
		{agentType: "pi", profile: "pi"},
	} {
		adapter := adapter
		t.Run(adapter.agentType, func(t *testing.T) {
			c := client(t)
			tag := "acp-capabilities-" + apitest.UniqueName()
			var created struct {
				SessionID string `json:"session_id"`
			}
			request(t, c, http.MethodPost, "/start", map[string]any{
				"scope": "user",
				"tags":  map[string]string{"e2e_run": tag},
				"params": map[string]any{
					"pool": pool, "agent_type": adapter.agentType, "session_ttl": "10m",
					"docker": map[string]any{"enabled": false},
				},
			}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
			if created.SessionID == "" {
				t.Fatal("start response did not contain session_id")
			}
			sessionPath := "/sessions/" + url.PathEscape(created.SessionID)
			t.Cleanup(func() {
				deleteAndWaitForNoRunnerOwner(t, c, sessionPath, created.SessionID, 2*time.Minute)
			})

			waitForSessionStatus(t, c, tag, created.SessionID, 4*time.Minute, "active", "running", "stable")
			runnerID := waitForDinDRunnerID(t, c, created.SessionID, pool, 90*time.Second)
			podName := networkSandboxPodName(t, namespace, runnerID)
			waitForCapabilityProfileLog(t, namespace, podName, adapter.profile, 30*time.Second)
		})
	}
}

func waitForCapabilityProfileLog(t *testing.T, namespace, podName, profile string, timeout time.Duration) {
	t.Helper()
	want := fmt.Sprintf("using capability profile %q", profile)
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		output, err := apitest.KubectlCommand(ctx, namespace, "logs", podName, "-c", "agentapi").CombinedOutput()
		cancel()
		lastErr = err
		if err == nil && strings.Contains(string(output), want) {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("agentapi logs did not report %s capability profile (last kubectl error: %v)", profile, lastErr)
}
