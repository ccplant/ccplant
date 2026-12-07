//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

type slackBotState struct {
	ID                      string    `json:"id"`
	Status                  string    `json:"status"`
	PersonalFeaturesEnabled bool      `json:"personal_features_enabled"`
	UpdatedAt               time.Time `json:"updated_at"`
}

type slackBotSimulation struct {
	Decision       string   `json:"decision"`
	Reason         string   `json:"reason"`
	SideEffects    []string `json:"side_effects"`
	Errors         []string `json:"errors"`
	PostedMessages []string `json:"posted_messages"`
	BlockActions   []struct {
		ActionID string `json:"action_id"`
		Text     string `json:"text"`
		Value    string `json:"value"`
	} `json:"block_actions"`
	Posts []struct {
		Channel  string `json:"channel"`
		ThreadTS string `json:"thread_ts"`
		Text     string `json:"text"`
	} `json:"posts"`
}

func TestSlackBotStateMachine(t *testing.T) {
	c := client(t)
	name := apitest.UniqueName()
	channelName := "slackbot-" + name
	var path string
	t.Cleanup(func() {
		if path == "" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, path, nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete slackbot: %v", err)
		}
	})

	var created slackBotState
	request(t, c, http.MethodPost, "/slackbots", map[string]any{
		"name": name, "scope": "user", "status": "paused",
		"allowed_event_types":   []string{"app_mention", "message"},
		"allowed_channel_names": []string{channelName},
		"bot_token":             "xoxb-" + name,
		"app_token":             "xapp-" + name,
		"session_config": map[string]any{
			"initial_message_template": "{{.event.text}}",
			"reuse_message_template":   "{{.event.text}}",
			"tags":                     map[string]string{"e2e_run": name},
		},
	}, &created, http.StatusCreated)
	if created.ID == "" || created.Status != "paused" {
		t.Fatalf("unexpected initial state: %+v", created)
	}
	path = "/slackbots/" + url.PathEscape(created.ID)

	paused := simulateSlackBot(t, c, path, channelName)
	if paused.Decision != "ignore" || len(paused.SideEffects) != 0 {
		t.Fatalf("paused bot admitted event: %+v", paused)
	}

	var active slackBotState
	request(t, c, http.MethodPut, path, map[string]string{"status": "active"}, &active, http.StatusOK)
	if active.Status != "active" || !active.UpdatedAt.After(created.UpdatedAt) {
		t.Fatalf("resume did not advance generation: before=%+v after=%+v", created, active)
	}
	dmHelp := simulateSlackBotDMHelp(t, c, path, channelName)
	if dmHelp.Decision != "ignore" ||
		!containsString(dmHelp.SideEffects, "post_message_to_slack") ||
		containsString(dmHelp.SideEffects, "post_ephemeral_message_to_slack") ||
		containsString(dmHelp.SideEffects, "create_or_reuse_session") {
		t.Fatalf("DM help command did not use a visible normal reply: %+v", dmHelp)
	}
	unmentioned := simulateSlackBotUnmentionedMessage(t, c, path, channelName)
	if unmentioned.Decision != "ignore" || unmentioned.Reason != "message_does_not_mention_bot" || len(unmentioned.SideEffects) != 0 {
		t.Fatalf("production mention ingress admitted an unmentioned message: %+v", unmentioned)
	}
	selfReply := simulateDefaultConnectionBotMessage(t, c, path, "unregistered-"+channelName)
	if selfReply.Decision != "ignore" || len(selfReply.SideEffects) != 0 {
		t.Fatalf("default connection replied to a bot-authored message: %+v", selfReply)
	}
	linkWithoutChannelType := simulateDefaultConnectionLink(t, c, path, "unregistered-"+channelName)
	if linkWithoutChannelType.Decision != "ignore" ||
		!containsSubstring(linkWithoutChannelType.PostedMessages, "連携コードを確認できませんでした") ||
		containsSubstring(linkWithoutChannelType.PostedMessages, "このチャンネルに対応する bot が登録されていません") {
		t.Fatalf("D-prefixed link command fell through to unmatched bot discovery: %+v", linkWithoutChannelType)
	}
	unmatchedDM := simulateDefaultConnectionUnmatchedDM(t, c, path)
	if unmatchedDM.Decision != "ignore" || len(unmatchedDM.SideEffects) != 0 {
		t.Fatalf("default connection warned on an unmatched DM: %+v", unmatchedDM)
	}
	resumed := simulateSlackBot(t, c, path, channelName)
	// Admission is the state-machine boundary under test. The downstream /start
	// dry-run may report an environment-specific planning error after recording
	// this side effect; that belongs to the session placement state machine.
	if resumed.Decision == "ignore" || !containsString(resumed.SideEffects, "create_or_reuse_session") {
		t.Fatalf("active bot did not admit dry-run event: %+v", resumed)
	}

	var pausedAgain slackBotState
	request(t, c, http.MethodPut, path, map[string]string{"status": "paused"}, &pausedAgain, http.StatusOK)
	if pausedAgain.Status != "paused" || !pausedAgain.UpdatedAt.After(active.UpdatedAt) {
		t.Fatalf("pause did not advance generation: active=%+v paused=%+v", active, pausedAgain)
	}
	if got := simulateSlackBot(t, c, path, channelName); got.Decision != "ignore" || len(got.SideEffects) != 0 {
		t.Fatalf("re-paused bot admitted event: %+v", got)
	}

	request(t, c, http.MethodDelete, path, nil, nil, http.StatusNoContent)
	request(t, c, http.MethodGet, path, nil, nil, http.StatusNotFound)
	path = ""
}

