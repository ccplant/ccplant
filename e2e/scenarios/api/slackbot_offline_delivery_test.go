//go:build e2e

package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

type slackBotDeliverySimulation struct {
	DryRun      bool     `json:"dry_run"`
	Decision    string   `json:"decision"`
	SideEffects []string `json:"side_effects"`
	Errors      []string `json:"errors"`
	Session     *struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Reused bool   `json:"reused"`
	} `json:"session"`
}

// TestSlackBotOfflineDelivery verifies the production Slack event path without
// a Slack workspace. The simulation endpoint replaces only Socket Mode and the
// Slack Web API boundary; session creation and reuse remain real.
func TestSlackBotOfflineDelivery(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate the SlackBot session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the preview Session Manager pool")
	}
	agentType := envOrDefault("E2E_PARAM_AGENT_TYPE", "pi")

	c := client(t)
	name := apitest.UniqueName()
	channelName := "slackbot-" + name
	replyMarker := name + "-relay-reply"
	rootTS := fmt.Sprintf("%d.000001", time.Now().Unix())
	searchPath := "/search?scope=user&tag.e2e_run=" + url.QueryEscape(name)
	var botPath string
	var profilePath string
	t.Cleanup(func() {
		if botPath != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			err := c.Do(ctx, http.MethodDelete, botPath, nil, nil, http.StatusNoContent, http.StatusNotFound)
			cancel()
			if err != nil {
				t.Errorf("delete SlackBot: %v", err)
			}
		}
		cleanupSlackBotDeliverySessions(t, c, searchPath)
		if profilePath != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			err := c.Do(ctx, http.MethodDelete, profilePath, nil, nil, http.StatusNoContent, http.StatusNotFound)
			cancel()
			if err != nil {
				t.Errorf("delete Session Profile: %v", err)
			}
		}
	})

	var profile struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": name + "-profile", "scope": "user", "is_default": false,
		"config": map[string]any{
			// The pool exists only in the profile. This catches remote workers
			// dropping session_profile_id before the authoritative /start call.
			"pool": pool,
			"params": map[string]any{
				"agent_type":  agentType,
				"session_ttl": "15m", "docker": map[string]any{"enabled": false},
			},
		},
	}, &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("created Session Profile has no ID")
	}
	profilePath = "/session-profiles/" + url.PathEscape(profile.ID)

	var created slackBotState
	request(t, c, http.MethodPost, "/slackbots", map[string]any{
		// Keep the bot paused so no Socket Mode worker can contact Slack. Each
		// synthetic request opts into active event evaluation locally.
		"name": name, "scope": "user", "status": "paused",
		"allowed_event_types":   []string{"app_mention", "message"},
		"allowed_channel_names": []string{channelName},
		// Tokens satisfy normal SlackBot configuration but are never sent to Slack.
		"bot_token": "xoxb-" + name,
		"app_token": "xapp-" + name,
		"session_config": map[string]any{
			"session_profile_id":       profile.ID,
			"initial_message_template": "Offline SlackBot initial event: {{.event.text}}",
			"reuse_message_template":   "Reply with exactly this marker and no other text: {{.event.text}}",
			"tags":                     map[string]string{"e2e_run": name},
			// SlackBot sets its own default agent type before profile resolution,
			// so make the scenario's requested agent explicit at this boundary.
			"params": map[string]any{"agent_type": agentType},
		},
	}, &created, http.StatusCreated)
	if created.ID == "" || created.Status != "paused" {
		t.Fatalf("unexpected created SlackBot: %+v", created)
	}
	botPath = "/slackbots/" + url.PathEscape(created.ID)

	first := simulateSlackBotDelivery(t, c, botPath, channelName, rootTS, "", "create a session")
	if first.DryRun || first.Decision != "create_or_reuse" || first.Session == nil || first.Session.ID == "" || first.Session.Reused {
		t.Fatalf("initial offline delivery did not create a session: %+v", first)
	}
	sessionID := first.Session.ID
	waitForSessionStatus(t, c, name, sessionID, 4*time.Minute, "active", "running", "stable")
	waitForSingleRunningOwner(t, c, sessionID, pool, 90*time.Second)

	secondTS := fmt.Sprintf("%d.000002", time.Now().Unix())
	second := simulateSlackBotDelivery(t, c, botPath, channelName, secondTS, rootTS, replyMarker)
	if second.DryRun || second.Decision != "create_or_reuse" || second.Session == nil {
		t.Fatalf("reused offline delivery was not admitted: %+v", second)
	}
	if second.Session.ID != sessionID || !second.Session.Reused {
		t.Fatalf("offline delivery created another session: first=%q second=%+v", sessionID, second.Session)
	}
	waitForSlackBotRouteReply(t, c, sessionID, replyMarker, 3*time.Minute)

	sessions := webhookSessions(t, c, searchPath)
	if len(sessions) != 1 || sessions[0].SessionID != sessionID {
		t.Fatalf("offline delivery did not preserve exactly one session: %+v", sessions)
	}
}

func waitForSlackBotRouteReply(t *testing.T, c *apitest.Client, sessionID, marker string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	path := "/" + url.PathEscape(sessionID) + "/messages"
	var lastErr error
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		var messages any
		err := c.Do(ctx, http.MethodGet, path, nil, &messages, http.StatusOK)
		cancel()
		if err == nil && assistantMarkerPresent(messages, marker) {
			return
		}
		if err != nil {
			lastErr = err
		} else {
			lastErr = fmt.Errorf("agent_message_chunk with marker %q is not present yet", marker)
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("SlackBot routed reply did not become available: %v", lastErr)
}

func simulateSlackBotDelivery(t *testing.T, c *apitest.Client, botPath, channelName, ts, threadTS, text string) slackBotDeliverySimulation {
	t.Helper()
	var out slackBotDeliverySimulation
	request(t, c, http.MethodPost, botPath+"/simulate", map[string]any{
		"dry_run":       false,
		"assume_active": true,
		"team_id":       "T-E2E",
		"channel_name":  channelName,
		"event": map[string]string{
			"type": "app_mention", "channel": "C-E2E", "user": "U-E2E",
			"text": text, "ts": ts, "thread_ts": threadTS,
		},
	}, &out, http.StatusOK)
	if len(out.Errors) > 0 {
		t.Fatalf("offline SlackBot simulation failed: %+v", out)
	}
	return out
}

func cleanupSlackBotDeliverySessions(t *testing.T, c *apitest.Client, searchPath string) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for {
		sessions := webhookSessions(t, c, searchPath)
		for _, session := range sessions {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			err := c.Do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(session.SessionID), nil, nil,
				http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound)
			cancel()
			if err != nil {
				t.Errorf("delete SlackBot session %s: %v", session.SessionID, err)
			}
		}
		if len(sessions) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("SlackBot sessions remain: %+v", sessions)
			return
		}
		time.Sleep(2 * time.Second)
	}
}
