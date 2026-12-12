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

// TestSandboxCountModeDomainDiscovery verifies both the live execution-plane
// view and the API datastore aggregation used across a remote Session Manager.
func TestSandboxCountModeDomainDiscovery(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate a real Kubernetes session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	namespace := strings.TrimSpace(os.Getenv("E2E_SESSION_MANAGER_NAMESPACE"))
	if pool == "" || namespace == "" {
		t.Fatal("E2E_PARAM_POOL and E2E_SESSION_MANAGER_NAMESPACE are required")
	}

	c := client(t)
	name := apitest.UniqueName()
	var policy struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/sandbox-policies", map[string]any{
		"name": name + "-count-policy", "scope": "user",
		"allowed_domains": []string{"example.com"}, "count_mode": true,
	}, &policy, http.StatusCreated)
	if policy.ID == "" {
		t.Fatal("sandbox policy response omitted id")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = c.Do(ctx, http.MethodDelete, "/sandbox-policies/"+url.PathEscape(policy.ID), nil, nil, http.StatusNoContent, http.StatusNotFound)
	})

	var profile struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": name + "-count-profile", "scope": "user", "is_default": false,
		"config": map[string]any{
			"sandbox_policy_id": policy.ID,
			"params":            map[string]any{"pool": pool, "agent_type": "pi", "session_ttl": "10m"},
		},
	}, &profile, http.StatusCreated)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = c.Do(ctx, http.MethodDelete, "/session-profiles/"+url.PathEscape(profile.ID), nil, nil, http.StatusNoContent, http.StatusNotFound)
	})

	var created struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user", "session_profile_id": profile.ID,
		"tags":   map[string]string{"e2e_run": name},
		"params": map[string]any{"pool": pool, "agent_type": "pi", "session_ttl": "10m"},
	}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if created.SessionID == "" {
		t.Fatal("start response omitted session_id")
	}
	t.Cleanup(func() {
		deleteAndWaitForNoRunnerOwner(t, c, "/sessions/"+url.PathEscape(created.SessionID), created.SessionID, 2*time.Minute)
	})

	waitForSessionStatus(t, c, name, created.SessionID, 4*time.Minute, "active", "running", "stable")
	runnerID := waitForDinDRunnerID(t, c, created.SessionID, pool, 90*time.Second)
	podName := networkSandboxPodName(t, namespace, runnerID)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	probe := `curl --noproxy '*' -fsS --max-time 20 https://www.iana.org >/dev/null`
	if output, err := apitest.KubectlCommand(ctx, namespace, "exec", podName, "-c", "agentapi", "--", "/bin/sh", "-ec", probe).CombinedOutput(); err != nil {
		t.Fatalf("count-mode request was blocked: %v: %s", err, strings.TrimSpace(string(output)))
	}

	assertCountModeSessionDomains(t, c, created.SessionID, "www.iana.org", 45*time.Second)
	assertCountModePolicyDomains(t, c, policy.ID, "www.iana.org", 90*time.Second)
}

type countModeDomainsResponse struct {
	Allowed []string `json:"allowed"`
	Denied  []string `json:"denied"`
	Sandbox *struct {
		Enabled   bool   `json:"enabled"`
		CountMode bool   `json:"count_mode"`
		PolicyID  string `json:"policy_id"`
	} `json:"sandbox"`
}

func assertCountModeSessionDomains(t *testing.T, c *apitest.Client, sessionID, domain string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		var out countModeDomainsResponse
		request(t, c, http.MethodGet, "/sessions/"+url.PathEscape(sessionID)+"/sandbox-domains", nil, &out, http.StatusOK)
		if out.Sandbox == nil || !out.Sandbox.Enabled || !out.Sandbox.CountMode {
			t.Fatalf("session sandbox metadata does not report count mode: %#v", out.Sandbox)
		}
		if containsDomain(out.Denied, domain) {
			return
		}
		if time.Now().Add(time.Second).After(deadline) {
			t.Fatalf("session domain log did not contain denied verdict for %s: %#v", domain, out)
		}
		time.Sleep(time.Second)
	}
}

func assertCountModePolicyDomains(t *testing.T, c *apitest.Client, policyID, domain string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		var out countModeDomainsResponse
		request(t, c, http.MethodGet, "/sandbox-policies/"+url.PathEscape(policyID)+"/domains", nil, &out, http.StatusOK)
		if containsDomain(out.Denied, domain) {
			return
		}
		if time.Now().Add(2 * time.Second).After(deadline) {
			t.Fatalf("persisted policy domain log did not contain %s: %#v", domain, out)
		}
		time.Sleep(2 * time.Second)
	}
}

func containsDomain(domains []string, want string) bool {
	for _, domain := range domains {
		if domain == want {
			return true
		}
	}
	return false
}