func simulateSlackBotDMHelp(t *testing.T, c *apitest.Client, path, channelName string) slackBotSimulation {
	t.Helper()
	var out slackBotSimulation
	request(t, c, http.MethodPost, path+"/simulate", map[string]any{
		"channel_name": channelName,
		"event": map[string]string{
			"type": "message", "channel": "D-E2E", "channel_type": "im", "user": "U-E2E",
			"text": "help", "ts": time.Now().UTC().Format("150405.000000"),
		},
	}, &out, http.StatusOK)
	return out
}

func simulateDefaultConnectionBotMessage(t *testing.T, c *apitest.Client, path, channelName string) slackBotSimulation {
	t.Helper()
	var out slackBotSimulation
	request(t, c, http.MethodPost, path+"/simulate", map[string]any{
		"default_connection": true,
		"bot_user_id":        "U-BOT-E2E",
		"channel_name":       channelName,
		"event": map[string]string{
			"type": "message", "channel": "D-E2E", "user": "U-BOT-E2E", "text": "bot reply without bot_id",
			"ts": time.Now().UTC().Format("150405.000000"),
		},
	}, &out, http.StatusOK)
	return out
}

func simulateDefaultConnectionLink(t *testing.T, c *apitest.Client, path, channelName string) slackBotSimulation {
	t.Helper()
	var out slackBotSimulation
	request(t, c, http.MethodPost, path+"/simulate", map[string]any{
		"default_connection": true,
		"team_id":            "T-E2E",
		"channel_name":       channelName,
		"event": map[string]string{
			"type": "message", "channel": "D-E2E", "user": "U-E2E",
			"text": "link INVALID-CODE", "ts": time.Now().UTC().Format("150405.000000"),
		},
	}, &out, http.StatusOK)
	return out
}

func simulateDefaultConnectionUnmatchedDM(t *testing.T, c *apitest.Client, path string) slackBotSimulation {
	t.Helper()
	var out slackBotSimulation
	request(t, c, http.MethodPost, path+"/simulate", map[string]any{
		"default_connection": true,
		"event": map[string]string{
			"type": "message", "channel": "D-E2E-UNMATCHED", "channel_type": "im", "user": "U-E2E",
			"text": "unmatched direct message", "ts": time.Now().UTC().Format("150405.000000"),
		},
	}, &out, http.StatusOK)
	return out
}

func simulateSlackBotUnmentionedMessage(t *testing.T, c *apitest.Client, path, channelName string) slackBotSimulation {
	t.Helper()
	var out slackBotSimulation
	request(t, c, http.MethodPost, path+"/simulate", map[string]any{
		"bot_user_id": "U-BOT", "channel_name": channelName,
		"event": map[string]string{
			"type": "message", "channel": "C-E2E", "user": "U-E2E",
			"text": "help", "ts": time.Now().UTC().Format("150405.000000"),
		},
	}, &out, http.StatusOK)
	return out
}

func simulateSlackBot(t *testing.T, c *apitest.Client, path, channelName string) slackBotSimulation {
	t.Helper()
	var out slackBotSimulation
	request(t, c, http.MethodPost, path+"/simulate", map[string]any{
		"channel_name": channelName,
		"event": map[string]string{
			"type": "app_mention", "channel": "C-E2E", "user": "U-E2E",
			"text": "state machine probe", "ts": time.Now().UTC().Format("150405.000000"),
		},
	}, &out, http.StatusOK)
	return out
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func containsSubstring(values []string, want string) bool {
	for _, value := range values {
		if strings.Contains(value, want) {
			return true
		}
	}
	return false
}
