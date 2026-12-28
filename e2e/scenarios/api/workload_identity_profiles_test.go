//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestWorkloadIdentityProfiles(t *testing.T) {
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true for the preview WIF scenario")
	}
	pool := os.Getenv("E2E_PARAM_POOL")
	namespace := os.Getenv("E2E_PARAM_MANAGER_NAMESPACE")
	team := os.Getenv("E2E_PARAM_TEAM_ID")
	if pool == "" || namespace == "" || team == "" {
		t.Fatal("pool, manager_namespace and team_id are required")
	}
	c := client(t)
	apitest.EnsureWIFTeamSettings(t, c, team)
	teamProfileID, teamWorkspaceID := createWorkloadIdentityResources(t, c, team)
	start := func(scope, teamID, tag, profile string) map[string]any {
		tags := map[string]string{"e2e_run": tag}
		if profile != "" {
			tags["wif"] = profile
		}
		return map[string]any{
			"scope": scope, "team_id": teamID, "tags": tags,
			"params": map[string]any{"pool": pool, "agent_type": "pi", "session_ttl": "10m"},
		}
	}

	for _, denied := range []struct{ scope, teamID, profile string }{
		{"user", "", "analytics"},
		{"team", team, "artifacts"},
		{"user", "", "undefined-wif-profile"},
	} {
		var unexpected struct {
			SessionID string `json:"session_id"`
		}
		request(t, c, http.MethodPost, "/start", start(denied.scope, denied.teamID, apitest.UniqueName(), denied.profile), &unexpected, http.StatusForbidden)
		if unexpected.SessionID != "" {
			t.Fatalf("rejected request returned session %q", unexpected.SessionID)
		}
	}
	stockCtx, cancelStock := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancelStock()
	workloadServices := func(t *testing.T, ctx context.Context, selector string) []string {
		t.Helper()
		ids, err := apitest.KubectlCommand(ctx, namespace, "get", "service", "-l",
			"agentapi.proxy/session-pool="+pool+","+selector,
			"-o", `jsonpath={range .items[*]}{.metadata.labels.agentapi\.proxy/session-id}{" "}{end}`).Output()
		if err != nil {
			t.Fatalf("inspect workload identity runners: %v", err)
		}
		return strings.Fields(string(ids))
	}
	var prewarmed []string
	for len(prewarmed) == 0 {
		prewarmed = workloadServices(t, stockCtx, "agentapi.proxy/stock=true,agentapi.proxy/wif-profile=artifacts")
		if len(prewarmed) == 0 {
			select {
			case <-stockCtx.Done():
				t.Fatal("no prewarmed artifacts runner appeared")
			case <-time.After(2 * time.Second):
			}
		}
	}
	for _, allowed := range []struct{ name, scope, teamID, profile, account, profileID, workspaceID string }{
		{"personal_tag", "user", "", "artifacts", "wif-artifacts", "", ""},
		{"team_tag", "team", team, "analytics", "wif-analytics", "", ""},
		{"team_profile_personal_session", "user", "", "analytics", "wif-analytics", teamProfileID, ""},
		{"team_workspace_personal_session", "user", "", "analytics", "wif-analytics", "", teamWorkspaceID},
		{"without_wif", "user", "", "", "agentapi-proxy-session", "", ""},
	} {
		t.Run(allowed.name, func(t *testing.T) {
			previous := workloadServices(t, t.Context(), "!agentapi.proxy/stock")
			tag := apitest.UniqueName()
			var result struct {
				SessionID string `json:"session_id"`
			}
			body := start(allowed.scope, allowed.teamID, tag, allowed.profile)
			if allowed.profileID != "" || allowed.workspaceID != "" {
				delete(body["tags"].(map[string]string), "wif")
				body["session_profile_id"] = allowed.profileID
				body["workspace_id"] = allowed.workspaceID
			}
			if allowed.workspaceID != "" {
				body["params"].(map[string]any)["agent_type"] = "claude-acp"
			}
			request(t, c, http.MethodPost, "/start", body, &result,
				http.StatusOK, http.StatusCreated, http.StatusAccepted)
			if result.SessionID == "" {
				t.Fatal("start response did not contain session_id")
			}
			var runnerID string
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				defer cancel()
				path := "/sessions/" + url.PathEscape(result.SessionID)
				if err := c.Do(ctx, http.MethodDelete, path, nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound); err != nil {
					t.Errorf("delete workload identity session %s: %v", result.SessionID, err)
					return
				}
				if runnerID != "" {
					service := "service/agentapi-session-" + runnerID + "-svc"
					if out, err := apitest.KubectlCommand(ctx, namespace, "wait", "--for=delete", service, "--timeout=90s").CombinedOutput(); err != nil {
						t.Errorf("wait for session runner %s deletion: %v: %s", runnerID, err, out)
					}
				}
			})
			if allowed.scope == "team" {
				waitForTeamSessionStatus(t, c, team, tag, result.SessionID, 3*time.Minute, "active", "running", "stable")
			} else {
				status := waitForSessionStatus(t, c, tag, result.SessionID, 3*time.Minute, "active", "running", "stable", "error", "failed")
				if status == "error" || status == "failed" {
					t.Fatalf("session %s reached status %q before becoming ready", result.SessionID, status)
				}
			}
			claimCtx, cancelClaim := context.WithTimeout(t.Context(), 30*time.Second)
			for runnerID == "" {
				var claimed []string
				for _, id := range workloadServices(t, claimCtx, "!agentapi.proxy/stock") {
					if !slices.Contains(previous, id) {
						claimed = append(claimed, id)
					}
				}
				switch len(claimed) {
				case 0:
					select {
					case <-claimCtx.Done():
						cancelClaim()
						t.Fatalf("session %s did not acquire a runner in the dedicated pool", result.SessionID)
					case <-time.After(2 * time.Second):
					}
				case 1:
					runnerID = claimed[0]
				default:
					cancelClaim()
					t.Fatalf("session %s acquired ambiguous runner candidates %v", result.SessionID, claimed)
				}
			}
			cancelClaim()
			if allowed.profile == "artifacts" && !slices.Contains(prewarmed, runnerID) {
				t.Fatalf("session used runner %q outside the prewarmed artifacts inventory %v", runnerID, prewarmed)
			}
			pod := networkSandboxPodName(t, namespace, runnerID)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			actual, err := apitest.KubectlCommand(ctx, namespace, "get", "pod", pod, "-o", "jsonpath={.spec.serviceAccountName}").Output()
			cancel()
			if err != nil || strings.TrimSpace(string(actual)) != allowed.account {
				t.Fatalf("profile %q Pod ServiceAccount = %q, want %q: %v", allowed.profile, actual, allowed.account, err)
			}
			if allowed.profile != "" {
				request(t, c, http.MethodPost, "/sessions/"+url.PathEscape(result.SessionID)+"/share",
					map[string]string{"mode": "read_write"}, nil, http.StatusForbidden)
			}
		})
	}
}

