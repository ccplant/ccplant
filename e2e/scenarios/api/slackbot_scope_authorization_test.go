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
	asTeam := func(teamID string) *apitest.Client {
		var token tokenStateCreateResponse
		request(t, c, http.MethodPost, "/api-tokens", map[string]any{
			"name": apitest.UniqueName(), "scope": "team", "team_id": teamID,
			"permissions": []string{"session:read", "session:create", "session:update", "session:delete"},
			"expires_at":  time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
		}, &token, http.StatusCreated)
		if token.Token.ID == "" || token.PlaintextToken == "" {
			t.Fatal("team token is missing")
		}
		cleanupAuthorizationResource(t, c, "/api-tokens/"+url.PathEscape(token.Token.ID))
		return c.WithBearer(token.PlaintextToken)
	}
	member, outsider := asTeam(team), asTeam(otherTeam)

	name := apitest.UniqueName()
	payload := map[string]any{"name": name, "scope": "team", "team_id": team, "status": "paused"}
	var bot struct {
		ID string `json:"id"`
	}
	request(t, member, http.MethodPost, "/slackbots", payload, &bot, http.StatusCreated)
	if bot.ID == "" {
		t.Fatal("SlackBot ID is missing")
	}
	path := "/slackbots/" + url.PathEscape(bot.ID)
	cleanupAuthorizationResource(t, member, path)
	request(t, member, http.MethodGet, path, nil, nil, http.StatusOK)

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
}
