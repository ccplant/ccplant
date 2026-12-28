//go:build e2e

package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

type acpGatewayChallenge struct {
	ID        string    `json:"challengeId"`
	Status    string    `json:"status"`
	ExpiresAt time.Time `json:"expiresAt"`
	Methods   []struct {
		ID       string `json:"id"`
		Protocol string `json:"protocol"`
	} `json:"methods"`
}

func TestACPGatewayAuth(t *testing.T) {
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate real ACP sessions")
	}
	pool, namespace := os.Getenv("E2E_PARAM_POOL"), os.Getenv("E2E_SESSION_MANAGER_NAMESPACE")
	if pool == "" || namespace == "" {
		t.Fatal("E2E_PARAM_POOL and E2E_SESSION_MANAGER_NAMESPACE are required")
	}
	for _, adapter := range []struct {
		agentType string
		protocol  string
	}{
		{"codex-acp", "openai"}, {"claude-acp", "anthropic"}, {"pi", ""},
	} {
		t.Run(adapter.agentType, func(t *testing.T) {
			c := client(t)
			session := startGatewayAuthSession(t, c, pool, adapter.agentType)
			if adapter.protocol == "" {
				assertACPClientOffer(t, c, session, `{"fs":{"readTextFile":false,"writeTextFile":false},"terminal":false}`)
			} else {
				assertACPClientOffer(t, c, session, `{"fs":{"readTextFile":false,"writeTextFile":false},"terminal":false,"auth":{"_meta":{"gateway":true}}}`)
			}
			marker := "gateway-" + apitest.UniqueName()
			call := func(method, challenge, baseURL string, wantError bool) acpGatewayChallenge {
				t.Helper()
				var raw json.RawMessage
				params := map[string]any{"sessionId": session}
				if challenge != "" {
					params["challengeId"] = challenge
				}
				if method == "complete" {
					params["methodId"] = "gateway"
					params["gateway"] = map[string]any{
						"baseUrl": baseURL, "headers": map[string]string{"Authorization": "Bearer " + marker},
					}
				}
				request(t, c, http.MethodPost, "/acp", map[string]any{
					"jsonrpc": "2.0", "id": 1, "method": "_ccplant/gateway_auth/" + method,
					"params": params,
				}, &raw, http.StatusOK)
				if strings.Contains(string(raw), marker) {
					t.Fatal("gateway credential appeared in an RPC response")
				}
				var reply struct {
					Result acpGatewayChallenge
					Error  *struct {
						Code    int
						Message string
					}
				}
				if json.Unmarshal(raw, &reply) != nil {
					t.Fatalf("invalid RPC response for %s", method)
				}
				if reply.Error != nil {
					if !wantError {
						// Only report fixed bridge/controller messages. Adapter and transport
						// errors can contain request data.
						switch reply.Error.Message {
						case "gateway authentication unavailable", "permission denied",
							"failed to resolve bridge session ID", "could not securely relay gateway authentication",
							"session runtime connection is unavailable", "gateway authentication requires the active session":
							t.Fatalf("%s RPC failed (%d): %s", method, reply.Error.Code, reply.Error.Message)
						default:
							t.Fatalf("%s RPC failed (%d)", method, reply.Error.Code)
						}
					}
					if reply.Error.Code != -32602 {
						t.Fatalf("%s RPC returned code %d, want -32602", method, reply.Error.Code)
					}
					if adapter.protocol == "" && reply.Error.Message != "gateway authentication unavailable" {
						t.Fatal("Pi start did not report that gateway authentication is unavailable")
					}
				} else if wantError {
					t.Fatalf("%s RPC succeeded, want error", method)
				}
				return reply.Result
			}
			if adapter.protocol == "" {
				call("start", "", "", true)
				return
			}

			pending := call("start", "", "", false)
			if pending.Status != "pending" || pending.ID == "" || !pending.ExpiresAt.After(time.Now()) {
				t.Fatal("missing pending gateway challenge")
			}
			offered := false
			for _, method := range pending.Methods {
				offered = offered || (method.ID == "gateway" && method.Protocol == adapter.protocol)
			}
			if !offered {
				t.Fatal("adapter did not advertise the expected gateway method")
			}
			if resumed := call("status", "", "", false); resumed.ID != pending.ID || resumed.Status != "pending" {
				t.Fatal("gateway challenge was not available on a new request")
			}
			call("complete", "another-challenge", "https://gateway.invalid", true)
			request(t, c, http.MethodPost, "/"+url.PathEscape(session)+"/_ccplant/gateway-auth",
				map[string]any{"jsonrpc": "2.0", "id": 1, "method": "_ccplant/gateway_auth/status"}, nil, http.StatusNotFound)
			call("complete", pending.ID, "http://gateway.invalid", true)
			if cancelled := call("cancel", pending.ID, "", false); cancelled.Status != "cancelled" {
				t.Fatal("gateway challenge cancellation was not acknowledged")
			}
			call("complete", pending.ID, "https://gateway.invalid", true)

			pending = call("start", "", "", false)
			if adapter.agentType == "codex-acp" {
				// Use one adapter to verify the real deadline, without a test-only server setting.
				time.Sleep(time.Until(pending.ExpiresAt.Add(time.Second)))
				call("complete", pending.ID, "https://gateway.invalid", true)
				if expired := call("status", pending.ID, "", false); expired.Status != "expired" {
					t.Fatal("gateway challenge did not expire")
				}
				pending = call("start", "", "", false)
			}
			checkSSE := observeGatewayAuthSSE(t, c, session, marker)
			if submitted := call("complete", pending.ID, "https://gateway.invalid", false); submitted.Status != "submitting" {
				t.Fatal("gateway completion was not accepted")
			}
			deadline := time.Now().Add(time.Minute)
			for {
				completion := call("status", pending.ID, "", false)
				if completion.Status == "completed" {
					break
				}
				if completion.Status != "submitting" || time.Now().After(deadline) {
					t.Fatalf("gateway authentication ended with status %q", completion.Status)
				}
				time.Sleep(250 * time.Millisecond)
			}
			call("complete", pending.ID, "https://gateway.invalid", true)

			checkSSE()

			var history json.RawMessage
			request(t, c, http.MethodGet, "/"+url.PathEscape(session)+"/messages", nil, &history, http.StatusOK)
			if strings.Contains(string(history), marker) {
				t.Fatal("gateway credential appeared in session history")
			}
			runnerID := waitForDinDRunnerID(t, c, session, pool, 90*time.Second)
			podName := networkSandboxPodName(t, namespace, runnerID)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			logs, err := apitest.KubectlCommand(ctx, namespace, "logs", podName, "-c", "agentapi").Output()
			if err != nil {
				t.Fatal("could not inspect adapter and bridge logs")
			}
			if strings.Contains(string(logs), marker) {
				t.Fatal("gateway credential appeared in adapter or bridge logs")
			}
		})
	}
}

