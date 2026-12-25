//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestProfileSlackPostingCredentials(t *testing.T) {
	c := client(t)
	name := apitest.UniqueName()
	token := "xoxb-" + name
	var user struct {
		PrincipalID string `json:"principal_id"`
	}
	request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.PrincipalID == "" {
		t.Fatal("missing principal ID")
	}
	secretsPath := "/settings/" + url.PathEscape(user.PrincipalID) + "/secrets"
	var secret struct{ ID string }
	request(t, c, http.MethodPost, secretsPath, map[string]any{
		"name": name, "tags": []string{"slack-bot-token"},
		"values": map[string]string{"bot_token": token},
	}, &secret, http.StatusCreated)

	remove := func(path string) {
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := c.Do(ctx, http.MethodDelete, path, nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		})
	}
	remove(secretsPath + "/" + url.PathEscape(secret.ID))

	config := func(botID, secretID string) map[string]any {
		posting := map[string]any{"allowed_channel_ids": []string{"C0123"}}
		if botID != "" {
			posting["slackbot_id"] = botID
		}
		if secretID != "" {
			posting["secret_id"] = secretID
		}
		return map[string]any{"slack_posting": posting}
	}
	var profile struct{ ID string }
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": name, "scope": "user", "config": config("default", ""),
	}, &profile, http.StatusCreated)
	profilePath := "/session-profiles/" + url.PathEscape(profile.ID)
	remove(profilePath)

	assertPolicy := func(botID, secretID string) {
		t.Helper()
		var raw json.RawMessage
		request(t, c, http.MethodGet, profilePath, nil, &raw, http.StatusOK)
		var saved struct {
			Config struct {
				Posting struct {
					BotID    string `json:"slackbot_id"`
					SecretID string `json:"secret_id"`
				} `json:"slack_posting"`
			} `json:"config"`
		}
		if err := json.Unmarshal(raw, &saved); err != nil || saved.Config.Posting.BotID != botID ||
			saved.Config.Posting.SecretID != secretID || strings.Contains(string(raw), token) {
			t.Fatal("profile did not preserve the selected credential reference or exposed the token")
		}
	}
	assertPolicy("default", "")
	request(t, c, http.MethodPut, profilePath, map[string]any{"config": config("", secret.ID)}, nil, http.StatusOK)
	assertPolicy("", secret.ID)
	request(t, c, http.MethodPut, profilePath, map[string]any{"config": config("default", secret.ID)}, nil, http.StatusBadRequest)
	request(t, c, http.MethodPut, profilePath, map[string]any{"config": config("", "missing-secret")}, nil, http.StatusBadRequest)
	assertPolicy("", secret.ID)
}
