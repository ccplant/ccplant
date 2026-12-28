//go:build e2e

package api_test

import (
	"context"
	_ "embed"
	"encoding/base64"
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

func TestACPPlanOperations(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate real ACP sessions")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the dedicated preview pool")
	}

	for _, agent := range []string{"codex-acp", "claude-acp", "pi"} {
		t.Run(agent, func(t *testing.T) {
			c := client(t)
			tag := "acp-plan-" + apitest.UniqueName()
			const reply = "ACP PLAN QA DONE"
			var prompt string
			switch agent {
			case "codex-acp":
				// Codex emits a plan item only for a proposed_plan block in Plan mode.
				prompt = "This is a standalone text formatting exercise about a picnic, unrelated to any project. " +
					"All input is below. No tools or questions. Return exactly this proposed plan, " +
					"including both delimiter lines, without a code fence:\n" +
					"<proposed_plan>\n# Picnic preparation\n1. Review checklist\n2. Finish checklist\n</proposed_plan>"
			case "claude-acp":
				prompt = "Invoke only built-in checklist tools (TodoWrite, or TaskCreate and TaskUpdate). " +
					"Create two items named Review checklist and Finish checklist, then mark both items " +
					"completed using the checklist tool. Reply exactly " + reply + "."
			case "pi":
				// The preview's mock model supports echo; real models can echo the same marker.
				prompt = "echo(" + reply + ")"
			}
			var created struct {
				SessionID string `json:"session_id"`
			}
			params := map[string]any{
				"pool": pool, "agent_type": agent, "session_ttl": "10m",
				"docker": map[string]any{"enabled": false},
			}
			if agent != "codex-acp" {
				params["message"] = prompt
			}
			start := map[string]any{
				"scope":  "user",
				"tags":   map[string]string{"e2e_run": tag},
				"params": params,
			}
			// Pi has no plan capability. Keep its configured model connection
			// and verify both the negotiated offer and the normal response.
			if agent != "pi" {
				profile := ""
				if agent == "claude-acp" {
					profile = strings.TrimSpace(os.Getenv("E2E_PARAM_CLAUDE_SESSION_PROFILE_ID"))
				}
				if profile == "" {
					profile = createACPPlanProfile(t, c, pool, tag, agent)
				}
				start["session_profile_id"] = profile
			}
			request(t, c, http.MethodPost, "/start", start, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
			if created.SessionID == "" {
				t.Fatal("start response did not contain session_id")
			}
			sessionID := url.PathEscape(created.SessionID)
			t.Cleanup(func() {
				deleteAndWaitForNoRunnerOwner(t, c, "/sessions/"+sessionID, created.SessionID, 2*time.Minute)
			})
			waitForSessionStatus(t, c, tag, created.SessionID, 4*time.Minute, "active", "stable", "running")
			bridgeID := checkACPPlanOffer(t, c, sessionID, agent)
			if agent == "codex-acp" {
				promptCodexInPlanMode(t, c, sessionID, bridgeID, prompt)
			}
			waitForACPPlanTranscript(t, c, sessionID, reply, agent)
		})
	}
}

//go:embed testdata/acp_plan_model.cjs
var claudePlanModel string

// Interactive launches default to elicitation only. Opt in to plan events.
func createACPPlanProfile(t *testing.T, c *apitest.Client, pool, tag, agent string) string {
	t.Helper()
	config := map[string]any{
		"pool":             pool,
		"acp_capabilities": map[string][]string{"interactive": {"plan"}},
	}
	if agent == "claude-acp" {
		// Only the upstream Messages endpoint is local to this session.
		// Keep the script outside the command wrapper template syntax.
		config["command_wrapper_template"] = "echo " + base64.StdEncoding.EncodeToString([]byte(claudePlanModel)) + " | base64 -d | node &\nexec {{ .Command }}"
		config["params"] = map[string]string{"agent_type": agent, "claude_auth_mode": "anthropic_compatible"}
		config["claude_connection"] = map[string]string{
			"mode": "anthropic_compatible", "authentication": "api_key",
			"api_key": "acp-plan-loopback-fixture", "model": "claude-sonnet-4-5",
			// The fixture serves the native Messages path. Leave endpoint_path unset
			// so Claude connects directly without a path-rewriting relay.
			"base_url": "http://127.0.0.1:19678",
		}
	}
	var profile struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": tag, "scope": "user", "is_default": false, "config": config,
	}, &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("missing ACP plan profile ID")
	}
	cleanupAuthorizationResource(t, c, "/session-profiles/"+url.PathEscape(profile.ID))
	return profile.ID
}