func createWorkloadIdentityResources(t *testing.T, c *apitest.Client, team string) (string, string) {
	t.Helper()
	var user struct {
		PrincipalID string `json:"principal_id"`
	}
	request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	settingsPath := "/settings/" + url.PathEscape(user.PrincipalID)
	var settings struct {
		Enabled []string `json:"enabled_team_session_profile_ids"`
	}
	request(t, c, http.MethodGet, settingsPath, nil, &settings, http.StatusOK)

	cleanup := func(method, path string, body any, statuses ...int) {
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := c.Do(ctx, method, path, body, nil, statuses...); err != nil {
				t.Errorf("clean up %s: %v", path, err)
			}
		})
	}
	var profile struct{ ID string }
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": apitest.UniqueName(), "scope": "team", "team_id": team,
		"config": map[string]any{"tags": map[string]string{"wif": "analytics"}},
	}, &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("team WIF session profile has no ID")
	}
	cleanup(http.MethodDelete, "/session-profiles/"+url.PathEscape(profile.ID), nil, http.StatusNoContent, http.StatusNotFound)
	cleanup(http.MethodPut, settingsPath, map[string]any{"enabled_team_session_profile_ids": append([]string{}, settings.Enabled...)}, http.StatusOK)
	request(t, c, http.MethodPut, settingsPath, map[string]any{
		"enabled_team_session_profile_ids": append(slices.Clone(settings.Enabled), profile.ID),
	}, nil, http.StatusOK)

	var workspace struct{ ID string }
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	err := c.DoMultipartFile(ctx, "/workspaces/imports/claude", map[string]string{
		"scope": "team", "team_id": team,
	}, "transcript", "transcript.jsonl", strings.NewReader(claudeWorkspaceTranscript), &workspace, http.StatusCreated)
	if err != nil || workspace.ID == "" {
		t.Fatalf("import team WIF workspace: id=%q err=%v", workspace.ID, err)
	}
	workspacePath := "/workspaces/" + url.PathEscape(workspace.ID)
	cleanup(http.MethodDelete, workspacePath, nil, http.StatusNoContent, http.StatusNotFound)
	request(t, c, http.MethodPatch, workspacePath, map[string]any{
		"allow_personal_use": true, "tags": map[string]string{"wif": "analytics"},
	}, nil, http.StatusOK)
	return profile.ID, workspace.ID
}

