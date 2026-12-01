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

// TestSlackBotSharedRoutingValidation exercises the API admission boundary for
// bots that share the default Slack credential group. Disjoint users on the
// same channel are valid, while create, update, and resume must reject routes
// that could select more than one active bot.
func TestSlackBotSharedRoutingValidation(t *testing.T) {
	c := client(t)
	name := apitest.UniqueName()
	var user struct {
		PrincipalID string `json:"principal_id"`
	}
	request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.PrincipalID == "" {
		t.Fatal("authenticated user must have a principal_id")
	}
	settingsName := url.PathEscape(user.PrincipalID)
	var secret struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/settings/"+settingsName+"/secrets", map[string]any{
		"name": name + "-slack-credential",
		"values": map[string]string{
			"bot-token": "xoxb-e2e-shared-routing",
			"app-token": "xapp-e2e-shared-routing",
		},
	}, &secret, http.StatusCreated)
	if secret.ID == "" {
		t.Fatal("create settings secret response must contain id")
	}

	paths := make([]string, 0, 2)
	t.Cleanup(func() {
		for _, path := range paths {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			err := c.Do(ctx, http.MethodDelete, path, nil, nil, http.StatusNoContent, http.StatusNotFound)
			cancel()
			if err != nil {
				t.Errorf("delete slackbot %s: %v", path, err)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		secretPath := "/settings/" + settingsName + "/secrets/" + url.PathEscape(secret.ID)
		if err := c.Do(ctx, http.MethodDelete, secretPath, nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete settings secret: %v", err)
		}
	})

	create := func(suffix, userID, status string, wantStatus int) slackBotState {
		t.Helper()
		var created slackBotState
		request(t, c, http.MethodPost, "/slackbots", map[string]any{
			"name":                  name + "-" + suffix,
			"scope":                 "user",
			"status":                status,
			"allowed_event_types":   []string{"app_mention"},
			"allowed_channel_names": []string{"e2e-shared-routing"},
			"allowed_user_ids":      []string{userID},
			"secret": map[string]string{
				"secret_id":     secret.ID,
				"bot_token_key": "bot-token",
				"app_token_key": "app-token",
			},
			"session_config": map[string]any{
				"initial_message_template": "{{.event.text}}",
				"reuse_message_template":   "{{.event.text}}",
			},
		}, &created, wantStatus)
		if wantStatus == http.StatusCreated {
			if created.ID == "" || created.Status != status {
				t.Fatalf("unexpected created slackbot: %+v", created)
			}
			paths = append(paths, "/slackbots/"+url.PathEscape(created.ID))
		}
		return created
	}

	first := create("first", "U-E2E-1", "active", http.StatusCreated)
	second := create("second", "U-E2E-2", "active", http.StatusCreated)
	create("overlap", "U-E2E-1", "active", http.StatusConflict)

	secondPath := "/slackbots/" + url.PathEscape(second.ID)
	request(t, c, http.MethodPut, secondPath, map[string]any{
		"allowed_user_ids": []string{"U-E2E-1"},
	}, nil, http.StatusConflict)

	firstPath := "/slackbots/" + url.PathEscape(first.ID)
	var paused slackBotState
	request(t, c, http.MethodPut, firstPath, map[string]string{"status": "paused"}, &paused, http.StatusOK)
	if paused.Status != "paused" {
		t.Fatalf("first bot was not paused: %+v", paused)
	}

	var updated slackBotState
	request(t, c, http.MethodPut, secondPath, map[string]any{
		"allowed_user_ids": []string{"U-E2E-1"},
	}, &updated, http.StatusOK)
	if updated.Status != "active" {
		t.Fatalf("second bot was not updated: %+v", updated)
	}

	request(t, c, http.MethodPut, firstPath, map[string]string{"status": "active"}, nil, http.StatusConflict)
}
