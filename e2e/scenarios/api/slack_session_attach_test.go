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

type deliveryTraceObservation struct {
	TraceID                 string `json:"trace_id"`
	JournalEventCount       int    `json:"journal_event_count"`
	ProjectedEventCount     int    `json:"projected_event_count"`
	EventProjectionComplete bool   `json:"event_projection_complete"`
	Deliveries              []struct {
		ID        string `json:"id"`
		Status    string `json:"status"`
		Attempts  int    `json:"attempts"`
		LastError string `json:"last_error"`
	} `json:"deliveries"`
	Events []struct {
		DeliveryID      string    `json:"delivery_id"`
		Sequence        int64     `json:"sequence"`
		Type            string    `json:"type"`
		Status          string    `json:"status"`
		Owner           string    `json:"owner"`
		LeaseGeneration int64     `json:"lease_generation"`
		Attempts        int       `json:"attempts"`
		Error           string    `json:"error"`
		CreatedAt       time.Time `json:"created_at"`
	} `json:"events"`
}

// TestSlackSessionAttach verifies the durable API boundary used by the
// @sessions and @attach commands without contacting Slack.
func TestSlackSessionAttach(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allocate the attached session")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the preview Session Manager pool")
	}
	workerToken := os.Getenv("E2E_SLACK_WORKER_TOKEN")
	if workerToken == "" {
		t.Fatal("E2E_SLACK_WORKER_TOKEN is required")
	}
	c := client(t)
	var user struct {
		PrincipalID string `json:"principal_id"`
	}
	request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.PrincipalID == "" {
		t.Fatal("authenticated user must have a principal_id")
	}

	workspaceID := envOrDefault("E2E_PARAM_SLACK_WORKSPACE_ID", "T-E2E")
	requestSlackWorker(t, c, workerToken, http.MethodPost, "/internal/slack-worker/managed-workspace",
		map[string]string{"workspace_id": workspaceID}, nil, http.StatusNoContent)
	settingsPath := "/settings/" + url.PathEscape(user.PrincipalID)
	var settings map[string]any
	request(t, c, http.MethodGet, settingsPath, nil, &settings, http.StatusOK)
	if settings["slack_identity"] != nil {
		t.Fatal("scenario requires a dedicated principal without an existing Slack identity")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, settingsPath+"/slack-identity", nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete Slack identity: %v", err)
		}
	})

	var challenge struct {
		Code        string `json:"code"`
		WorkspaceID string `json:"workspace_id"`
	}
	request(t, c, http.MethodPost, settingsPath+"/slack-identity/challenge", map[string]any{}, &challenge, http.StatusAccepted)
	memberID := fmt.Sprintf("UE2E%d", time.Now().UnixNano())
	requestSlackWorker(t, c, workerToken, http.MethodPost, "/internal/slack-worker/slack-identities/complete", map[string]string{
		"workspace_id": challenge.WorkspaceID, "member_id": memberID, "channel_type": "im",
		"event_id": fmt.Sprintf("EvAttach%d", time.Now().UnixNano()), "code": challenge.Code,
	}, nil, http.StatusNoContent)

	tag := apitest.UniqueName()
	var started searchSession
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user", "tags": map[string]string{"e2e_run": tag},
		"params": map[string]any{"pool": pool, "agent_type": envOrDefault("E2E_PARAM_AGENT_TYPE", "pi"), "docker": map[string]any{"enabled": false}},
	}, &started, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if started.SessionID == "" {
		t.Fatal("missing session ID")
	}
	sessionPath := "/sessions/" + url.PathEscape(started.SessionID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, sessionPath, nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete attached session: %v", err)
		}
	})
	waitForSessionStatus(t, c, tag, started.SessionID, 4*time.Minute, "active", "running", "stable")

	botID := "slack-home:" + user.PrincipalID
	commandQuery := "slackbot_id=" + url.QueryEscape(botID) + "&workspace_id=" + url.QueryEscape(challenge.WorkspaceID) + "&member_id=" + url.QueryEscape(memberID)
	var attachable []struct {
		ID string `json:"id"`
	}
	requestSlackWorker(t, c, workerToken, http.MethodGet, "/internal/slack-worker/attachable-sessions?"+commandQuery, nil, &attachable, http.StatusOK)
	found := false
	for _, session := range attachable {
		found = found || session.ID == started.SessionID
	}
	if !found {
		t.Fatalf("@sessions result did not include %s: %+v", started.SessionID, attachable)
	}

	channel, thread := "D"+strings.TrimPrefix(memberID, "U"), fmt.Sprintf("%d.000001", time.Now().Unix())
	assignment := map[string]string{
		"slackbot_id": botID, "channel": channel, "thread_ts": thread,
		"workspace_id": challenge.WorkspaceID, "member_id": memberID,
	}
	attachPath := "/internal/slack-worker/sessions/" + url.PathEscape(started.SessionID) + "/attach"
	requestSlackWorker(t, c, workerToken, http.MethodPost, attachPath, assignment, nil, http.StatusOK)

	exactQuery := "tag.slackbot_id=" + url.QueryEscape(botID) + "&tag.slack_channel=" + url.QueryEscape(channel) +
		"&tag.slack_thread_ts=" + url.QueryEscape(thread) + "&tag.slack_workspace_id=" + url.QueryEscape(challenge.WorkspaceID) +
		"&tag.slack_member_id=" + url.QueryEscape(memberID)
	var attached []struct {
		ID string `json:"id"`
	}
	requestSlackWorker(t, c, workerToken, http.MethodGet, "/internal/slack-worker/sessions?"+exactQuery, nil, &attached, http.StatusOK)
	if len(attached) != 1 || attached[0].ID != started.SessionID {
		t.Fatalf("attached thread did not resolve exactly one session: %+v", attached)
	}
	// The production default Socket Mode worker receives the thread event before
	// it knows the durable bot ID. The restricted API must discover that ID from
	// the exact attachment and still enforce workspace/member ownership.
	exactQueryWithoutBot := "tag.slack_channel=" + url.QueryEscape(channel) +
		"&tag.slack_thread_ts=" + url.QueryEscape(thread) + "&tag.slack_workspace_id=" + url.QueryEscape(challenge.WorkspaceID) +
		"&tag.slack_member_id=" + url.QueryEscape(memberID)
	attached = nil
	requestSlackWorker(t, c, workerToken, http.MethodGet, "/internal/slack-worker/sessions?"+exactQueryWithoutBot, nil, &attached, http.StatusOK)
	if len(attached) != 1 || attached[0].ID != started.SessionID {
		t.Fatalf("default worker could not discover the stored attachment bot: %+v", attached)
	}

	// Exercise the production Socket Mode ingress through the offline simulator.
	// The receiving connection is "default", while the durable attachment stores
	// slack-home:<owner>; attachment lookup must win before bot discovery.
	var simulationBot slackBotState
	simulationBotPath := ""
	request(t, c, http.MethodPost, "/slackbots", map[string]any{
		"name": apitest.UniqueName(), "scope": "user", "status": "paused",
		"allowed_event_types": []string{"message"},
	}, &simulationBot, http.StatusCreated)
	if simulationBot.ID == "" {
		t.Fatal("missing simulation SlackBot ID")
	}
	simulationBotPath = "/slackbots/" + url.PathEscape(simulationBot.ID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, simulationBotPath, nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete simulation SlackBot: %v", err)
		}
	})

	// The DM session picker must expose the live session as a one-click Block Kit
	// action. This observes the production message layout without contacting Slack.
	var picker slackBotSimulation
	request(t, c, http.MethodPost, simulationBotPath+"/simulate", map[string]any{
		"default_connection": true, "bot_user_id": "U-BOT", "team_id": challenge.WorkspaceID,
		"event": map[string]string{
			"type": "message", "channel": "D-E2E-PICKER", "channel_type": "im", "user": memberID,
			"text": "sessions", "ts": fmt.Sprintf("%d.000009", time.Now().Unix()),
		},
	}, &picker, http.StatusOK)
	if picker.Decision != "ignore" || !containsString(picker.SideEffects, "post_message_to_slack") {
		t.Fatalf("DM sessions command did not post the interactive picker: %+v", picker)
	}
	foundPickerAction := false
	selectedActionValue := ""
	for _, action := range picker.BlockActions {
		if action.ActionID != "ccplant_attach_session" || action.Text != "新しいスレッドで接続" {
			continue
		}
		var value struct {
			BotID     string `json:"bot_id"`
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal([]byte(action.Value), &value); err != nil {
			t.Fatalf("decode picker action: %v", err)
		}
		if value.BotID == botID && value.SessionID == started.SessionID {
			foundPickerAction = true
			selectedActionValue = action.Value
			break
		}
	}
	if !foundPickerAction {
		t.Fatalf("DM picker did not include a one-click action for session %s: %+v", started.SessionID, picker.BlockActions)
	}

	// Selecting the picker action must create a new bot root message, then move
	// the durable attachment to that returned timestamp. The picker message must
	// not become the conversation root.
	rootTS := fmt.Sprintf("%d.000010", time.Now().UnixNano())
	pickerMessageTS := fmt.Sprintf("%d.000009", time.Now().UnixNano())
	var selected slackBotSimulation
	request(t, c, http.MethodPost, simulationBotPath+"/simulate", map[string]any{
		"dry_run": false, "default_connection": true, "bot_user_id": "U-BOT", "team_id": challenge.WorkspaceID,
		"root_message_ts": rootTS,
		"block_interaction": map[string]string{
			"team_id": challenge.WorkspaceID, "channel_id": "D-E2E-PICKER", "user_id": memberID,
			"message_ts": pickerMessageTS, "action_id": "ccplant_attach_session", "value": selectedActionValue,
		},
		"event": map[string]string{
			"type": "message", "channel": "D-E2E-PICKER", "channel_type": "im", "user": memberID,
			"text": "sessions", "ts": pickerMessageTS,
		},
	}, &selected, http.StatusOK)
	if selected.Decision == "error" || len(selected.Errors) > 0 {
		t.Fatalf("session picker action failed: %+v", selected)
	}
	if len(selected.Posts) != 2 || selected.Posts[0].ThreadTS != "" || selected.Posts[1].ThreadTS != rootTS {
		t.Fatalf("picker action did not create a root followed by a threaded confirmation: %+v", selected.Posts)
	}
	if selected.Posts[0].Channel != "D-E2E-PICKER" || !strings.Contains(selected.Posts[0].Text, started.SessionID) {
		t.Fatalf("new root did not identify the selected session: %+v", selected.Posts[0])
	}
	var rootAttached []struct {
		ID string `json:"id"`
	}
	rootQuery := "tag.slack_channel=" + url.QueryEscape("D-E2E-PICKER") + "&tag.slack_thread_ts=" + url.QueryEscape(rootTS) +
		"&tag.slack_workspace_id=" + url.QueryEscape(challenge.WorkspaceID) + "&tag.slack_member_id=" + url.QueryEscape(memberID)
	requestSlackWorker(t, c, workerToken, http.MethodGet, "/internal/slack-worker/sessions?"+rootQuery, nil, &rootAttached, http.StatusOK)
	if len(rootAttached) != 1 || rootAttached[0].ID != started.SessionID {
		t.Fatalf("new root timestamp was not persisted as the exact attachment: %+v", rootAttached)
	}
	// Restore the original fixture assignment for the remaining routing and
	// delivery assertions in this composed scenario.
	requestSlackWorker(t, c, workerToken, http.MethodPost, attachPath, assignment, nil, http.StatusOK)

	// A synthetic Slack home bot intentionally has no persisted SlackBot row or
	// session_config. Select a preview-isolated profile through the durable
	// slackbot_id tag instead of inheriting a default whose pool may not exist in
	// the PR environment.
	var homeProfile struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": apitest.UniqueName() + "-slack-home", "scope": "user", "is_default": false,
		"selector_tags": map[string]string{"slackbot_id": "slack-home:" + user.PrincipalID},
		"config": map[string]any{
			"pool": pool,
			"params": map[string]any{
				"agent_type":  envOrDefault("E2E_PARAM_AGENT_TYPE", "pi"),
				"session_ttl": "15m", "docker": map[string]any{"enabled": false},
			},
		},
	}, &homeProfile, http.StatusCreated)
	if homeProfile.ID == "" {
		t.Fatal("created Slack home Session Profile has no ID")
	}
	homeProfilePath := "/session-profiles/" + url.PathEscape(homeProfile.ID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, homeProfilePath, nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete Slack home Session Profile: %v", err)
		}
	})
	// A personal DM bot is synthetic and therefore has no SlackBot row. Its
	// signed /start dry-run must still be authorized from the verified identity.
	homeChannel := "D-E2E-HOME"
	homeRootTS := fmt.Sprintf("%d.000003", time.Now().Unix())
	var homeStart slackBotSimulation
	request(t, c, http.MethodPost, simulationBotPath+"/simulate", map[string]any{
		"default_connection": true, "bot_user_id": "U-BOT", "team_id": challenge.WorkspaceID,
		"event": map[string]string{
			"type": "message", "channel": homeChannel, "channel_type": "im", "user": memberID,
			"text": "start a personal session", "ts": homeRootTS,
		},
	}, &homeStart, http.StatusOK)
	if homeStart.Decision != "create_or_reuse" ||
		!containsString(homeStart.SideEffects, "create_or_reuse_session") || len(homeStart.Errors) != 0 {
		t.Fatalf("verified Slack home identity could not authorize a session start dry-run: %+v", homeStart)
	}

	// A reply whose personal-DM thread has no live attachment must not create a
	// replacement session. The normal Slack reply tells the user how to attach.
	var staleThread slackBotSimulation
	request(t, c, http.MethodPost, simulationBotPath+"/simulate", map[string]any{
		"default_connection": true, "bot_user_id": "U-BOT", "team_id": challenge.WorkspaceID,
		"event": map[string]string{
			"type": "message", "channel": homeChannel, "channel_type": "im", "user": memberID,
			"text": "follow-up after the attached session ended", "ts": fmt.Sprintf("%d.000004", time.Now().Unix()),
			"thread_ts": homeRootTS,
		},
	}, &staleThread, http.StatusOK)
	if staleThread.Decision != "ignore" ||
		!containsString(staleThread.SideEffects, "post_message_to_slack") ||
		containsString(staleThread.SideEffects, "create_or_reuse_session") || len(staleThread.Errors) != 0 {
		t.Fatalf("unattached personal DM thread fell through to session creation: %+v", staleThread)
	}

	var routed slackBotSimulation
	request(t, c, http.MethodPost, simulationBotPath+"/simulate", map[string]any{
		"default_connection": true, "bot_user_id": "U-BOT", "team_id": challenge.WorkspaceID,
		"event": map[string]string{
			"type": "message", "channel": channel, "user": memberID, "text": "attached thread follow-up",
			"ts": fmt.Sprintf("%d.000002", time.Now().Unix()), "thread_ts": thread,
		},
	}, &routed, http.StatusOK)
	if routed.Decision != "create_or_reuse" ||
		!containsString(routed.SideEffects, "stop_session") ||
		!containsString(routed.SideEffects, "send_message_to_session") ||
		containsString(routed.SideEffects, "post_message_to_slack") || len(routed.Errors) != 0 {
		t.Fatalf("attached thread did not take priority over default bot discovery: %+v", routed)
	}

	// Slack DMs usually continue as top-level messages with no thread_ts. When
	// this DM has exactly one live attachment, production ingress must recover
	// its persisted thread instead of creating a replacement session.
	var topLevelDM slackBotSimulation
	request(t, c, http.MethodPost, simulationBotPath+"/simulate", map[string]any{
		"default_connection": true, "bot_user_id": "U-BOT", "team_id": challenge.WorkspaceID,
		"event": map[string]string{
			"type": "message", "channel": channel, "channel_type": "im", "user": memberID,
			"text": "top-level DM follow-up", "ts": fmt.Sprintf("%d.000010", time.Now().Unix()),
		},
	}, &topLevelDM, http.StatusOK)
	if topLevelDM.Decision != "create_or_reuse" ||
		!containsString(topLevelDM.SideEffects, "stop_session") ||
		!containsString(topLevelDM.SideEffects, "send_message_to_session") ||
		containsString(topLevelDM.SideEffects, "create_or_reuse_session") ||
		containsString(topLevelDM.SideEffects, "post_message_to_slack") || len(topLevelDM.Errors) != 0 {
		t.Fatalf("top-level DM did not route to its unique persisted attachment: %+v", topLevelDM)
	}

	// Reattach the same thread to a persisted Bot which deliberately has no
	// bot-specific secret. This is an explicit selection of the worker's default
	// Slack credential, and exercises the production delivery lookup which must
	// not call the empty per-Bot credentials endpoint.
	// Restrict the default connection to this fixture's DM and verified member.
	request(t, c, http.MethodPut, simulationBotPath, map[string]any{
		"status": "active", "allowed_channel_names": []string{channel}, "allowed_user_ids": []string{memberID},
	}, nil, http.StatusOK)
	assignment["slackbot_id"] = simulationBot.ID
	requestSlackWorker(t, c, workerToken, http.MethodPost, attachPath, assignment, nil, http.StatusOK)
	messagePath := "/internal/slack-worker/sessions/" + url.PathEscape(started.SessionID) + "/messages"
	wrong := mapsClone(assignment)
	wrong["channel"] = "C-WRONG"
	wrong["message"] = "must be rejected"
	requestSlackWorker(t, c, workerToken, http.MethodPost, messagePath, wrong, nil, http.StatusForbidden)
	traceID := "slack-attach-" + tag
	outbox := map[string]any{
		"idempotency_key": "e2e-" + tag, "trace_id": traceID, "message": "Slack attach E2E follow-up", "stop_first": true,
	}
	for key, value := range assignment {
		outbox[key] = value
	}
	var queued struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	enqueuePath := "/internal/slack-worker/sessions/" + url.PathEscape(started.SessionID) + "/deliveries/agent"
	requestSlackWorker(t, c, workerToken, http.MethodPost, enqueuePath, outbox, &queued, http.StatusAccepted)
	if queued.ID == "" || queued.Status != "pending" {
		t.Fatalf("agent delivery was not persisted as pending: %+v", queued)
	}
	tracePath := "/internal/slack-worker/deliveries?trace_id=" + url.QueryEscape(traceID)
	deadline := time.Now().Add(2 * time.Minute)
	for {
		var trace deliveryTraceObservation
		requestSlackWorker(t, c, workerToken, http.MethodGet, tracePath, nil, &trace, http.StatusOK)
		delivery, found := observedDelivery(trace, queued.ID)
		if found && delivery.Status == "delivered" {
			assertCompleteDeliveryTimeline(t, trace, queued.ID)
			break
		}
		if found && delivery.Status == "failed" || time.Now().After(deadline) {
			t.Fatalf("agent delivery did not complete\n%s", formatDeliveryTrace(trace))
		}
		time.Sleep(500 * time.Millisecond)
	}

	// The preview worker deliberately has no default Slack token. A persisted
	// Bot with no per-Bot secret must therefore fail at the explicit default
	// credential lookup. The old regression instead requested empty per-Bot
	// credentials and failed later with "bot token is empty".
	if strings.EqualFold(os.Getenv("E2E_EXPECT_DEFAULT_SLACK_CREDENTIAL_UNAVAILABLE"), "true") {
		assertDefaultCredentialDeliverySelected(t, c, workerToken, started.SessionID, assignment, tag)
	}
}

