//go:build e2e

package api_test

import (
	"context"
	_ "embed"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

//go:embed testdata/acp_air_instructions_terminal.cjs
var airInstructionsTerminalFixture string

func TestACPAIRInstructionsTerminal(t *testing.T) {
	runACPAgentFixture(t, airInstructionsTerminalFixture, 45*time.Second)
}

func runACPAgentFixture(t *testing.T, fixture string, timeout time.Duration) {
	t.Helper()
	var cmd *exec.Cmd
	if binary := os.Getenv("E2E_PARAM_LOCAL_CCPLANT_BINARY"); binary != "" {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		cmd = exec.CommandContext(ctx, "node", "-", binary)
	} else {
		if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
			t.Skip("set E2E_PARAM_LIVE_SESSION=true to use the preview runner")
		}
		pool := os.Getenv("E2E_PARAM_POOL")
		namespace := os.Getenv("E2E_PARAM_MANAGER_NAMESPACE")
		if pool == "" || namespace == "" {
			t.Fatal("E2E_PARAM_POOL and E2E_PARAM_MANAGER_NAMESPACE are required")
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
				"pool": pool, "agent_type": "codex-acp", "session_ttl": "10m",
				"docker": map[string]any{"enabled": false},
			},
		}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
		if created.SessionID == "" {
			t.Fatal("start response did not contain session_id")
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := c.Do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(created.SessionID), nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNotFound); err != nil {
				t.Errorf("delete ACP test session: %v", err)
			}
		})
		waitForSessionStatus(t, c, tag, created.SessionID, 4*time.Minute, "active", "running", "stable")
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		selector := "agentapi.proxy/session-pool=" + pool + ",!agentapi.proxy/stock"
		raw, err := apitest.KubectlCommand(ctx, namespace, "get", "services", "-l", selector, "-o", "jsonpath={.items[*].metadata.labels.agentapi\\.proxy/session-id}").Output()
		if err != nil {
			t.Fatalf("find preview runner: %v", err)
		}
		runners := strings.Fields(string(raw))
		if len(runners) != 1 {
			t.Fatalf("dedicated preview pool must have one claimed runner, found %v", len(runners))
		}
		pod := networkSandboxPodName(t, namespace, runners[0])
		cmd = apitest.KubectlCommand(ctx, namespace, "exec", "-i", pod, "-c", "agentapi", "--", "node", "-", "ccplant")
	}
	cmd.Stdin = strings.NewReader(fixture)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ACP runner fixture: %v\n%s", err, output)
	}
	t.Logf("%s", output)
}
