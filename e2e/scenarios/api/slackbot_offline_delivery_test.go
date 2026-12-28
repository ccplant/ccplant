//go:build e2e

package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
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
	RelayCursor *string  `json:"relay_cursor"`
	Session     *struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Reused bool   `json:"reused"`
	} `json:"session"`
}

type slackBotRelayFrame struct {
	Method string `json:"method"`
	Params struct {
		Update struct {
			Kind    string `json:"sessionUpdate"`
			Content json.RawMessage
		}
	}
}

func (f slackBotRelayFrame) agentText() string {
	// ACP tool calls use an array for content. Decode only assistant text blocks.
	update := f.Params.Update
	if f.Method != "session/update" || update.Kind != "agent_message_chunk" {
		return ""
	}
	var content struct{ Type, Text string }
	if json.Unmarshal(update.Content, &content) != nil || content.Type != "text" {
		return ""
	}
	return content.Text
}

// TestSlackBotOfflineDelivery verifies the production Slack event path without
// a Slack workspace. The simulation endpoint replaces only Socket Mode and the
// Slack Web API boundary; session creation and reuse remain real.
func TestSlackBotOfflineDelivery(t *testing.T) {
	testSlackBotOfflineDelivery(t, false, false)
}

func TestSlackBotInitialReplyReplay(t *testing.T) {
	testSlackBotOfflineDelivery(t, true, false)
}

func TestSlackBotSharedCredentialThreadReuse(t *testing.T) {
	testSlackBotOfflineDelivery(t, false, true)
}

