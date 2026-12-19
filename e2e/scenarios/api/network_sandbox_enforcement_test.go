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

// TestNetworkSandboxEnforcement exercises the real Pod network namespace. It
// proves that policy is enforced independently of proxy environment variables
// and that the workload cannot read or mutate nfa's authenticated control API.
func TestNetworkSandboxEnforcement(t *testing.T) {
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
		"name": name + "-policy", "scope": "user",
		"allowed_domains": []string{"example.com", "network-sandbox-canary.invalid/API"}, "count_mode": false,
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
		"name": name + "-profile", "scope": "user", "is_default": false,
		"config": map[string]any{
			"sandbox_policy_id": policy.ID,
			"params":            map[string]any{"pool": pool, "agent_type": "pi", "session_ttl": "10m"},
		},
	}, &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("session profile response omitted id")
	}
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

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	probe := `set -eu
curl --noproxy '*' -fsS --max-time 20 https://example.com >/dev/null
if curl --noproxy '*' -fsS --max-time 8 https://www.iana.org >/dev/null 2>&1; then exit 41; fi
canary_status() {
  curl --noproxy '' -x http://127.0.0.1:3128 -sS -o /dev/null -w '%{http_code}' --max-time 5 "http://network-sandbox-canary.invalid$1"
}
test "$(canary_status /API)" = 204
test "$(canary_status /API/items)" = 204
test "$(canary_status /)" = 403
test "$(canary_status /API-other)" = 403
test "$(canary_status /api/items)" = 403
status=$(curl --noproxy '*' -sS -o /tmp/e2e-nfa-domains -w '%{http_code}' --max-time 5 http://127.0.0.1:3129/domains)
test "$status" = 401
status=$(curl --noproxy '*' -sS -o /tmp/e2e-nfa-policy -w '%{http_code}' --max-time 5 -H 'Content-Type: application/json' -d '{"count_mode":true}' http://127.0.0.1:3129/policy)
test "$status" = 401
if curl --noproxy '*' -fsS --max-time 8 https://www.iana.org >/dev/null 2>&1; then exit 42; fi`
	if output, err := apitest.KubectlCommand(ctx, namespace, "exec", podName, "-c", "agentapi", "--", "/bin/sh", "-ec", probe).CombinedOutput(); err != nil {
		t.Fatalf("network sandbox probe failed: %v: %s", err, strings.TrimSpace(string(output)))
	}

	assertNetworkSandboxVerificationLogs(t, namespace, podName)
	assertNetworkSandboxPodSpec(t, namespace, podName)
}

func assertNetworkSandboxVerificationLogs(t *testing.T, namespace, podName string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	mainLogs, err := apitest.KubectlCommand(ctx, namespace, "logs", podName, "-c", "agentapi").Output()
	if err != nil {
		t.Fatalf("read provisioner logs: %v", err)
	}
	text := string(mainLogs)
	marker := "network-filter policy verified (fingerprint=sha256:"
	index := strings.Index(text, marker)
	if index < 0 || len(text) < index+len(marker)+64 {
		t.Fatal("provisioner logs omitted applied-policy fingerprint confirmation")
	}
	fingerprint := text[index+len(marker) : index+len(marker)+64]
	for _, ch := range fingerprint {
		if !strings.ContainsRune("0123456789abcdef", ch) {
			t.Fatalf("invalid applied-policy fingerprint %q", fingerprint)
		}
	}

}

func networkSandboxPodName(t *testing.T, namespace, runnerID string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	raw, err := apitest.KubectlCommand(ctx, namespace, "get", "pods", "-l", "agentapi.proxy/session-id="+runnerID, "-o", "json").Output()
	if err != nil {
		t.Fatalf("get sandbox pod: %v", err)
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("decode sandbox pods: %v", err)
	}
	if len(list.Items) != 1 || list.Items[0].Metadata.Name == "" {
		t.Fatalf("runner %s matched invalid pod list: %+v", runnerID, list.Items)
	}
	return list.Items[0].Metadata.Name
}

func assertNetworkSandboxPodSpec(t *testing.T, namespace, podName string) {
	t.Helper()
	raw, err := apitest.KubectlCommand(t.Context(), namespace, "get", "pod", podName, "-o", "json").Output()
	if err != nil {
		t.Fatalf("get sandbox Pod spec: %v", err)
	}
	var pod struct {
		Spec struct {
			Containers []struct {
				Name string   `json:"name"`
				Args []string `json:"args"`
				Env  []struct {
					Name string `json:"name"`
				} `json:"env"`
			} `json:"containers"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(raw, &pod); err != nil {
		t.Fatalf("decode sandbox Pod spec: %v", err)
	}
	for _, container := range pod.Spec.Containers {
		switch container.Name {
		case "network-filter":
			if strings.Contains(strings.Join(container.Args, " "), "--deferred-policy") {
				t.Fatal("network-filter still starts in deferred passthrough mode")
			}
			if !strings.Contains(strings.Join(container.Args, " "), "--canary-domain network-sandbox-canary.invalid") {
				t.Fatal("network-filter canary is not configured independently at process startup")
			}
		case "agentapi":
			for _, env := range container.Env {
				if env.Name == "NETWORK_FILTER_CONTROL_SOCKET" || env.Name == "NETWORK_FILTER_CONTROL_TOKEN" {
					t.Fatalf("agentapi exposes network-filter control credential %s", env.Name)
				}
			}
		}
	}
}
