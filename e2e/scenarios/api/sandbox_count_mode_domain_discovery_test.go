//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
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

	if !strings.HasPrefix(namespace, "ccplant-pr-") || len(sandboxDomainActiveRunners(t, namespace)) != 0 {
		t.Fatal("count-mode verification requires a dedicated PR namespace with no active session runtimes")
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
		_ = c.Do(ctx, http.MethodDelete, "/sandbox-policies/"+url.PathEscape(policy.ID), nil, nil, http.StatusOK, http.StatusNotFound)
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
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(created.SessionID), nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNotFound); err != nil {
			t.Errorf("delete count-mode session: %v", err)
		}
	})

	waitForSessionStatus(t, c, name, created.SessionID, 4*time.Minute, "active", "running", "stable")
	runnerID := waitForSandboxDomainActiveRunner(t, namespace, 90*time.Second)
	podName := networkSandboxPodName(t, namespace, runnerID)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	probe := `curl --noproxy '*' -fsS --max-time 20 https://www.iana.org >/dev/null`
	if output, err := apitest.KubectlCommand(ctx, namespace, "exec", podName, "-c", "agentapi", "--", "/bin/sh", "-ec", probe).CombinedOutput(); err != nil {
		t.Fatalf("count-mode request was blocked: %v: %s", err, strings.TrimSpace(string(output)))
	}

	var token tokenStateCreateResponse
	request(t, c, http.MethodPost, "/api-tokens", map[string]any{
		"name": apitest.UniqueName(), "scope": "personal",
		"permissions": []string{"sandbox_domain:read_session"},
		"expires_at":  time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
	}, &token, http.StatusCreated)
	if token.Token.ID == "" || token.PlaintextToken == "" {
		t.Fatal("session domain token is missing")
	}
	cleanupAuthorizationResource(t, c, "/api-tokens/"+url.PathEscape(token.Token.ID))
	restricted := c.WithBearer(token.PlaintextToken)
	assertCountModeSessionDomains(t, restricted, created.SessionID, "www.iana.org", 45*time.Second)
	request(t, restricted, http.MethodGet, "/sandbox-policies/"+url.PathEscape(policy.ID)+"/domains", nil, nil, http.StatusForbidden)
	assertCountModePolicyDomains(t, c, policy.ID, "www.iana.org", 90*time.Second)
}

// The dedicated workload namespace identifies the test's only adopted runtime.
func sandboxDomainActiveRunners(t *testing.T, namespace string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	raw, err := apitest.KubectlCommand(ctx, namespace, "get", "services", "-l", "agentapi.proxy/session-id,!agentapi.proxy/stock", "-o", "json").Output()
	if err != nil {
		t.Fatalf("list adopted sandbox runners: %v", err)
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, service := range list.Items {
		if id := service.Metadata.Labels["agentapi.proxy/session-id"]; id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func waitForSandboxDomainActiveRunner(t *testing.T, namespace string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		ids := sandboxDomainActiveRunners(t, namespace)
		if len(ids) == 1 {
			return ids[0]
		}
		if len(ids) > 1 {
			t.Fatal("multiple active runtimes in the dedicated sandbox namespace")
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatal("no adopted sandbox runner became available")
	return ""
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
