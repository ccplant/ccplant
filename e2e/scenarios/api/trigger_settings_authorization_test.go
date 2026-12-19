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

func TestSlackBotTeamSettingsAuthorization(t *testing.T) {
	c := client(t)
	name := apitest.UniqueName()
	input := map[string]any{
		"name": name, "scope": "user", "status": "paused",
		"teams": []string{"e2e-unassigned/" + name},
	}
	type slackBot struct {
		ID      string   `json:"id"`
		Name    string   `json:"name"`
		Teams   []string `json:"teams"`
		Message string   `json:"message"`
	}

	var rejected slackBot
	request(t, c, http.MethodPost, "/slackbots", input, &rejected, http.StatusForbidden, http.StatusCreated)
	if rejected.ID != "" {
		cleanupAuthorizationResource(t, c, "/slackbots/"+url.PathEscape(rejected.ID))
	}
	if rejected.ID != "" || rejected.Message != "SlackBot team membership required" {
		t.Fatal("SlackBot creation was not rejected by the team-membership check")
	}

	input["teams"] = []string{}
	var bot slackBot
	request(t, c, http.MethodPost, "/slackbots", input, &bot, http.StatusCreated)
	if bot.ID == "" {
		t.Fatal("created SlackBot has no ID")
	}
	path := "/slackbots/" + url.PathEscape(bot.ID)
	cleanupAuthorizationResource(t, c, path)
	request(t, c, http.MethodPut, path, map[string]any{
		"name": name + "-changed", "teams": []string{"e2e-unassigned/" + name},
	}, nil, http.StatusForbidden)
	request(t, c, http.MethodGet, path, nil, &bot, http.StatusOK)
	if bot.Name != name || len(bot.Teams) != 0 {
		t.Fatalf("SlackBot changed after rejected update: %+v", bot)
	}
}

func TestPoolSupplierAuthorizedLifecycle(t *testing.T) {
	c := client(t)
	pool := apitest.UniqueName()
	var pending struct {
		Manager struct {
			ID string `json:"id"`
		} `json:"manager"`
	}
	request(t, c, http.MethodPost, "/session-managers/registration-tokens", map[string]any{
		"name": pool, "scope": "user",
	}, &pending, http.StatusCreated)
	if pending.Manager.ID == "" {
		t.Fatal("pending manager response omitted ID")
	}
	managerID := url.PathEscape(pending.Manager.ID)
	cleanupAuthorizationResource(t, c, "/session-managers/"+managerID)

	request(t, c, http.MethodPost, "/session-pools", map[string]string{"name": pool}, nil, http.StatusCreated)
	poolPath := "/session-pools/" + url.PathEscape(pool)
	cleanupAuthorizationResource(t, c, poolPath)
	path := poolPath + "/suppliers/" + managerID
	request(t, c, http.MethodPost, path, map[string]int{"weight": 2}, nil, http.StatusCreated)
	cleanupAuthorizationResource(t, c, path)

	var updated struct {
		Weight int `json:"weight"`
	}
	request(t, c, http.MethodPatch, path, map[string]int{"weight": 4}, &updated, http.StatusOK)
	if updated.Weight != 4 {
		t.Fatalf("updated supplier weight = %d, want 4", updated.Weight)
	}
	request(t, c, http.MethodDelete, path, nil, nil, http.StatusNoContent)
}

func cleanupAuthorizationResource(t *testing.T, c *apitest.Client, path string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, path, nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("cleanup %s: %v", path, err)
		}
	})
}
