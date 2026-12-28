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
				prompt = "Plan only. No tools or questions. Return exactly this proposed plan, " +
					"including both delimiter lines, without a code fence:\n" +
					"<proposed_plan>\n# Documentation cleanup\n1. Review checklist\n2. Finish checklist\n</proposed_plan>"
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
			if agent == "claude-acp" {
				profile := strings.TrimSpace(os.Getenv("E2E_PARAM_CLAUDE_SESSION_PROFILE_ID"))
				if profile == "" {
					profile = createClaudePlanProfile(t, c, pool, tag)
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
			if agent == "codex-acp" {
				waitForSessionStatus(t, c, tag, created.SessionID, 4*time.Minute, "active", "stable", "running")
				promptCodexInPlanMode(t, c, sessionID, prompt)
			}
			waitForACPPlanTranscript(t, c, sessionID, reply, agent)
		})
	}
}

//go:embed testdata/acp_plan_model.cjs
var claudePlanModel string

// Keep the adapter, tools, credential provisioning and ACP history real. Only
// the upstream Messages endpoint is local to this session's network namespace.
func createClaudePlanProfile(t *testing.T, c *apitest.Client, pool, tag string) string {
	t.Helper()
	var profile struct {
		ID string `json:"id"`
	}
	// Keep the script outside the command wrapper template syntax.
	wrapper := "echo " + base64.StdEncoding.EncodeToString([]byte(claudePlanModel)) + " | base64 -d | node &\nexec {{ .Command }}"
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": tag, "scope": "user", "is_default": false,
		"config": map[string]any{
			"pool": pool, "command_wrapper_template": wrapper,
			"params": map[string]string{"agent_type": "claude-acp", "claude_auth_mode": "anthropic_compatible"},
			"claude_connection": map[string]string{
				"mode": "anthropic_compatible", "authentication": "api_key",
				"api_key": "acp-plan-loopback-fixture", "model": "claude-sonnet-4-5",
				"base_url": "http://127.0.0.1:19678", "endpoint_path": "/v1/messages",
			},
		},
	}, &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("missing Claude plan profile ID")
	}
	cleanupAuthorizationResource(t, c, "/session-profiles/"+url.PathEscape(profile.ID))
	return profile.ID
}

func promptCodexInPlanMode(t *testing.T, c *apitest.Client, sessionID, prompt string) {
	t.Helper()
	path := "/" + sessionID
	var session struct {
		ID string `json:"sessionId"`
	}
	request(t, c, http.MethodGet, path+"/session", nil, &session, http.StatusOK)
	if session.ID == "" {
		t.Fatal("Codex ACP bridge did not expose a sessionId")
	}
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
		"params": map[string]any{"sessionId": session.ID, "configId": "collaboration_mode", "value": "plan"},
	}, &mode, http.StatusOK)
	for _, option := range mode.Result.ConfigOptions {
		if option.ID == "collaboration_mode" && option.CurrentValue == "plan" {
			request(t, c, http.MethodPost, path+"/rpc", map[string]any{
				"jsonrpc": "2.0", "id": 2, "method": "session/prompt",
				"params": map[string]any{
					"sessionId": session.ID,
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
