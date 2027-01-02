//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestTeamPoolSession(t *testing.T) {
	runTeamPoolSession(t, false)
}

func TestTeamSessionBrokerIdentity(t *testing.T) {
	runTeamPoolSession(t, true)
}

func runTeamPoolSession(t *testing.T, verifyBroker bool) {
	t.Helper()
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to run the live team pool scenario")
	}
	managerID := strings.TrimSpace(os.Getenv("E2E_PARAM_MANAGER_ID"))
	if managerID == "" {
		t.Fatal("E2E_PARAM_MANAGER_ID must identify the installed team Session Manager")
	}

	c := client(t)
	teamID := strings.TrimSpace(os.Getenv("E2E_PARAM_TEAM_ID"))
	if teamID == "" {
		t.Fatal("E2E_PARAM_TEAM_ID must identify the dedicated team")
	}

	var managers struct {
		Managers []struct {
			ID      string `json:"id"`
			Scope   string `json:"scope"`
			OwnerID string `json:"owner_id"`
		} `json:"session_managers"`
	}
	request(t, c, http.MethodGet, "/session-managers", nil, &managers, http.StatusOK)
	foundInstalledManager := false
	for _, manager := range managers.Managers {
		if manager.ID == managerID && manager.Scope == "team" && manager.OwnerID == teamID {
			foundInstalledManager = true
			break
		}
	}
	if !foundInstalledManager {
		t.Fatalf("installed manager %q is not owned by team %q", managerID, teamID)
	}

	// Exercise manager creation in team scope without exposing the one-time token.
	var pending struct {
		Manager struct {
			ID      string `json:"id"`
			Scope   string `json:"scope"`
			OwnerID string `json:"owner_id"`
		} `json:"manager"`
	}
	request(t, c, http.MethodPost, "/session-managers/registration-tokens", map[string]any{
		"name": apitest.UniqueName(), "scope": "team", "team_id": teamID,
	}, &pending, http.StatusCreated)
	if pending.Manager.ID == "" || pending.Manager.Scope != "team" || pending.Manager.OwnerID != teamID {
		t.Fatalf("created manager ownership = (%q,%q), want (team,%q)", pending.Manager.Scope, pending.Manager.OwnerID, teamID)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, "/session-managers/"+url.PathEscape(pending.Manager.ID), nil, nil,
			http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete pending team manager: %v", err)
		}
	})

	pool := apitest.UniqueName()
	request(t, c, http.MethodPost, "/session-pools", map[string]any{
		"name": pool, "team_id": teamID,
	}, nil, http.StatusCreated)
	poolPath := "/session-pools/" + url.PathEscape(pool)
	var sessionID, profileID string
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
		defer cancel()
		for {
			if sessionID != "" {
				_ = c.Do(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(sessionID), nil, nil,
					http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound)
			}
			if profileID != "" {
				if err := c.Do(ctx, http.MethodDelete, "/session-profiles/"+url.PathEscape(profileID), nil, nil,
					http.StatusNoContent, http.StatusNotFound); err != nil {
					t.Errorf("delete team pool profile: %v", err)
				}
				profileID = ""
			}
			supplierErr := c.Do(ctx, http.MethodDelete, poolPath+"/suppliers/"+url.PathEscape(managerID), nil, nil,
				http.StatusNoContent, http.StatusNotFound)
			if supplierErr == nil {
				poolErr := c.Do(ctx, http.MethodDelete, poolPath, nil, nil, http.StatusNoContent, http.StatusNotFound)
				if poolErr == nil {
					return
				}
			}
			select {
			case <-ctx.Done():
				t.Errorf("team pool cleanup did not complete")
				return
			case <-time.After(2 * time.Second):
			}
		}
	})

	var bindings struct {
		Bindings []struct {
			SubjectType string `json:"subject_type"`
			SubjectID   string `json:"subject_id"`
			Role        string `json:"role"`
			Enabled     bool   `json:"enabled"`
		} `json:"pool_bindings"`
	}
	request(t, c, http.MethodGet, poolPath+"/bindings", nil, &bindings, http.StatusOK)
	foundTeamBinding := false
	for _, binding := range bindings.Bindings {
		if binding.SubjectType == "team" && binding.SubjectID == teamID && binding.Role == "manage_and_use" && binding.Enabled {
			foundTeamBinding = true
		}
	}
	if !foundTeamBinding {
		t.Fatalf("pool %q did not receive the enabled manage_and_use binding for team %q", pool, teamID)
	}

	request(t, c, http.MethodPost, poolPath+"/suppliers/"+url.PathEscape(managerID), map[string]any{
		"enabled": true, "min_idle": 0, "max_runners": 2,
	}, nil, http.StatusCreated)
	waitForTeamPoolOnline(t, c, pool, managerID, 2*time.Minute)

	var available struct {
		Pools []struct {
			Name string `json:"name"`
		} `json:"session_pools"`
	}
	request(t, c, http.MethodGet, "/available-session-pools?team_id="+url.QueryEscape(teamID), nil, &available, http.StatusOK)
	foundAvailablePool := false
	for _, candidate := range available.Pools {
		if candidate.Name == pool {
			foundAvailablePool = true
			break
		}
	}
	if !foundAvailablePool {
		t.Fatalf("team pool %q was not listed as available for team %q", pool, teamID)
	}

	tag := apitest.UniqueName()
	var started struct {
		SessionID string `json:"session_id"`
	}
	agent := envOrDefault("E2E_PARAM_AGENT_TYPE", "pi")
	if verifyBroker && agent != "pi" {
		t.Fatal("team broker verification requires agent_type=pi")
	}
	start := map[string]any{
		"scope": "team", "team_id": teamID,
		"tags": map[string]string{"e2e_run": tag},
		"params": map[string]any{
			"pool": pool, "agent_type": agent,
			"docker": map[string]any{"enabled": false},
		},
	}
	if agent == "pi" {
		// Pi needs a provider to initialize. No prompts are sent, so a loopback
		// endpoint suffices without using anyone's model credentials.
		var profile struct {
			ID        string `json:"id"`
			Scope     string `json:"scope"`
			TeamID    string `json:"team_id"`
			IsDefault bool   `json:"is_default"`
		}
		config := map[string]any{
			"pool": pool,
			"pi_connection": map[string]string{
				"mode": "openai_compatible", "authentication": "none",
				"base_url": "http://127.0.0.1:19677/v1", "model": "team-pool-fixture",
			},
		}
		if verifyBroker {
			var policy struct {
				ID string `json:"id"`
			}
			request(t, c, http.MethodPost, "/sandbox-policies", map[string]any{
				"name": apitest.UniqueName(), "scope": "team", "team_id": teamID, "count_mode": true,
			}, &policy, http.StatusCreated)
			if policy.ID == "" {
				t.Fatal("team policy missing id")
			}
			t.Cleanup(func() {
				request(t, c, http.MethodDelete, "/sandbox-policies/"+url.PathEscape(policy.ID), nil, nil, http.StatusNoContent, http.StatusOK, http.StatusNotFound)
			})
			config["policy_yaml"] = "version: v1\nresources:\n  sandbox-policies:\n    read: true\n"
			config["command_wrapper_template"] = "test -z \"${AGENTAPI_KEY+x}\" && test \"$AGENTAPI_PROXY_ENDPOINT\" = unix:///tmp/ccplant/provisioner.sock || exit 45; " + profileTeamAuthorizationWrapper(teamID, policy.ID, true)
		}
		request(t, c, http.MethodPost, "/session-profiles", map[string]any{
			"name": apitest.UniqueName(), "scope": "team", "team_id": teamID, "is_default": false,
			"config": config,
		}, &profile, http.StatusCreated)
		profileID = profile.ID
		if profileID == "" || profile.Scope != "team" || profile.TeamID != teamID || profile.IsDefault {
			t.Fatal("expected a non-default profile owned by the supplied team")
		}
		start["session_profile_id"] = profileID
	}
	request(t, c, http.MethodPost, "/start", start, &started, http.StatusOK, http.StatusCreated, http.StatusAccepted)
	if started.SessionID == "" {
		t.Fatal("team session start response omitted session_id")
	}
	sessionID = started.SessionID
	if verifyBroker {
		proveProfileTeamWrapper(t, c, sessionID)
	}
	waitForTeamSessionStatus(t, c, teamID, tag, sessionID, 4*time.Minute, "active", "running")
}

