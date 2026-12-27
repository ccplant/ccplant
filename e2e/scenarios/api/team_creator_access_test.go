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
		"permissions": []string{"session:read", "session:create", "session:delete", "settings:read", "settings:write", "settings:delete", "team:create", "team_membership:read", "team:rename", "team:delete", "session_profile:create", "session_profile:read", "session_profile:delete", "credentials:read", "credentials:write", "credentials:delete"},
		"expires_at":  time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339),
	}, &issued, http.StatusCreated)
	t.Cleanup(func() {
		request(t, caller, http.MethodDelete, "/api-tokens/"+url.PathEscape(issued.Token.ID), nil, nil, http.StatusNoContent)
	})
	creator := caller.WithBearer(issued.PlaintextToken)
	var creatorID string
	getTeams := func() []string {
		t.Helper()
		var info struct {
			PrincipalID string   `json:"principal_id"`
			IsAdmin     bool     `json:"is_admin"`
			Teams       []string `json:"teams"`
		}
		request(t, creator, http.MethodGet, "/user/info", nil, &info, http.StatusOK)
		if info.IsAdmin {
			t.Fatal("expected a non-admin creator")
		}
		creatorID = info.PrincipalID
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

	var membership struct {
		Members []struct {
			PrincipalID string `json:"principal_id"`
			Role        string `json:"role"`
		} `json:"members"`
	}
	request(t, creator, http.MethodGet, teamPath+"/members", nil, &membership, http.StatusOK)
	if creatorID == "" || len(membership.Members) != 1 ||
		membership.Members[0].PrincipalID != creatorID || membership.Members[0].Role != "admin" {
		t.Fatalf("expected the creator to be the sole initial member with role admin, got %+v", membership.Members)
	}
	request(t, creator, http.MethodPatch, teamPath, map[string]string{"name": name + "-renamed"}, nil, http.StatusOK)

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

	settingsPath := "/settings/" + url.PathEscape(team.ID)
	credentialsPath := "/credentials/" + url.PathEscape(team.ID)
	for _, path := range []string{settingsPath, credentialsPath} {
		t.Run(path, func(t *testing.T) {
			request(t, creator, http.MethodPut, path, map[string]any{}, nil, http.StatusOK)
			t.Cleanup(func() {
				request(t, creator, http.MethodDelete, path, nil, nil, http.StatusOK)
			})
			request(t, creator, http.MethodGet, path, nil, nil, http.StatusOK)
		})
	}
	request(t, creator, http.MethodDelete, teamPath, nil, nil, http.StatusNoContent)
	if slices.Contains(getTeams(), team.ID) {
		t.Fatal("deleted team remains in the creator's team scopes")
	}
	for _, path := range []string{settingsPath, credentialsPath} {
		request(t, creator, http.MethodGet, path, nil, nil, http.StatusForbidden)
		request(t, creator, http.MethodPut, path, map[string]any{}, nil, http.StatusForbidden)
	}
}
