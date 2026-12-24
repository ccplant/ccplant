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

func TestSessionPodServiceAccount(t *testing.T) {
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real Kubernetes session")
	}
	pool := os.Getenv("E2E_PARAM_POOL")
	namespace := os.Getenv("E2E_PARAM_MANAGER_NAMESPACE")
	account := os.Getenv("E2E_PARAM_SERVICE_ACCOUNT_NAME")
	if pool == "" || namespace == "" || account == "" {
		t.Fatal("pool, manager_namespace and service_account_name are required")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	managedBy, err := apitest.KubectlCommand(ctx, namespace, "get", "serviceaccount", account,
		"-o", "jsonpath={.metadata.labels.app\\.kubernetes\\.io/managed-by}").Output()
	if err != nil || string(managedBy) != "Helm" {
		t.Fatalf("expected Helm-managed ServiceAccount %s/%s: managed-by=%q err=%v", namespace, account, managedBy, err)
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
	inspectCtx, cancelInspection := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancelInspection()
	actual, err := apitest.KubectlCommand(inspectCtx, namespace, "get", "pod", pod, "-o",
		"jsonpath={.spec.serviceAccountName}").Output()
	if err != nil || strings.TrimSpace(string(actual)) != account {
		t.Fatalf("session pod ServiceAccount = %q, want %q: %v", actual, account, err)
	}
	if err := apitest.KubectlCommand(inspectCtx, namespace, "exec", pod, "-c", "agentapi", "--",
		"test", "-s", "/var/run/secrets/kubernetes.io/serviceaccount/token").Run(); err != nil {
		t.Fatalf("check mounted ServiceAccount token in session container: %v", err)
	}
}