func assertDefaultCredentialDeliverySelected(t *testing.T, c *apitest.Client, workerToken, sessionID string, assignment map[string]string, tag string) {
	t.Helper()
	traceID := "slack-default-credential-" + tag
	requestBody := map[string]any{
		"idempotency_key": "default-credential-" + tag,
		"trace_id":        traceID,
		"cursor":          "e2e-default-credential",
		"message":         "must not reach Slack in preview",
	}
	for key, value := range assignment {
		requestBody[key] = value
	}
	var queued struct {
		ID string `json:"id"`
	}
	path := "/internal/slack-worker/sessions/" + url.PathEscape(sessionID) + "/deliveries/slack"
	requestBody["channel"] = "C-OTHER"
	requestSlackWorker(t, c, workerToken, http.MethodPost, path, requestBody, nil, http.StatusForbidden)
	requestBody["channel"] = assignment["channel"]
	requestSlackWorker(t, c, workerToken, http.MethodPost, path, requestBody, &queued, http.StatusAccepted)
	if queued.ID == "" {
		t.Fatal("default-credential Slack delivery has no ID")
	}

	tracePath := "/internal/slack-worker/deliveries?trace_id=" + url.QueryEscape(traceID)
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var trace deliveryTraceObservation
		requestSlackWorker(t, c, workerToken, http.MethodGet, tracePath, nil, &trace, http.StatusOK)
		delivery, found := observedDelivery(trace, queued.ID)
		if found && delivery.Attempts > 0 && delivery.LastError != "" {
			if delivery.LastError != "default Slack credential is unavailable" {
				t.Fatalf("persisted default-credential Bot used the wrong credential path: %q\n%s", delivery.LastError, formatDeliveryTrace(trace))
			}
			// Changing configuration fences both status reads and re-enqueue
			// with the original key, even after the same Bot is re-enabled.
			item := "/internal/slack-worker/deliveries/" + url.PathEscape(queued.ID)
			var status map[string]any
			requestSlackWorker(t, c, workerToken, "GET", item, nil, &status, 200)
			for _, key := range []string{"payload", "lease_proof", "binding", "event_journal", "idempotency_key"} {
				if _, ok := status[key]; ok {
					t.Fatal("private delivery data exposed")
				}
			}
			requestSlackWorker(t, c, workerToken, "POST", item+"/retry", map[string]any{"owner": "fixture", "generation": 1}, nil, 409)
			if owner, home := strings.CutPrefix(assignment["slackbot_id"], "slack-home:"); home {
				identity := "/settings/" + url.PathEscape(owner) + "/slack-identity"
				request(t, c, http.MethodDelete, identity, nil, nil, http.StatusNoContent)
				requestSlackWorker(t, c, workerToken, "POST", path, requestBody, nil, 403)
				var challenge struct {
					Code string `json:"code"`
				}
				request(t, c, http.MethodPost, identity+"/challenge", map[string]any{}, &challenge, http.StatusAccepted)
				requestSlackWorker(t, c, workerToken, http.MethodPost, "/internal/slack-worker/slack-identities/complete", map[string]string{
					"workspace_id": assignment["workspace_id"], "member_id": assignment["member_id"], "channel_type": "im",
					"event_id": fmt.Sprintf("EvDelivery%d", time.Now().UnixNano()), "code": challenge.Code,
				}, nil, http.StatusNoContent)
			} else {
				botPath := "/slackbots/" + url.PathEscape(assignment["slackbot_id"])
				request(t, c, "PUT", botPath, map[string]string{"status": "paused"}, nil, 200)
				requestSlackWorker(t, c, workerToken, "POST", path, requestBody, nil, 403)
				request(t, c, "PUT", botPath, map[string]string{"status": "active"}, nil, 200)
			}
			requestSlackWorker(t, c, workerToken, "GET", item, nil, nil, 404)
			requestSlackWorker(t, c, workerToken, "POST", path, requestBody, nil, 409)
			var stale deliveryTraceObservation
			requestSlackWorker(t, c, workerToken, "GET", tracePath, nil, &stale, 200)
			if len(stale.Deliveries)+len(stale.Events) != 0 {
				t.Fatal("stale delivery remained visible")
			}
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatal("default-credential Slack delivery was not attempted")
}

func observedDelivery(trace deliveryTraceObservation, id string) (struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	Attempts  int    `json:"attempts"`
	LastError string `json:"last_error"`
}, bool) {
	for _, delivery := range trace.Deliveries {
		if delivery.ID == id {
			return delivery, true
		}
	}
	return struct {
		ID        string `json:"id"`
		Status    string `json:"status"`
		Attempts  int    `json:"attempts"`
		LastError string `json:"last_error"`
	}{}, false
}

