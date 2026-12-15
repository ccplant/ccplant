//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

// TestACPCapabilityProfiles verifies that every supported ACP adapter selects
// its intended initialize capability profile and completes a live handshake.
// The exact wire payloads are pinned by backend/pkg/acp fixture tests.
func TestACPCapabilityProfiles(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate real ACP sessions")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	namespace := strings.TrimSpace(os.Getenv("E2E_SESSION_MANAGER_NAMESPACE"))
	if pool == "" || namespace == "" {
		t.Fatal("E2E_PARAM_POOL and E2E_SESSION_MANAGER_NAMESPACE are required")
	}

	for _, adapter := range []struct {
		agentType          string
		profile            string
		embeddedContext    bool
		mcpHTTP            bool
		providersExtension bool
		forkExtension      bool
		authLogout         bool
	}{
		{agentType: "codex-acp", profile: "codex", embeddedContext: true, mcpHTTP: true, providersExtension: true, forkExtension: true, authLogout: true},
		{agentType: "claude-acp", profile: "claude", embeddedContext: true, mcpHTTP: true, providersExtension: true, forkExtension: true, authLogout: true},
		{agentType: "pi", profile: "pi"},
	} {
		adapter := adapter
		t.Run(adapter.agentType, func(t *testing.T) {
			c := client(t)
			tag := "acp-capabilities-" + apitest.UniqueName()
			var created struct {
				SessionID string `json:"session_id"`
			}
			request(t, c, http.MethodPost, "/start", map[string]any{
				"scope": "user",
				"tags":  map[string]string{"e2e_run": tag},
				"params": map[string]any{
					"pool": pool, "agent_type": adapter.agentType, "session_ttl": "10m",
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
			assertNegotiatedCapabilitySnapshot(t, c, created.SessionID, adapter.embeddedContext, adapter.mcpHTTP, adapter.providersExtension, adapter.forkExtension, adapter.authLogout)
			runnerID := waitForDinDRunnerID(t, c, created.SessionID, pool, 90*time.Second)
			podName := networkSandboxPodName(t, namespace, runnerID)
			waitForCapabilityProfileLog(t, namespace, podName, adapter.profile, 30*time.Second)
		})
	}
}

func assertNegotiatedCapabilitySnapshot(t *testing.T, c *apitest.Client, sessionID string, wantEmbeddedContext, wantMCPHTTP, wantProviders, wantFork, wantAuthLogout bool) {
	t.Helper()
	var info struct {
		Negotiated *struct {
			ProtocolVersion int `json:"protocolVersion"`
			AgentInfo       *struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"agentInfo"`
			AgentCapabilities struct {
				LoadSession        bool `json:"loadSession"`
				PromptCapabilities struct {
					Image           bool `json:"image"`
					EmbeddedContext bool `json:"embeddedContext"`
				} `json:"promptCapabilities"`
				MCP struct {
					HTTP bool `json:"http"`
				} `json:"mcpCapabilities"`
				Session map[string]json.RawMessage `json:"sessionCapabilities"`
				Auth    map[string]json.RawMessage `json:"auth"`
				Extra   map[string]json.RawMessage `json:"-"`
			} `json:"agentCapabilities"`
		} `json:"negotiatedCapabilities"`
	}

	// This is the same routed bridge endpoint used by the UI. Its response must
	// expose the per-session snapshot, not a process-global capability guess.
	request(t, c, http.MethodGet, "/"+url.PathEscape(sessionID)+"/session", nil, &info, http.StatusOK)
	if info.Negotiated == nil {
		t.Fatal("GET /session did not expose negotiatedCapabilities")
	}
	if info.Negotiated.ProtocolVersion != 1 {
		t.Fatalf("protocolVersion = %d, want 1", info.Negotiated.ProtocolVersion)
	}
	if info.Negotiated.AgentInfo == nil || info.Negotiated.AgentInfo.Name == "" || info.Negotiated.AgentInfo.Version == "" {
		t.Fatalf("agentInfo was not retained: %+v", info.Negotiated.AgentInfo)
	}
	caps := info.Negotiated.AgentCapabilities
	if !caps.LoadSession || !caps.PromptCapabilities.Image {
		t.Fatalf("baseline agent capabilities were not retained: %+v", caps)
	}
	if caps.PromptCapabilities.EmbeddedContext != wantEmbeddedContext || caps.MCP.HTTP != wantMCPHTTP {
		t.Fatalf("typed negotiated capabilities mismatch: embeddedContext=%v http=%v", caps.PromptCapabilities.EmbeddedContext, caps.MCP.HTTP)
	}
	for _, name := range []string{"list", "close", "delete"} {
		if !capabilityMarkerPresent(caps.Session, name) {
			t.Fatalf("session capability %q was not retained: %+v", name, caps.Session)
		}
	}
	if capabilityMarkerPresent(caps.Session, "fork") != wantFork {
		t.Fatalf("fork extension presence = %v, want %v", capabilityMarkerPresent(caps.Session, "fork"), wantFork)
	}
	if capabilityMarkerPresent(caps.Auth, "logout") != wantAuthLogout {
		t.Fatalf("auth.logout presence = %v, want %v", capabilityMarkerPresent(caps.Auth, "logout"), wantAuthLogout)
	}

	// Decode the capability object once more as a raw map so extensions unknown
	// to this E2E binary (for example providers) remain observable.
	var rawInfo struct {
		Negotiated struct {
			AgentCapabilities map[string]json.RawMessage `json:"agentCapabilities"`
		} `json:"negotiatedCapabilities"`
	}
	request(t, c, http.MethodGet, "/"+url.PathEscape(sessionID)+"/session", nil, &rawInfo, http.StatusOK)
	_, hasProviders := rawInfo.Negotiated.AgentCapabilities["providers"]
	if hasProviders != wantProviders {
		t.Fatalf("providers extension presence = %v, want %v", hasProviders, wantProviders)
	}
}

func capabilityMarkerPresent(capabilities map[string]json.RawMessage, name string) bool {
	raw, ok := capabilities[name]
	return ok && string(raw) != "null" && string(raw) != "false"
}

func waitForCapabilityProfileLog(t *testing.T, namespace, podName, profile string, timeout time.Duration) {
	t.Helper()
	want := fmt.Sprintf("using capability profile %q", profile)
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		output, err := apitest.KubectlCommand(ctx, namespace, "logs", podName, "-c", "agentapi").CombinedOutput()
		cancel()
		lastErr = err
		if err == nil && strings.Contains(string(output), want) {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("agentapi logs did not report %s capability profile (last kubectl error: %v)", profile, lastErr)
}