func TestScheduledWorkloadIdentity(t *testing.T) {
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true for scheduled WIF sessions")
	}
	pool, team := os.Getenv("E2E_PARAM_POOL"), os.Getenv("E2E_PARAM_TEAM_ID")
	if pool == "" || team == "" {
		t.Fatal("pool and team_id are required")
	}
	c := client(t)
	apitest.EnsureWIFTeamSettings(t, c, team)
	var user struct {
		PrincipalID string `json:"principal_id"`
	}
	request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.PrincipalID == "" {
		t.Fatal("user info returned no principal ID")
	}
	settingsPath := "/settings/" + url.PathEscape(user.PrincipalID)
	var settings struct {
		Enabled []string `json:"enabled_team_session_profile_ids"`
	}
	request(t, c, http.MethodGet, settingsPath, nil, &settings, http.StatusOK)
	var profile struct{ ID string }
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": apitest.UniqueName(), "scope": "team", "team_id": team,
		"config": map[string]any{"tags": map[string]string{"wif": "analytics", "profile_fixture": "inherited"}},
	}, &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("profile creation returned no ID")
	}
	t.Cleanup(func() {
		request(t, c, http.MethodPut, settingsPath, map[string]any{"enabled_team_session_profile_ids": append([]string{}, settings.Enabled...)}, nil, http.StatusOK)
		request(t, c, http.MethodDelete, "/session-profiles/"+url.PathEscape(profile.ID), nil, nil, http.StatusNoContent, http.StatusNotFound)
	})
	request(t, c, http.MethodPut, settingsPath, map[string]any{
		"enabled_team_session_profile_ids": append(slices.Clone(settings.Enabled), profile.ID),
	}, nil, http.StatusOK)

	for _, scenario := range []struct {
		name, scope, teamID string
		explicit            bool
	}{
		{name: "personal_inherits_team_profile", scope: "user"},
		{name: "personal_explicit_same_value_denied", scope: "user", explicit: true},
		{name: "team_inherits_team_profile", scope: "team", teamID: team},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			tag := apitest.UniqueName()
			query := url.Values{"scope": {scenario.scope}, "tag.e2e_run": {tag}}
			if scenario.teamID != "" {
				query.Set("team_id", scenario.teamID)
			}
			searchPath := "/search?" + query.Encode()
			tags := map[string]string{"e2e_run": tag}
			if scenario.explicit {
				tags["wif"] = "analytics"
			}
			var scheduled scheduleState
			request(t, c, http.MethodPost, "/schedules", map[string]any{
				"name": tag, "scope": scenario.scope, "team_id": scenario.teamID,
				"status": "active", "scheduled_at": time.Now().UTC().Add(48 * time.Hour),
				"session_config": map[string]any{
					"session_profile_id": profile.ID, "tags": tags,
					"params": map[string]string{"pool": pool, "agent_type": "pi", "session_ttl": "10m"},
				},
			}, &scheduled, http.StatusCreated)
			if scheduled.ID == "" {
				t.Fatal("schedule creation returned no ID")
			}
			path := "/schedules/" + url.PathEscape(scheduled.ID)
			t.Cleanup(func() {
				request(t, c, http.MethodDelete, path, nil, nil, http.StatusOK, http.StatusNotFound)
				for _, session := range scheduleSessions(t, c, searchPath) {
					request(t, c, http.MethodDelete, "/sessions/"+url.PathEscape(session.SessionID), nil, nil, http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound)
				}
			})
			if scenario.explicit {
				var denied struct{ Message string }
				request(t, c, http.MethodPost, path+"/trigger", nil, &denied, http.StatusServiceUnavailable)
				if !strings.Contains(denied.Message, "403") || !strings.Contains(denied.Message, "session workload identity is not allowed") {
					t.Fatalf("unexpected trigger rejection: %q", denied.Message)
				}
				if sessions := scheduleSessions(t, c, searchPath); len(sessions) != 0 {
					t.Fatalf("denied trigger created sessions: %+v", sessions)
				}
				return
			}
			var started triggerResult
			requestScheduledTrigger(t, c, path+"/trigger", &started)
			query.Set("tag.profile_fixture", "inherited")
			query.Set("tag.wif", "analytics")
			sessions := scheduleSessions(t, c, "/search?"+query.Encode())
			if len(sessions) != 1 || sessions[0].SessionID != started.SessionID || started.SessionID == "" {
				t.Fatalf("expected the triggered session with both inherited tags: session=%q search=%+v", started.SessionID, sessions)
			}
		})
	}
}
