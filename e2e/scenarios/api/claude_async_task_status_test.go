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

//go:embed testdata/claude_async_task_status.cjs
var claudeAsyncTaskStatusFixture string

func TestClaudeAsyncTaskStatusUnderBurst(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if binary := os.Getenv("E2E_PARAM_LOCAL_CCPLANT_BINARY"); binary != "" {
		runClaudeAsyncTaskStatusFixture(t, exec.CommandContext(ctx, "node", "-", binary))
		return
	}
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to use the preview runner")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	namespace := strings.TrimSpace(os.Getenv("E2E_PARAM_MANAGER_NAMESPACE"))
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
			"pool": pool, "agent_type": "claude-acp", "session_ttl": "10m",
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
			t.Errorf("delete Claude ACP test session: %v", err)
		}
	})
	waitForSessionStatus(t, c, tag, created.SessionID, 4*time.Minute, "active", "running", "stable")

	execCtx, execCancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer execCancel()
	// A stock runner's Pod retains its allocation-time labels.
	selector := "agentapi.proxy/session-pool=" + pool + ",!agentapi.proxy/stock"
	raw, err := apitest.KubectlCommand(execCtx, namespace, "get", "services", "-l", selector, "-o", "jsonpath={.items[*].metadata.labels.agentapi\\.proxy/session-id}").Output()
	if err != nil {
		t.Fatalf("find claimed preview runner: %v", err)
	}
	runners := strings.Fields(string(raw))
	if len(runners) != 1 {
		t.Fatalf("dedicated preview pool must have one claimed runner, found %v", runners)
	}
	pod := networkSandboxPodName(t, namespace, runners[0])
	runClaudeAsyncTaskStatusFixture(t, apitest.KubectlCommand(execCtx, namespace, "exec", "-i", pod, "-c", "agentapi", "--", "node", "-", "ccplant"))
}

func runClaudeAsyncTaskStatusFixture(t *testing.T, command *exec.Cmd) {
	t.Helper()
	command.Stdin = strings.NewReader(claudeAsyncTaskStatusFixture)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("verify ACP idle status after burst: %v\n%s", err, output)
	}
	t.Log(strings.TrimSpace(string(output)))
}