func checkACPPlanOffer(t *testing.T, c *apitest.Client, sessionID, agent string) string {
	t.Helper()
	var session struct {
		ID         string `json:"sessionId"`
		Negotiated struct {
			Client *struct {
				Plan *struct{} `json:"plan"`
			} `json:"clientCapabilities"`
		} `json:"negotiatedCapabilities"`
	}
	request(t, c, http.MethodGet, "/"+sessionID+"/session", nil, &session, http.StatusOK)
	if session.ID == "" || session.Negotiated.Client == nil {
		t.Fatalf("%s ACP bridge did not expose session ID and client capabilities", agent)
	}
	if offered := session.Negotiated.Client.Plan != nil; offered != (agent != "pi") {
		t.Fatalf("%s: unexpected ACP plan offer=%t; check the selected profile's interactive capabilities", agent, offered)
	}
	return session.ID
}

func promptCodexInPlanMode(t *testing.T, c *apitest.Client, sessionID, bridgeID, prompt string) {
	t.Helper()
	path := "/" + sessionID
	var mode struct {
		Result struct {
			ConfigOptions []struct {
				ID           string `json:"id"`
				CurrentValue string `json:"currentValue"`
			} `json:"configOptions"`
		} `json:"result"`
	}
	request(t, c, http.MethodPost, path+"/rpc", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "session/set_config_option",
		"params": map[string]any{"sessionId": bridgeID, "configId": "collaboration_mode", "value": "plan"},
	}, &mode, http.StatusOK)
	for _, option := range mode.Result.ConfigOptions {
		if option.ID == "collaboration_mode" && option.CurrentValue == "plan" {
			request(t, c, http.MethodPost, path+"/rpc", map[string]any{
				"jsonrpc": "2.0", "id": 2, "method": "session/prompt",
				"params": map[string]any{
					"sessionId": bridgeID,
					"prompt":    []map[string]string{{"type": "text", "text": prompt}},
				},
			}, nil, http.StatusAccepted)
			return
		}
	}
	t.Fatal("Codex did not enter plan collaboration mode")
}

func waitForACPPlanTranscript(t *testing.T, c *apitest.Client, sessionID, reply, agent string) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Minute)
	var lastErr error
	for time.Now().Before(deadline) {
		var history struct {
			Messages []struct {
				Error *struct {
					Message string `json:"message"`
				} `json:"error"`
				Result struct {
					StopReason string `json:"stopReason"`
				} `json:"result"`
				Params struct {
					Update struct {
						Kind    string          `json:"sessionUpdate"`
						Content json.RawMessage `json:"content"`
						Plan    struct {
							ID      string `json:"planId"`
							Type    string `json:"type"`
							Content string `json:"content"`
							Entries []struct {
								Content string `json:"content"`
								Status  string `json:"status"`
							} `json:"entries"`
						} `json:"plan"`
					} `json:"update"`
				} `json:"params"`
			} `json:"messages"`
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		lastErr = c.Do(ctx, http.MethodGet, "/"+sessionID+"/messages", nil, &history, http.StatusOK)
		cancel()
		if lastErr == nil {
			var answer strings.Builder
			var hasPlan, hasCompletedChecklist, hasMarkdown, turnEnded bool
			for _, message := range history.Messages {
				if message.Error != nil && strings.Contains(message.Error.Message, "Authentication required") {
					t.Fatalf("%s requires model authentication in the selected Session Profile", agent)
				}
				turnEnded = turnEnded || message.Result.StopReason == "end_turn"
				update := message.Params.Update
				switch update.Kind {
				case "agent_message_chunk":
					var content struct {
						Text string `json:"text"`
					}
					if json.Unmarshal(update.Content, &content) == nil {
						answer.WriteString(content.Text)
					}
				case "plan", "plan_removed":
					hasPlan = true
				case "plan_update":
					hasPlan = true
					if update.Plan.ID != "" && update.Plan.Type == "markdown" {
						content := strings.ToLower(update.Plan.Content)
						hasMarkdown = hasMarkdown ||
							(strings.Contains(content, "review checklist") && strings.Contains(content, "finish checklist"))
					}
					completed := 0
					for _, entry := range update.Plan.Entries {
						if entry.Status == "completed" && entry.Content != "" {
							completed++
						}
					}
					hasCompletedChecklist = hasCompletedChecklist ||
						(update.Plan.ID != "" && update.Plan.Type == "items" && completed >= 2)
				}
			}
			replied := strings.Contains(answer.String(), reply)
			if (agent == "codex-acp" && turnEnded && hasMarkdown) ||
				(agent == "claude-acp" && replied && hasCompletedChecklist) ||
				(agent == "pi" && replied && !hasPlan) {
				return
			}
			lastErr = fmt.Errorf("%s: response received=%t, identified plan=%t, Markdown plan=%t, completed checklist=%t, turn ended=%t",
				agent, replied, hasPlan, hasMarkdown, hasCompletedChecklist, turnEnded)
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("ACP transcript did not produce expected evidence: %v", lastErr)
}
