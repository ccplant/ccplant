//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

// TestSlackBotLegacyIdentityPolicy verifies the deployment's compatibility
// policy end to end: DM challenges are disabled, while the bot's explicit
// allowed_user_ids boundary still admits only configured Slack members.
func TestSlackBotLegacyIdentityPolicy(t *testing.T) {
	c := client(t)
	var user struct {
		PrincipalID string `json:"principal_id"`
	}
	request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.PrincipalID == "" {
		t.Fatal("authenticated user must have a principal_id")
	}

	settingsPath := "/settings/" + url.PathEscape(user.PrincipalID)
	var settings struct {
		ChallengeRequired bool `json:"slack_identity_challenge_required"`
	}
	request(t, c, http.MethodGet, settingsPath, nil, &settings, http.StatusOK)
	if settings.ChallengeRequired {
		t.Fatal("preview must use the legacy-compatible Slack identity policy")
	}
	request(t, c, http.MethodPost, settingsPath+"/slack-identity/challenge", map[string]string{"member_id": "U12345"}, nil, http.StatusConflict)

	name := apitest.UniqueName()
	channel := "legacy-" + name
	var created slackBotState
	request(t, c, http.MethodPost, "/slackbots", map[string]any{
		"name": name, "scope": "user", "status": "active",
		"allowed_event_types":   []string{"app_mention"},
		"allowed_channel_names": []string{channel},
		"allowed_user_ids":      []string{"U-ALLOWED"},
		"session_config": map[string]any{
			"initial_message_template": "{{.event.text}}",
			"tags":                     map[string]string{"e2e_run": name},
		},
	}, &created, http.StatusCreated)
	if created.ID == "" {
		t.Fatal("created SlackBot has no ID")
	}
	path := "/slackbots/" + url.PathEscape(created.ID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, path, nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete SlackBot: %v", err)
		}
	})

	allowed := simulateSlackIdentityPolicy(t, c, path, channel, "U-ALLOWED")
	if allowed.Decision == "ignore" || !containsString(allowed.SideEffects, "create_or_reuse_session") {
		t.Fatalf("legacy-compatible bot rejected an allowed user: %+v", allowed)
	}
	disallowed := simulateSlackIdentityPolicy(t, c, path, channel, "U-DENIED")
	if disallowed.Decision != "ignore" || len(disallowed.SideEffects) != 0 {
		t.Fatalf("legacy-compatible bot admitted a user outside allowed_user_ids: %+v", disallowed)
	}
}

func simulateSlackIdentityPolicy(t *testing.T, c *apitest.Client, path, channel, member string) slackBotSimulation {
	t.Helper()
	var out slackBotSimulation
	request(t, c, http.MethodPost, path+"/simulate", map[string]any{
		"team_id": "T-E2E", "channel_name": channel,
		"event": map[string]string{
			"type": "app_mention", "channel": "C-E2E", "user": member,
			"text": "legacy identity policy probe", "ts": time.Now().UTC().Format("150405.000000"),
		},
	}, &out, http.StatusOK)
	return out
}
