//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestSlackBotScopeAuthorization(t *testing.T) {
	c := client(t)
	createTeam := func() string {
		var team struct {
			ID string `json:"team_id"`
		}
		request(t, c, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, http.StatusCreated)
		if team.ID == "" {
			t.Fatal("team ID is missing")
		}
		cleanupAuthorizationResource(t, c, "/teams/"+url.PathEscape(team.ID))
		return team.ID
	}

	team, otherTeam := createTeam(), createTeam()
	asTeam := func(teamID string, permissions ...string) *apitest.Client {
		var token tokenStateCreateResponse
		request(t, c, http.MethodPost, "/api-tokens", map[string]any{
			"name": apitest.UniqueName(), "scope": "team", "team_id": teamID,
			"permissions": permissions,
			"expires_at":  time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
		}, &token, http.StatusCreated)
		if token.Token.ID == "" || token.PlaintextToken == "" {
			t.Fatal("team token is missing")
		}
		cleanupAuthorizationResource(t, c, "/api-tokens/"+url.PathEscape(token.Token.ID))
		return c.WithBearer(token.PlaintextToken)
	}
	ops := []string{"slackbot:create", "slackbot:list", "slackbot:read", "slackbot:update", "slackbot:delete", "slackbot:simulate"}
	member, outsider := asTeam(team, ops...), asTeam(otherTeam, ops...)
	generic := asTeam(team, "session:read", "session:create", "session:update", "session:delete")

	name := apitest.UniqueName()
	payload := map[string]any{"name": name, "scope": "team", "team_id": team, "status": "paused"}
	var bot struct {
		ID string `json:"id"`
	}
	request(t, generic, http.MethodPost, "/slackbots", payload, nil, http.StatusForbidden)
	request(t, member, http.MethodPost, "/slackbots", payload, &bot, http.StatusCreated)
	if bot.ID == "" {
		t.Fatal("SlackBot ID is missing")
	}
	path := "/slackbots/" + url.PathEscape(bot.ID)
	cleanupAuthorizationResource(t, member, path)
	request(t, member, http.MethodGet, path, nil, nil, http.StatusOK)
	request(t, generic, http.MethodGet, path, nil, nil, http.StatusForbidden)
	request(t, generic, http.MethodGet, "/slackbots", nil, nil, http.StatusForbidden)
	request(t, member, http.MethodPut, path, map[string]any{"allowed_user_ids": []string{"U-FIXTURE"}}, nil, http.StatusForbidden)
	request(t, member, http.MethodPut, path, map[string]any{"allowed_channel_names": []string{"fixture"}}, nil, http.StatusForbidden)
	editor := asTeam(team, "slackbot:update", "slackbot:identities")
	request(t, editor, http.MethodPut, path, map[string]any{"allowed_user_ids": []string{"U-FIXTURE"}}, nil, http.StatusOK)
	var filtered struct {
		IDs []string `json:"allowed_user_ids"`
	}
	request(t, member, http.MethodGet, path, nil, &filtered, http.StatusOK)
	if len(filtered.IDs) != 0 {
		t.Fatal("Slack member IDs disclosed without permission")
	}
	request(t, member, http.MethodPost, path+"/simulate", map[string]any{"dry_run": false, "assume_active": true, "event": map[string]string{"type": "app_mention", "channel": "C-FIXTURE", "user": "U-FIXTURE", "ts": "1.0"}}, nil, http.StatusForbidden)

	request(t, outsider, http.MethodPost, "/slackbots", payload, nil, http.StatusForbidden)
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		request(t, outsider, method, path, nil, nil, http.StatusForbidden, http.StatusNotFound)
	}
	request(t, outsider, http.MethodPost, path+"/simulate", nil, nil, http.StatusForbidden, http.StatusNotFound)

	var listed []struct {
		ID string `json:"id"`
	}
	request(t, outsider, http.MethodGet, "/slackbots?scope=team&team_id="+url.QueryEscape(team), nil, &listed, http.StatusOK)
	for _, item := range listed {
		if item.ID == bot.ID {
			t.Fatal("SlackBot from another team appeared in the list")
		}
	}

	request(t, member, http.MethodPut, path, map[string]string{"name": name + "-updated"}, nil, http.StatusOK)

	// Use a separate paused personal fixture for transfer and token revocation.
	var personal struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/slackbots", map[string]any{"scope": "user", "name": apitest.UniqueName(), "status": "paused"}, &personal, http.StatusCreated)
	if personal.ID == "" {
		t.Fatal("missing personal fixture")
	}
	personalPath := "/slackbots/" + url.PathEscape(personal.ID)
	cleanupAuthorizationResource(t, c, personalPath)
	var token tokenStateCreateResponse
	request(t, c, http.MethodPost, "/api-tokens", map[string]any{"name": apitest.UniqueName(), "scope": "personal", "permissions": []string{"slackbot:read"}, "expires_at": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339)}, &token, http.StatusCreated)
	if token.Token.ID == "" || token.PlaintextToken == "" {
		t.Fatal("missing personal token")
	}
	tokenPath := "/api-tokens/" + url.PathEscape(token.Token.ID)
	cleanupAuthorizationResource(t, c, tokenPath)
	reader := c.WithBearer(token.PlaintextToken)
	request(t, reader, http.MethodGet, personalPath, nil, nil, http.StatusOK)
	move := map[string]any{"resource_type": "slackbot", "resource_id": personal.ID, "target_scope": "team", "target_team_id": team}
	request(t, reader, http.MethodPost, "/resources/transfer", move, nil, http.StatusForbidden)
	request(t, c, http.MethodDelete, tokenPath, nil, nil, http.StatusNoContent)
	request(t, reader, http.MethodGet, personalPath, nil, nil, http.StatusUnauthorized)
	request(t, c, http.MethodPost, "/resources/transfer", move, nil, http.StatusOK)
	request(t, member, http.MethodGet, personalPath, nil, nil, http.StatusOK)
	request(t, outsider, http.MethodGet, personalPath, nil, nil, http.StatusForbidden, http.StatusNotFound)
}