func waitForTeamPoolOnline(t *testing.T, c *apitest.Client, pool, managerID string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		var status struct {
			Managers []struct {
				Manager struct {
					ID string `json:"id"`
				} `json:"manager"`
				Pools  []string `json:"pools"`
				Online bool     `json:"online"`
			} `json:"session_managers"`
		}
		request(t, c, http.MethodGet, "/session-pools/status", nil, &status, http.StatusOK)
		for _, manager := range status.Managers {
			if manager.Manager.ID == managerID && manager.Online {
				for _, suppliedPool := range manager.Pools {
					if suppliedPool == pool {
						return
					}
				}
			}
		}
		if time.Now().Add(2 * time.Second).After(deadline) {
			t.Fatalf("team pool %q did not become online on manager %q", pool, managerID)
		}
		time.Sleep(2 * time.Second)
	}
}

func waitForTeamSessionStatus(t *testing.T, c *apitest.Client, teamID, tag, sessionID string, timeout time.Duration, wanted ...string) {
	t.Helper()
	want := make(map[string]bool, len(wanted))
	for _, status := range wanted {
		want[status] = true
	}
	deadline := time.Now().Add(timeout)
	last := "not found"
	for {
		var out struct {
			Sessions []searchSession `json:"sessions"`
		}
		path := "/search?scope=team&team_id=" + url.QueryEscape(teamID) + "&tag.e2e_run=" + url.QueryEscape(tag)
		request(t, c, http.MethodGet, path, nil, &out, http.StatusOK)
		for _, session := range out.Sessions {
			if session.SessionID == sessionID {
				last = strings.ToLower(session.Status)
				if want[last] {
					return
				}
			}
		}
		if time.Now().Add(2 * time.Second).After(deadline) {
			t.Fatalf("team session %s did not reach status %v; last status %q", sessionID, wanted, last)
		}
		time.Sleep(2 * time.Second)
	}
}
