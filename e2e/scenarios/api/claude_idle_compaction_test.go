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

func TestClaudeIdleCompactionDisabled(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real Kubernetes session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	namespace := strings.TrimSpace(os.Getenv("E2E_SESSION_MANAGER_NAMESPACE"))
	if pool == "" || namespace == "" {
		t.Fatal("E2E_PARAM_POOL and E2E_SESSION_MANAGER_NAMESPACE are required")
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
	sessionPath := "/sessions/" + url.PathEscape(created.SessionID)
	t.Cleanup(func() {
		deleteAndWaitForNoRunnerOwner(t, c, sessionPath, created.SessionID, 2*time.Minute)
	})

	waitForSessionStatus(t, c, tag, created.SessionID, 4*time.Minute, "active", "running", "stable")
	runnerID := waitForDinDRunnerID(t, c, created.SessionID, pool, 90*time.Second)
	podName := networkSandboxPodName(t, namespace, runnerID)

	// Use the installed adapter's settings resolver and compaction gate without
	// sending a model request or waiting for a cache to expire.
	const check = `
adapter_entry=$(readlink -f "$(command -v claude-agent-acp)")
if [ -d "$HOME/workdir/repo" ]; then
	cd "$HOME/workdir/repo"
else
	cd "$HOME/workdir"
fi
node --input-type=module - "$adapter_entry" <<'JS'
import assert from 'node:assert/strict';
import { pathToFileURL } from 'node:url';
const entry = pathToFileURL(process.argv[2]);
const { SettingsManager } = await import(new URL('./settings.js', entry));
const { IdleCompaction } = await import(new URL('./idle-compaction.js', entry));
const manager = new SettingsManager(process.cwd());
await manager.load();
const settings = manager.getCompactionSettings();
assert.equal(settings.idleCompaction, false);
const compaction = new IdleCompaction({ settings: () => settings });
assert.equal(compaction.skipReason(), 'disabled by idleCompaction setting');
JS
`
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	output, err := apitest.KubectlCommand(ctx, namespace, "exec", podName, "-c", "agentapi", "--", "/bin/sh", "-ec", check).CombinedOutput()
	if err != nil {
		t.Fatalf("verify Claude ACP idle compaction in session Pod: %v: %s", err, strings.TrimSpace(string(output)))
	}
}
