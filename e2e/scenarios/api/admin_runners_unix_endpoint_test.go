//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestAdminRunnersUnixEndpoint(t *testing.T) {
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real Kubernetes session")
	}
	pool := os.Getenv("E2E_PARAM_POOL")
	namespace := os.Getenv("E2E_PARAM_MANAGER_NAMESPACE")
	if pool == "" || namespace == "" {
		t.Fatal("pool and manager_namespace are required")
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
		},
	}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if created.SessionID == "" {
		t.Fatal("start response did not contain session_id")
	}
	t.Cleanup(func() {
		deleteAndWaitForNoRunnerOwner(t, c, "/sessions/"+url.PathEscape(created.SessionID), created.SessionID, 2*time.Minute)
	})

	status := waitForSessionStatus(t, c, tag, created.SessionID, 3*time.Minute, "active", "running", "stable", "error", "failed")
	if status == "error" || status == "failed" {
		t.Fatalf("session reached %s before becoming ready", status)
	}
	runnerID := waitForDinDRunnerID(t, c, created.SessionID, pool, 30*time.Second)
	pod := networkSandboxPodName(t, namespace, runnerID)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	// kubectl exec does not inherit the environment provisioner passes to its child.
	// Inspect the child environment without printing any environment entries.
	const check = `
expected='AGENTAPI_PROXY_ENDPOINT=unix:///tmp/ccplant/provisioner.sock'
for environ in /proc/[0-9]*/environ; do
    if tr '\000' '\n' 2>/dev/null < "$environ" | grep -Fxq "$expected"; then
        break
    fi
    environ=
done
if [ -z "$environ" ]; then
    echo 'No session process received the expected Unix endpoint' >&2
    exit 1
fi
unset AGENTAPI_KEY
AGENTAPI_PROXY_ENDPOINT="${expected#*=}" ccplant admin runners --json 2>&1 |
    grep -F 'request /admin/session-runners failed: 403 Forbidden'
`
	output, err := apitest.KubectlCommand(ctx, namespace, "exec", pod, "-c", "agentapi", "--",
		"sh", "-c", check).CombinedOutput()
	if err != nil {
		t.Fatalf("check session endpoint and admin CLI response: %v\n%s", err, output)
	}
}
