//go:build e2e

package api_test

import (
	"maps"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestScheduledPersonalAuthentication(t *testing.T) {
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to allow scheduled sessions")
	}
	pool, team := os.Getenv("E2E_PARAM_POOL"), os.Getenv("E2E_PARAM_TEAM_ID")
	if pool == "" || team == "" {
		t.Fatal("pool and team_id are required")
	}
	c := client(t)
	var user struct {
		PrincipalID string `json:"principal_id"`
	}
	request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.PrincipalID == "" {
		t.Fatal("user info returned no principal ID")
	}

	type settings struct {
		Name    string            `json:"name"`
		Enabled []string          `json:"enabled_team_session_profile_ids"`
		Sources map[string]string `json:"team_profile_credential_sources"`
		Claude  struct {
			Mode    string `json:"mode"`
			BaseURL string `json:"base_url"`
		} `json:"claude_connection"`
	}
	readSettings := func(path string) settings {
		var current settings
		request(t, c, http.MethodGet, path, nil, &current, http.StatusOK, http.StatusNotFound)
		if current.Name == "" {
			request(t, c, http.MethodPut, path, map[string]any{
				"claude_connection": map[string]string{"mode": "oauth"},
			}, &current, http.StatusOK)
			t.Cleanup(func() {
				request(t, c, http.MethodDelete, path, nil, nil, http.StatusNoContent, http.StatusNotFound)
			})
		}
		return current
	}
	personalPath := "/settings/" + url.PathEscape(user.PrincipalID)
	personal := readSettings(personalPath)
	teamSettings := readSettings("/settings/" + url.PathEscape(team))
	if personal.Claude.Mode != "oauth" || personal.Claude.BaseURL != "" || teamSettings.Claude.Mode != "oauth" || teamSettings.Claude.BaseURL != "" {
		t.Fatal("the dedicated user and team settings must have a Claude OAuth connection with an empty base_url")
	}

	var profile struct{ ID string }
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": apitest.UniqueName(), "scope": "team", "team_id": team, "is_default": false,
		"config": map[string]any{
			"params": map[string]any{"pool": pool, "agent_type": "claude-acp", "claude_auth_mode": "anthropic_compatible"},
		},
	}, &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("profile creation returned no ID")
	}
	t.Cleanup(func() {
		request(t, c, http.MethodDelete, "/session-profiles/"+url.PathEscape(profile.ID), nil, nil, http.StatusNoContent, http.StatusNotFound)
	})
	t.Cleanup(func() {
		priorSources := map[string]string{}
		maps.Copy(priorSources, personal.Sources)
		request(t, c, http.MethodPut, personalPath, map[string]any{
			"enabled_team_session_profile_ids": append([]string{}, personal.Enabled...),
			"team_profile_credential_sources":  priorSources,
		}, nil, http.StatusOK)
	})

	sources := make(map[string]string, len(personal.Sources)+1)
	maps.Copy(sources, personal.Sources)
	for _, source := range []string{"team", "session_user"} {
		t.Run(source, func(t *testing.T) {
			sources[profile.ID] = source
			request(t, c, http.MethodPut, personalPath, map[string]any{
				"enabled_team_session_profile_ids": append(append([]string{}, personal.Enabled...), profile.ID),
				"team_profile_credential_sources":  sources,
			}, nil, http.StatusOK)

			tag := apitest.UniqueName()
			var scheduled scheduleState
			request(t, c, http.MethodPost, "/schedules", map[string]any{
				"name": tag, "scope": "user", "status": "active",
				"scheduled_at": time.Now().UTC().Add(48 * time.Hour),
				"session_config": map[string]any{
					"session_profile_id": profile.ID,
					"tags":               map[string]string{"e2e_run": tag},
				},
			}, &scheduled, http.StatusCreated)
			if scheduled.ID == "" {
				t.Fatal("schedule creation returned no ID")
			}
			path := "/schedules/" + url.PathEscape(scheduled.ID)
			searchPath := "/search?scope=user&tag.e2e_run=" + url.QueryEscape(tag)
			t.Cleanup(func() {
				request(t, c, http.MethodDelete, path, nil, nil, http.StatusOK, http.StatusNoContent, http.StatusNotFound)
			})
			t.Cleanup(func() {
				for _, session := range scheduleSessions(t, c, searchPath) {
					request(t, c, http.MethodDelete, "/sessions/"+url.PathEscape(session.SessionID), nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound)
				}
			})
			if source == "team" {
				var denied struct{ Message string }
				request(t, c, http.MethodPost, path+"/trigger", nil, &denied, http.StatusServiceUnavailable)
				if !strings.Contains(denied.Message, "team authentication settings for the session pool") || !strings.Contains(denied.Message, "base_url is empty") {
					t.Fatal("trigger rejection did not identify the team settings and empty base_url")
				}
				if sessions := scheduleSessions(t, c, searchPath); len(sessions) != 0 {
					t.Fatalf("rejected trigger created %d sessions", len(sessions))
				}
				return
			}
			var started triggerResult
			requestScheduledTrigger(t, c, path+"/trigger", &started)
			if started.SessionID == "" {
				t.Fatal("trigger returned no session ID")
			}
		})
	}
}
