//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestTeamCreatorAccess(t *testing.T) {
	admin := client(t)
	name := "team-owner-" + apitest.UniqueName()
	var user e2eLocalUser
	request(t, admin, http.MethodPost, "/admin/users", map[string]string{"username": name, "role": "user"}, &user, http.StatusCreated)
	userPath := "/admin/users/" + url.PathEscape(user.ID)
	t.Cleanup(func() {
		request(t, admin, http.MethodDelete, userPath, nil, nil, http.StatusNoContent)
	})

	var issued tokenStateCreateResponse
	request(t, admin, http.MethodPost, userPath+"/api-tokens", map[string]string{"name": name, "expires_in": "5m"}, &issued, http.StatusCreated)
	t.Cleanup(func() {
		request(t, admin, http.MethodDelete, userPath+"/api-tokens/"+url.PathEscape(issued.Token.ID), nil, nil, http.StatusNoContent)
	})
	creator := admin.WithBearer(issued.PlaintextToken)
	getTeams := func() []string {
		t.Helper()
		var info struct {
			PrincipalID string   `json:"principal_id"`
			IsAdmin     bool     `json:"is_admin"`
			Teams       []string `json:"teams"`
		}
		request(t, creator, http.MethodGet, "/user/info", nil, &info, http.StatusOK)
		if info.IsAdmin || info.PrincipalID != user.ID {
			t.Fatal("expected the non-admin creator's identity")
		}
		return info.Teams
	}
	if teams := getTeams(); len(teams) != 0 {
		t.Fatalf("new user has %d teams, want 0", len(teams))
	}

	var team struct {
		ID string `json:"team_id"`
	}
	request(t, creator, http.MethodPost, "/teams", map[string]string{"name": name}, &team, http.StatusCreated)
	teamPath := "/teams/" + url.PathEscape(team.ID)
	t.Cleanup(func() {
		request(t, admin, http.MethodDelete, teamPath, nil, nil, http.StatusNoContent, http.StatusNotFound)
	})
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
		request(t, admin, http.MethodDelete, profilePath, nil, nil, http.StatusNoContent, http.StatusNotFound)
	})
	request(t, creator, http.MethodDelete, profilePath, nil, nil, http.StatusNoContent)
	request(t, creator, http.MethodDelete, teamPath, nil, nil, http.StatusNoContent)
	if slices.Contains(getTeams(), team.ID) {
		t.Fatal("deleted team remains in the creator's team scopes")
	}
}
