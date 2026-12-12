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

// TestAgentCLIVersions verifies that the preview session image contains the
// exact agent CLIs and ACP adapters selected by its Dockerfile build args.
func TestAgentCLIVersions(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real Kubernetes session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	namespace := strings.TrimSpace(os.Getenv("E2E_SESSION_MANAGER_NAMESPACE"))
	if pool == "" || namespace == "" {
		t.Fatal("E2E_PARAM_POOL and E2E_SESSION_MANAGER_NAMESPACE are required")
	}

	expected := []struct {
		name    string
		command string
		env     string
	}{
		{name: "codex", command: "codex --version", env: "E2E_PARAM_CODEX_VERSION"},
		{name: "claude", command: "claude --version", env: "E2E_PARAM_CLAUDE_VERSION"},
		{name: "codex-acp", command: "codex-acp --version", env: "E2E_PARAM_CODEX_ACP_VERSION"},
		{name: "claude-agent-acp", command: "claude-agent-acp --version", env: "E2E_PARAM_CLAUDE_ACP_VERSION"},
	}
	for i := range expected {
		if strings.TrimSpace(os.Getenv(expected[i].env)) == "" {
			t.Fatalf("%s is required", expected[i].env)
		}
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
			"pool": pool, "agent_type": "pi", "session_ttl": "10m",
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

	for _, cli := range expected {
		cli := cli
		t.Run(cli.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			output, err := apitest.KubectlCommand(ctx, namespace, "exec", podName, "-c", "agentapi", "--", "/bin/sh", "-ec", cli.command).CombinedOutput()
			if err != nil {
				t.Fatalf("%s failed: %v: %s", cli.command, err, strings.TrimSpace(string(output)))
			}
			want := strings.TrimSpace(os.Getenv(cli.env))
			got := strings.TrimSpace(string(output))
			if !versionOutputContains(got, want) {
				t.Fatalf("%s output = %q, want version %q", cli.command, got, want)
			}
			t.Logf("%s reports expected version %s", cli.name, want)
		})
	}
}

func versionOutputContains(output, version string) bool {
	for _, field := range strings.Fields(output) {
		if field == version || field == "v"+version {
			return true
		}
	}
	return strings.Contains(output, fmt.Sprintf("/%s", version))
}
