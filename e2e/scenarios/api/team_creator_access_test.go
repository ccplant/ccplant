//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestTeamCreatorAccess(t *testing.T) {
	caller := client(t)
	name := "team-owner-" + apitest.UniqueName()
	var issued tokenStateCreateResponse
	request(t, caller, http.MethodPost, "/api-tokens", map[string]any{
		"name":        name,
		"scope":       "personal",
		"permissions": []string{"session:read", "session:create", "session:delete"},
		"expires_at":  time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339),
	}, &issued, http.StatusCreated)
	t.Cleanup(func() {
		request(t, caller, http.MethodDelete, "/api-tokens/"+url.PathEscape(issued.Token.ID), nil, nil, http.StatusNoContent)
	})
	creator := caller.WithBearer(issued.PlaintextToken)
	getTeams := func() []string {
		t.Helper()
		var info struct {
			IsAdmin bool     `json:"is_admin"`
			Teams   []string `json:"teams"`
		}
		request(t, creator, http.MethodGet, "/user/info", nil, &info, http.StatusOK)
		if info.IsAdmin {
			t.Fatal("expected a non-admin creator")
		}
		return info.Teams
	}
	initialTeams := getTeams()

	var team struct {
		ID string `json:"team_id"`
	}
	request(t, creator, http.MethodPost, "/teams", map[string]string{"name": name}, &team, http.StatusCreated)
	teamPath := "/teams/" + url.PathEscape(team.ID)
	t.Cleanup(func() {
		request(t, creator, http.MethodDelete, teamPath, nil, nil, http.StatusNoContent, http.StatusNotFound)
	})
	if slices.Contains(initialTeams, team.ID) {
		t.Fatal("new team already appeared in the initial team scopes")
	}
	if !slices.Contains(getTeams(), team.ID) {
		t.Fatal("created team missing from the creator's team scopes")
	}

	var profile struct {
		ID string `json:"id"`
	}
	request(t, creator, http.MethodPost, "/session-profiles", map[string]any{
		"name": name, "scope": "team", "team_id": team.ID, "config": map[string]any{},
	}, &profile, http.StatusCreated)
	profilePath := "/session-profiles/" + url.PathEscape(profile.ID)
	t.Cleanup(func() {
		request(t, creator, http.MethodDelete, profilePath, nil, nil, http.StatusNoContent, http.StatusNotFound)
	})
	request(t, creator, http.MethodDelete, profilePath, nil, nil, http.StatusNoContent)
	request(t, creator, http.MethodDelete, teamPath, nil, nil, http.StatusNoContent)
	if slices.Contains(getTeams(), team.ID) {
		t.Fatal("deleted team remains in the creator's team scopes")
	}
}