func assertCompleteDeliveryTimeline(t *testing.T, trace deliveryTraceObservation, deliveryID string) {
	t.Helper()
	if !trace.EventProjectionComplete || trace.JournalEventCount != len(trace.Events) || trace.ProjectedEventCount != len(trace.Events) {
		t.Fatalf("delivery event table projection is incomplete\n%s", formatDeliveryTrace(trace))
	}
	events := trace.Events[:0]
	for _, event := range trace.Events {
		if event.DeliveryID == deliveryID {
			events = append(events, event)
		}
	}
	if len(events) < 3 || events[0].Type != "queued" || events[len(events)-1].Type != "delivered" {
		t.Fatalf("delivery timeline is incomplete\n%s", formatDeliveryTrace(trace))
	}
	for i, event := range events {
		if event.Sequence != int64(i+1) {
			t.Fatalf("delivery event sequence has a gap at index %d\n%s", i, formatDeliveryTrace(trace))
		}
		if i > 0 && event.CreatedAt.Before(events[i-1].CreatedAt) {
			t.Fatalf("delivery events are not timestamp ordered\n%s", formatDeliveryTrace(trace))
		}
		switch event.Type {
		case "queued":
			if event.Status != "pending" || event.Sequence != 1 {
				t.Fatalf("invalid queued event\n%s", formatDeliveryTrace(trace))
			}
		case "claimed":
			if event.Status != "leased" || event.Owner == "" || event.LeaseGeneration < 1 {
				t.Fatalf("invalid claimed event\n%s", formatDeliveryTrace(trace))
			}
		case "retry_scheduled":
			if event.Status != "pending" {
				t.Fatalf("invalid retry event\n%s", formatDeliveryTrace(trace))
			}
		case "delivered":
			if event.Status != "delivered" {
				t.Fatalf("invalid delivered event\n%s", formatDeliveryTrace(trace))
			}
		default:
			t.Fatalf("unexpected event type %q\n%s", event.Type, formatDeliveryTrace(trace))
		}
	}
}

func formatDeliveryTrace(trace deliveryTraceObservation) string {
	var out strings.Builder
	fmt.Fprintf(&out, "TRACE %s journal_events=%d projected_events=%d projection_complete=%t\n",
		trace.TraceID, trace.JournalEventCount, trace.ProjectedEventCount, trace.EventProjectionComplete)
	for _, delivery := range trace.Deliveries {
		fmt.Fprintf(&out, "DELIVERY id=%s status=%s attempts=%d error=%q\n", delivery.ID, delivery.Status, delivery.Attempts, delivery.LastError)
	}
	for _, event := range trace.Events {
		fmt.Fprintf(&out, "EVENT delivery=%s seq=%d type=%s status=%s owner=%s generation=%d attempts=%d error=%q\n",
			event.DeliveryID, event.Sequence, event.Type, event.Status, event.Owner, event.LeaseGeneration, event.Attempts, event.Error)
	}
	return out.String()
}

func mapsClone(input map[string]string) map[string]string {
	result := make(map[string]string, len(input))
	for key, value := range input {
		result[key] = value
	}
	return result
}