func startGatewayAuthSession(t *testing.T, c *apitest.Client, pool, agentType string) string {
	t.Helper()
	tag := "acp-gateway-" + apitest.UniqueName()
	// Interactive launches default to elicitation only. Request the same narrow
	// allowlist for every adapter so Pi exercises capability filtering too.
	var profile struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": tag, "scope": "user", "is_default": false,
		"config": map[string]any{
			"acp_capabilities": map[string][]string{"interactive": {"auth.gateway"}},
		},
	}, &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("missing gateway profile ID")
	}
	cleanupAuthorizationResource(t, c, "/session-profiles/"+url.PathEscape(profile.ID))

	var created struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user", "session_profile_id": profile.ID, "tags": map[string]string{"e2e_run": tag},
		"params": map[string]any{
			"pool": pool, "agent_type": agentType, "session_ttl": "20m",
			"docker": map[string]any{"enabled": false},
		},
	}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if created.SessionID == "" {
		t.Fatal("missing session ID")
	}
	t.Cleanup(func() {
		deleteAndWaitForNoRunnerOwner(t, c, "/sessions/"+url.PathEscape(created.SessionID), created.SessionID, 2*time.Minute)
	})
	waitForSessionStatus(t, c, tag, created.SessionID, 4*time.Minute, "active", "running", "stable")
	return created.SessionID
}

func observeGatewayAuthSSE(t *testing.T, c *apitest.Client, session, marker string) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/acp", nil)
	if err != nil {
		t.Fatal("could not construct ACP SSE request")
	}
	req.Header.Set("Acp-Session-Id", session)
	req.Header.Set("Last-Event-Id", "-1")
	switch os.Getenv("E2E_AUTH_TYPE") {
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+os.Getenv("E2E_AUTH_VALUE"))
	case "api-key":
		req.Header.Set("X-API-Key", os.Getenv("E2E_AUTH_VALUE"))
	}
	streamClient := &http.Client{Transport: c.HTTP.Transport, CheckRedirect: c.HTTP.CheckRedirect}
	res, err := streamClient.Do(req)
	if err != nil {
		t.Fatal("could not open ACP SSE stream")
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	if res.StatusCode != http.StatusOK {
		t.Fatalf("ACP SSE returned HTTP %d", res.StatusCode)
	}
	reader := bufio.NewReader(res.Body)
	first, err := reader.ReadString('\n')
	if err != nil {
		t.Fatal("ACP SSE returned no events")
	}
	type capture struct {
		events []byte
		err    error
	}
	captured := make(chan capture, 1)
	go func() {
		events, err := io.ReadAll(io.LimitReader(reader, 1<<20))
		captured <- capture{events: events, err: err}
	}()
	return func() {
		t.Helper()
		cancel()
		result := <-captured
		if result.err != nil && !errors.Is(result.err, context.Canceled) {
			t.Fatal("could not read ACP SSE stream")
		}
		if strings.Contains(first+string(result.events), marker) {
			t.Fatal("gateway credential appeared in ACP SSE")
		}
	}
}
