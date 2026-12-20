//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestWorkloadIdentityProfiles(t *testing.T) {
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true for the preview WIF scenario")
	}
	pool := os.Getenv("E2E_PARAM_POOL")
	namespace := os.Getenv("E2E_PARAM_MANAGER_NAMESPACE")
	team := os.Getenv("E2E_PARAM_TEAM_ID")
	if pool == "" || namespace == "" || team == "" {
		t.Fatal("pool, manager_namespace and team_id are required")
	}
	c := client(t)
	start := func(scope, teamID, tag, profile string) map[string]any {
		tags := map[string]string{"e2e_run": tag}
		if profile != "" {
			tags["wif"] = profile
		}
		return map[string]any{
			"scope": scope, "team_id": teamID, "tags": tags,
			"params": map[string]any{"pool": pool, "agent_type": "pi", "session_ttl": "10m"},
		}
	}

	for _, denied := range []struct{ scope, teamID, profile string }{
		{"user", "", "analytics"},
		{"team", team, "artifacts"},
		{"user", "", "undefined-wif-profile"},
	} {
		var unexpected struct {
			SessionID string `json:"session_id"`
		}
		request(t, c, http.MethodPost, "/start", start(denied.scope, denied.teamID, apitest.UniqueName(), denied.profile), &unexpected, http.StatusForbidden)
		if unexpected.SessionID != "" {
			t.Fatalf("rejected request returned session %q", unexpected.SessionID)
		}
	}
	stockCtx, cancelStock := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancelStock()
	var prewarmed []string
	for len(prewarmed) == 0 {
		ids, err := apitest.KubectlCommand(stockCtx, namespace, "get", "service", "-l",
			"agentapi.proxy/stock=true,agentapi.proxy/wif-profile=artifacts,agentapi.proxy/session-pool="+pool,
			"-o", "jsonpath={range .items[*]}{.metadata.labels.agentapi\\.proxy/session-id}{\" \"}{end}").Output()
		if err != nil {
			t.Fatalf("inspect prewarmed workload identity runners: %v", err)
		}
		prewarmed = strings.Fields(string(ids))
		if len(prewarmed) == 0 {
			select {
			case <-stockCtx.Done():
				t.Fatal("no prewarmed artifacts runner appeared")
			case <-time.After(2 * time.Second):
			}
		}
	}
	for _, allowed := range []struct{ scope, teamID, profile, account string }{
		{"user", "", "artifacts", "wif-artifacts"},
		{"team", team, "analytics", "wif-analytics"},
		{"user", "", "", "agentapi-proxy-session"},
	} {
		tag := apitest.UniqueName()
		var result struct {
			SessionID string `json:"session_id"`
		}
		request(t, c, http.MethodPost, "/start", start(allowed.scope, allowed.teamID, tag, allowed.profile), &result,
			http.StatusOK, http.StatusCreated, http.StatusAccepted)
		if result.SessionID == "" {
			t.Fatal("start response did not contain session_id")
		}
		t.Cleanup(func() {
			deleteAndWaitForNoRunnerOwner(t, c, "/sessions/"+url.PathEscape(result.SessionID), result.SessionID, 2*time.Minute)
		})
		status := waitForSessionStatus(t, c, tag, result.SessionID, 3*time.Minute, "active", "running", "stable", "error", "failed")
		if status == "error" || status == "failed" {
			t.Fatalf("session for profile %q reached %s", allowed.profile, status)
		}
		runnerID := waitForDinDRunnerID(t, c, result.SessionID, pool, 30*time.Second)
		if allowed.profile == "artifacts" && !slices.Contains(prewarmed, runnerID) {
			t.Fatalf("session used runner %q outside the prewarmed artifacts inventory %v", runnerID, prewarmed)
		}
		pod := networkSandboxPodName(t, namespace, runnerID)
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		actual, err := apitest.KubectlCommand(ctx, namespace, "get", "pod", pod, "-o", "jsonpath={.spec.serviceAccountName}").Output()
		cancel()
		if err != nil || strings.TrimSpace(string(actual)) != allowed.account {
			t.Fatalf("profile %q Pod ServiceAccount = %q, want %q: %v", allowed.profile, actual, allowed.account, err)
		}
		if allowed.profile != "" {
			request(t, c, http.MethodPost, "/sessions/"+url.PathEscape(result.SessionID)+"/share",
				map[string]string{"mode": "read_write"}, nil, http.StatusForbidden)
		}
	}
}