func testSlackBotOfflineDelivery(t *testing.T, verifyReplay, verifySharedCredential bool) {
	t.Helper()
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate the SlackBot session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the preview Session Manager pool")
	}
	agentType := envOrDefault("E2E_PARAM_AGENT_TYPE", "pi")
	workerToken := os.Getenv("E2E_SLACK_WORKER_TOKEN")
	if verifyReplay && workerToken == "" {
		t.Fatal("E2E_SLACK_WORKER_TOKEN is required")
	}

	c := client(t)
	name := apitest.UniqueName()
	channelName := "slackbot-" + name
	// Independent nonces prevent a replayed first answer satisfying the second turn.
	replyMarker := strings.TrimPrefix(apitest.UniqueName(), "e2e-")
	firstReplyMarker := strings.TrimPrefix(name, "e2e-")
	rootTS := fmt.Sprintf("%d.000001", time.Now().Unix())
	searchPath := "/search?scope=user&tag.e2e_run=" + url.QueryEscape(name)
	var botPath string
	var profilePath string
	var secretPath string
	t.Cleanup(func() {
		if botPath != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			err := c.Do(ctx, http.MethodDelete, botPath, nil, nil, http.StatusNoContent, http.StatusNotFound)
			cancel()
			if err != nil {
				t.Errorf("delete SlackBot: %v", err)
			}
		}
		if secretPath != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			err := c.Do(ctx, http.MethodDelete, secretPath, nil, nil, http.StatusNoContent, http.StatusNotFound)
			cancel()
			if err != nil {
				t.Errorf("delete SlackBot Settings Secret: %v", err)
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
	profileConfig := map[string]any{
		// The pool exists only in the profile. This catches remote workers
		// dropping session_profile_id before the authoritative /start call.
		"pool": pool,
		"params": map[string]any{
			"agent_type":  agentType,
			"session_ttl": "15m", "docker": map[string]any{"enabled": false},
		},
	}
	if sourceProfile := strings.TrimSpace(os.Getenv("E2E_PARAM_SOURCE_SESSION_PROFILE_ID")); sourceProfile != "" {
		profileConfig["source_session_profile_id"] = sourceProfile
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": name + "-profile", "scope": "user", "is_default": false, "config": profileConfig,
	}, &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("created Session Profile has no ID")
	}
	profilePath = "/session-profiles/" + url.PathEscape(profile.ID)

	initialTemplate := "Reply with exactly this marker and no other text: {{.event.text}}"
	if verifySharedCredential {
		initialTemplate = `{{""}}`
	}
	botConfig := map[string]any{
		// Keep the bot paused so no Socket Mode worker can contact Slack. Each
		// synthetic request opts into active event evaluation locally.
		"name": name, "scope": "user", "status": "paused",
		// This personal fixture must not depend on unrelated team settings.
		"teams":                 []string{},
		"allowed_event_types":   []string{"app_mention", "message"},
		"allowed_channel_names": []string{channelName},
		// Tokens satisfy normal SlackBot configuration but are never sent to Slack.
		"bot_token": "xoxb-" + name,
		"app_token": "xapp-" + name,
		"session_config": map[string]any{
			"session_profile_id":       profile.ID,
			"initial_message_template": initialTemplate,
			"reuse_message_template":   "Reply with exactly this marker and no other text: {{.event.text}}",
			"tags":                     map[string]string{"e2e_run": name},
			// agent_type intentionally exists only in the profile. This catches a
			// SlackBot fallback overriding the authoritative profile resolution.
		},
	}
	if verifyReplay {
		// Worker SSE requires an active bot. No App token means this fixture
		// cannot establish a Slack Socket Mode connection during the replay.
		delete(botConfig, "app_token")
	}
	if verifySharedCredential {
		var user struct {
			PrincipalID string `json:"principal_id"`
		}
		request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
		if user.PrincipalID == "" {
			t.Fatal("authenticated user has no principal ID")
		}
		collection := "/settings/" + url.PathEscape(user.PrincipalID) + "/secrets"
		var secret struct {
			ID string `json:"id"`
		}
		request(t, c, http.MethodPost, collection, map[string]any{
			"name":   name + "-slack",
			"values": map[string]string{"bot-token": "xoxb-" + name, "app-token": "xapp-" + name},
		}, &secret, http.StatusCreated)
		if secret.ID == "" {
			t.Fatal("created Settings Secret has no ID")
		}
		secretPath = collection + "/" + url.PathEscape(secret.ID)
		botConfig["secret"] = map[string]string{"secret_id": secret.ID}
		botConfig["allowed_user_ids"] = []string{"U-E2E", "U-E2E-REPLY"}
	}
	var created slackBotState
	request(t, c, http.MethodPost, "/slackbots", botConfig, &created, http.StatusCreated)
	if created.ID == "" || created.Status != "paused" {
		t.Fatalf("unexpected created SlackBot: %+v", created)
	}
	botPath = "/slackbots/" + url.PathEscape(created.ID)

	first := simulateSlackBotDelivery(t, c, botPath, channelName, rootTS, "", firstReplyMarker)
	if first.DryRun || first.Decision != "create_or_reuse" || first.Session == nil || first.Session.ID == "" || first.Session.Reused {
		t.Fatalf("initial offline delivery did not create a session: %+v", first)
	}
	sessionID := first.Session.ID
	if verifySharedCredential {
		// Slack can route a reply as soon as the session assignment is visible,
		// including while the runner is still being provisioned.
		waitForSessionStatus(t, c, name, sessionID, 90*time.Second, "creating", "starting", "active", "running", "stable")
		// The simulated worker receives the event under the credential group
		// key. The existing session stores the registered SlackBot ID.
		var followUp slackBotDeliverySimulation
		request(t, c, http.MethodPost, botPath+"/simulate", map[string]any{
			"dry_run": false, "assume_active": true, "bot_user_id": "U-BOT",
			"team_id": "T-E2E", "channel_name": channelName,
			"event": map[string]string{
				"type": "message", "channel": "C-E2E", "user": "U-E2E-REPLY",
				"text": "continue in this thread", "ts": fmt.Sprintf("%d.000003", time.Now().Unix()), "thread_ts": rootTS,
			},
		}, &followUp, http.StatusOK)
		if len(followUp.Errors) != 0 || followUp.Decision != "create_or_reuse" ||
			!slices.Contains(followUp.SideEffects, "send_message_to_session") ||
			slices.Contains(followUp.SideEffects, "create_or_reuse_session") {
			t.Fatalf("credential group did not route the unmentioned reply to the existing session: %+v", followUp)
		}
		sessions := webhookSessions(t, c, searchPath)
		if len(sessions) != 1 || sessions[0].SessionID != sessionID {
			t.Fatalf("thread reply did not preserve exactly one session: %+v", sessions)
		}
		return
	}
	waitForSessionStatus(t, c, name, sessionID, 4*time.Minute, "active", "running", "stable")
	// A personal sender may not enumerate runners. Restrict the optional
	// administrator credential to this inventory check only.
	inventory := c
	if bearer := strings.TrimSpace(os.Getenv("E2E_RUNNER_ADMIN_BEARER")); bearer != "" {
		inventory = c.WithBearer(bearer)
	}
	waitForSingleRunningOwner(t, inventory, sessionID, pool, 90*time.Second)
	waitForSlackBotRouteReply(t, c, sessionID, firstReplyMarker, 3*time.Minute)
	if verifyReplay {
		if first.RelayCursor == nil || *first.RelayCursor != "-1" {
			t.Fatal("new SlackBot session did not request replay from the beginning")
		}
		query := url.Values{
			"slackbot_id": {created.ID}, "channel": {"C-E2E"}, "thread_ts": {rootTS},
			"workspace_id": {"T-E2E"}, "member_id": {"U-E2E"},
		}
		events := "/internal/slack-worker/sessions/" + url.PathEscape(sessionID) + "/events?" + query.Encode()
		requestSlackWorker(t, c, workerToken, http.MethodGet, events, nil, nil, http.StatusForbidden)
		request(t, c, http.MethodPut, botPath, map[string]string{"status": "active"}, nil, http.StatusOK)
		waitForSlackBotReplayedReply(t, c, sessionID, query, workerToken, *first.RelayCursor, firstReplyMarker)
		request(t, c, http.MethodPut, botPath, map[string]string{"status": "paused"}, nil, http.StatusOK)
		requestSlackWorker(t, c, workerToken, http.MethodGet, events, nil, nil, http.StatusForbidden)
	}

	secondTS := fmt.Sprintf("%d.000002", time.Now().Unix())
	second := simulateSlackBotDelivery(t, c, botPath, channelName, secondTS, rootTS, replyMarker)
	if second.DryRun || second.Decision != "create_or_reuse" {
		t.Fatalf("reused offline delivery was not admitted: %+v", second)
	}
	// With the bot paused again, a recorded side effect alone is not a reply.
	if second.Session == nil || second.Session.ID != sessionID || !second.Session.Reused {
		t.Fatal("offline delivery did not reuse the original session")
	}
	waitForSlackBotRouteReply(t, c, sessionID, replyMarker, 3*time.Minute)
	if verifyReplay && (second.RelayCursor == nil || *second.RelayCursor != "") {
		t.Fatal("reused SlackBot session should subscribe without replaying its history")
	}

	sessions := webhookSessions(t, c, searchPath)
	if len(sessions) != 1 || sessions[0].SessionID != sessionID {
		t.Fatalf("offline delivery did not preserve exactly one session: %+v", sessions)
	}
}

