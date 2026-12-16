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
			prompt := "Use your native checklist planning tool to create two steps named " +
				"Review checklist and Finish checklist. Mark both completed, then reply exactly " + reply + "."
			if agent == "pi" {
				prompt = "Reply exactly " + reply + " without using tools."
			}
			var created struct {
				SessionID string `json:"session_id"`
			}
			request(t, c, http.MethodPost, "/start", map[string]any{
				"scope": "user",
				"tags":  map[string]string{"e2e_run": tag},
				"params": map[string]any{
					"pool": pool, "agent_type": agent, "session_ttl": "10m",
					"message": prompt, "docker": map[string]any{"enabled": false},
				},
			}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
			if created.SessionID == "" {
				t.Fatal("start response did not contain session_id")
			}
			sessionID := url.PathEscape(created.SessionID)
			t.Cleanup(func() {
				deleteAndWaitForNoRunnerOwner(t, c, "/sessions/"+sessionID, created.SessionID, 2*time.Minute)
			})
			waitForACPPlanTranscript(t, c, sessionID, reply, agent != "pi")
		})
	}
}

func waitForACPPlanTranscript(t *testing.T, c *apitest.Client, sessionID, reply string, wantPlan bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Minute)
	var lastErr error
	for time.Now().Before(deadline) {
		var history struct {
			Messages []struct {
				Params struct {
					Update struct {
						Kind    string          `json:"sessionUpdate"`
						Content json.RawMessage `json:"content"`
						Plan    struct {
							ID      string `json:"planId"`
							Type    string `json:"type"`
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
			var hasPlan, hasCompletedChecklist bool
			for _, message := range history.Messages {
				update := message.Params.Update
				switch update.Kind {
				case "agent_message_chunk":
					var content struct {
						Text string `json:"text"`
					}
					if json.Unmarshal(update.Content, &content) == nil {
						answer.WriteString(content.Text)
					}
				case "plan_removed":
					hasPlan = true
				case "plan_update":
					hasPlan = true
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
			if strings.Contains(answer.String(), reply) && hasPlan == wantPlan && hasCompletedChecklist == wantPlan {
				return
			}
			lastErr = fmt.Errorf("response received=%t, identified plan=%t, completed checklist=%t (want plan=%t)",
				strings.Contains(answer.String(), reply), hasPlan, hasCompletedChecklist, wantPlan)
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("ACP transcript did not produce expected evidence: %v", lastErr)
}
