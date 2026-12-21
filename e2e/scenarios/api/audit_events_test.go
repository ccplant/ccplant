//go:build e2e

package api_test

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestAuditEvents(t *testing.T) {
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real Kubernetes session")
	}
	pool, namespace := os.Getenv("E2E_PARAM_POOL"), os.Getenv("E2E_PARAM_MANAGER_NAMESPACE")
	if pool == "" || namespace == "" {
		t.Fatal("pool and manager_namespace are required")
	}
	c := client(t)
	admin := c
	if token := os.Getenv("E2E_AUDIT_ADMIN_BEARER"); token != "" {
		admin = c.WithBearer(token)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, c.BaseURL+"/health", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	id := resp.Header.Get("X-Audit-Event-ID")
	if resp.StatusCode != http.StatusOK || id == "" {
		t.Fatalf("health HTTP %d, audit event ID present: %t", resp.StatusCode, id != "")
	}

	var apiEvent struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
		API  struct {
			Method string `json:"method"`
			Route  string `json:"route"`
			IP     string `json:"ip"`
			Status int    `json:"status"`
		} `json:"api"`
	}
	request(t, admin, http.MethodGet, "/admin/audit-events/"+url.PathEscape(id), nil, &apiEvent, http.StatusOK)
	if apiEvent.ID != id || apiEvent.Kind != "api" || apiEvent.API.Method != http.MethodGet ||
		apiEvent.API.Route != "/health" || apiEvent.API.Status != http.StatusOK || net.ParseIP(apiEvent.API.IP) == nil {
		t.Fatal("the health request audit event does not match its request, response, or IP")
	}
	t.Log("API audit event persisted with a valid IP address")

	tag := apitest.UniqueName()
	var created struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user", "tags": map[string]string{"e2e_run": tag},
		"params": map[string]any{"pool": pool, "agent_type": "pi", "session_ttl": "10m"},
	}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if created.SessionID == "" {
		t.Fatal("start response did not contain session_id")
	}
	t.Cleanup(func() {
		request(t, c, http.MethodDelete, "/sessions/"+url.PathEscape(created.SessionID), nil, nil,
			http.StatusOK, http.StatusAccepted, http.StatusNotFound)
		for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(2 * time.Second) {
			if len(runnerOwners(t, admin, created.SessionID)) == 0 {
				return
			}
		}
		t.Error("deleted audit test session still owns a runner")
	})
	status := waitForSessionStatus(t, c, tag, created.SessionID, 3*time.Minute, "active", "running", "stable", "error", "failed")
	if status == "error" || status == "failed" {
		t.Fatalf("session reached %s before becoming ready", status)
	}
	runnerID := waitForDinDRunnerID(t, admin, created.SessionID, pool, 30*time.Second)
	pod := networkSandboxPodName(t, namespace, runnerID)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	script := "echo " + tag
	output, err := apitest.KubectlCommand(ctx, namespace, "exec", pod, "-c", "agentapi", "--",
		"/bin/sh", "-ec", `cd /home/agentapi/workdir/repo && test -S "$CCPLANT_EXECUTOR_SOCKET" && exec /bin/bash -c "$1"`, "audit-e2e", script).CombinedOutput()
	if err != nil || strings.TrimSpace(string(output)) != tag {
		t.Fatalf("executor-backed bash failed: %v\n%s", err, output)
	}

	var events []struct {
		SessionID string `json:"session_id"`
		Executor  struct {
			Directory string   `json:"directory"`
			Args      []string `json:"args"`
		} `json:"executor"`
	}
	request(t, admin, http.MethodGet, "/admin/audit-events/executor/"+url.PathEscape(created.SessionID), nil, &events, http.StatusOK)
	for _, event := range events {
		if event.SessionID == created.SessionID && event.Executor.Directory == "/home/agentapi/workdir/repo" &&
			slices.Contains(event.Executor.Args, script) {
			t.Log("executor-backed bash invocation persisted with the session ID, directory, and arguments")
			return
		}
	}
	t.Fatal("the executor-backed bash invocation was missing from KV")
}