func waitForSlackBotReplayedReply(t *testing.T, c *apitest.Client, sessionID string, query url.Values, token, cursor, marker string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	endpoint := c.BaseURL + "/internal/slack-worker/sessions/" + url.PathEscape(sessionID) + "/events?" + query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		t.Fatal("cannot create Slack relay SSE request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Last-Event-ID", cursor)
	res, err := c.HTTP.Do(req)
	if err != nil {
		t.Fatal("Slack relay SSE request failed")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("Slack relay SSE returned HTTP %d, expected an event stream", res.StatusCode)
	}
	scanner := bufio.NewScanner(res.Body)
	scanner.Buffer(make([]byte, 64*1024), 2*1024*1024)
	var reply strings.Builder
	for scanner.Scan() {
		raw, ok := strings.CutPrefix(scanner.Text(), "data: ")
		if !ok {
			continue
		}
		var frame slackBotRelayFrame
		if json.Unmarshal([]byte(raw), &frame) == nil {
			reply.WriteString(frame.agentText())
			if strings.Contains(reply.String(), marker) {
				return
			}
		}
	}
	t.Fatalf("Slack relay SSE did not replay the first reply: %v", scanner.Err())
}

func waitForSlackBotRouteReply(t *testing.T, c *apitest.Client, sessionID, marker string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	path := "/" + url.PathEscape(sessionID) + "/messages"
	var lastErr error
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		var history struct {
			Messages []slackBotRelayFrame `json:"messages"`
		}
		err := c.Do(ctx, http.MethodGet, path, nil, &history, http.StatusOK)
		cancel()
		if err != nil {
			lastErr = err
		} else {
			var reply strings.Builder
			for _, frame := range history.Messages {
				reply.WriteString(frame.agentText())
			}
			if strings.Contains(reply.String(), marker) {
				return
			}
			lastErr = fmt.Errorf("assistant reply with marker %q is not present yet", marker)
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

func Example_mixedSlackRelayHistory() {
	var frames []slackBotRelayFrame
	err := json.Unmarshal([]byte(`[
		{"method":"session/update","params":{"update":{"sessionUpdate":"tool_call","content":[]}}},
		{"method":"session/update","params":{"update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"prompt"}}}},
		{"method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"reply"}}}}
	]`), &frames)
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, frame := range frames {
		fmt.Print(frame.agentText())
	}
	// Output: reply
}
