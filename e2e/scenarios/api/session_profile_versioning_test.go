//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

type versionedSessionProfile struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version int    `json:"version"`
	Config  struct {
		Tags map[string]string `json:"tags"`
	} `json:"config"`
}

func TestSessionProfileVersioning(t *testing.T) {
	c := client(t)
	name := apitest.UniqueName()
	var profile versionedSessionProfile
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": name, "scope": "user", "config": map[string]any{"tags": map[string]string{"profile_revision": "v1"}},
	}, &profile, http.StatusCreated)
	if profile.ID == "" || profile.Version != 1 {
		t.Fatalf("unexpected created profile: %+v", profile)
	}
	profilePath := "/session-profiles/" + url.PathEscape(profile.ID)
	t.Cleanup(func() {
		request(t, c, http.MethodDelete, profilePath, nil, nil, http.StatusNoContent, http.StatusNotFound)
	})

	for version := 2; version <= 5; version++ {
		request(t, c, http.MethodPut, profilePath, map[string]any{
			"name": name, "config": map[string]any{"tags": map[string]string{"profile_revision": "v" + strconv.Itoa(version)}},
		}, &profile, http.StatusOK)
		if profile.Version != version {
			t.Fatalf("update returned version %d, want %d", profile.Version, version)
		}
	}

	var history struct {
		Versions []versionedSessionProfile `json:"versions"`
	}
	request(t, c, http.MethodGet, profilePath+"/versions", nil, &history, http.StatusOK)
	if len(history.Versions) != 4 {
		t.Fatalf("retained versions = %d, want current plus three previous", len(history.Versions))
	}
	for index, want := range []int{5, 4, 3, 2} {
		if history.Versions[index].Version != want {
			t.Fatalf("versions[%d] = %d, want %d", index, history.Versions[index].Version, want)
		}
	}

	var preview struct {
		ResolvedVersion int `json:"resolved_session_profile_version"`
		Effective       struct {
			Tags map[string]string `json:"tags"`
		} `json:"effective_request"`
	}
	request(t, c, http.MethodPost, "/start?dry_run=true", map[string]any{
		"scope": "user", "session_profile_id": profile.ID, "session_profile_version": 2,
	}, &preview, http.StatusOK)
	if preview.ResolvedVersion != 2 || preview.Effective.Tags["profile_revision"] != "v2" {
		t.Fatalf("historical profile was not applied: %+v", preview)
	}

	request(t, c, http.MethodPost, profilePath+"/rollback", map[string]any{"version": 2}, &profile, http.StatusOK)
	if profile.Version != 6 || profile.Config.Tags["profile_revision"] != "v2" {
		t.Fatalf("rollback did not create v6 from v2: %+v", profile)
	}
	request(t, c, http.MethodPost, profilePath+"/rollback", map[string]any{"version": 2}, nil, http.StatusNotFound)
}

func TestSessionProfileWriteGrant(t *testing.T) {
	c := client(t)
	var team struct {
		ID string `json:"team_id"`
	}
	request(t, c, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, http.StatusCreated)
	if team.ID == "" {
		t.Fatal("team ID is missing")
	}
	cleanupAuthorizationResource(t, c, "/teams/"+url.PathEscape(team.ID))
	var token tokenStateCreateResponse
	request(t, c, http.MethodPost, "/api-tokens", map[string]any{
		"name": apitest.UniqueName(), "scope": "team", "team_id": team.ID,
		"permissions": []string{"session_profile:read", "session_profile:update", "session_profile:delete", "session_profile:rollback", "session_profile:copy"},
		"expires_at":  time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
	}, &token, http.StatusCreated)
	if token.Token.ID == "" || token.PlaintextToken == "" {
		t.Fatal("team token is missing")
	}
	cleanupAuthorizationResource(t, c, "/api-tokens/"+url.PathEscape(token.Token.ID))

	var generic tokenStateCreateResponse
	request(t, c, http.MethodPost, "/api-tokens", map[string]any{
		"name": apitest.UniqueName(), "scope": "personal",
		"permissions": []string{"session:read", "session:create"},
		"expires_at":  time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
	}, &generic, http.StatusCreated)
	if generic.Token.ID == "" || generic.PlaintextToken == "" {
		t.Fatal("generic token is missing")
	}
	cleanupAuthorizationResource(t, c, "/api-tokens/"+url.PathEscape(generic.Token.ID))

	var sessionOnly tokenStateCreateResponse
	request(t, c, http.MethodPost, "/api-tokens", map[string]any{
		"name": apitest.UniqueName(), "scope": "personal",
		"permissions": []string{"session:create", "session_profile:read"},
		"expires_at":  time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
	}, &sessionOnly, http.StatusCreated)
	if sessionOnly.Token.ID == "" || sessionOnly.PlaintextToken == "" {
		t.Fatal("personal token is missing")
	}
	cleanupAuthorizationResource(t, c, "/api-tokens/"+url.PathEscape(sessionOnly.Token.ID))

	var profile versionedSessionProfile
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": apitest.UniqueName(), "scope": "user", "config": map[string]any{},
	}, &profile, http.StatusCreated)
	if profile.ID == "" || profile.Version != 1 {
		t.Fatalf("unexpected initial profile: %+v", profile)
	}
	path := "/session-profiles/" + url.PathEscape(profile.ID)
	cleanupAuthorizationResource(t, c, path)
	genericClient := c.WithBearer(generic.PlaintextToken)
	for _, endpoint := range []string{"/session-profiles", path, path + "/versions"} {
		request(t, genericClient, http.MethodGet, endpoint, nil, nil, http.StatusForbidden)
	}
	request(t, genericClient, http.MethodPost, "/session-profiles/preview", map[string]string{"scope": "user"}, nil, http.StatusForbidden)
	originalName := profile.Name
	name := apitest.UniqueName()
	patch := map[string]string{"name": name}
	var readable versionedSessionProfile
	sessionClient := c.WithBearer(sessionOnly.PlaintextToken)
	request(t, sessionClient, http.MethodGet, path, nil, &readable, http.StatusOK)
	if readable.ID != profile.ID {
		t.Fatalf("profile read permission returned the wrong profile: %+v", readable)
	}
	request(t, sessionClient, http.MethodGet, path+"/versions", nil, nil, http.StatusOK)
	request(t, sessionClient, http.MethodPost, "/session-profiles/preview", map[string]string{"scope": "user"}, nil, http.StatusOK)
	teamClient := c.WithBearer(token.PlaintextToken)
	request(t, teamClient, http.MethodGet, path, nil, nil, http.StatusForbidden, http.StatusNotFound)
	request(t, teamClient, http.MethodGet, path+"/versions", nil, nil, http.StatusForbidden, http.StatusNotFound)
	var listed struct {
		Profiles []versionedSessionProfile `json:"session_profiles"`
	}
	request(t, teamClient, http.MethodGet, "/session-profiles", nil, &listed, http.StatusOK)
	for _, item := range listed.Profiles {
		if item.ID == profile.ID {
			t.Fatal("personal profile appeared in the team list")
		}
	}
	request(t, sessionClient, http.MethodPut, path, patch, nil, http.StatusForbidden)
	request(t, sessionClient, http.MethodDelete, path, nil, nil, http.StatusForbidden)
	request(t, c.WithBearer(token.PlaintextToken), http.MethodPut, path, patch, nil, http.StatusForbidden, http.StatusNotFound)
	var unchanged versionedSessionProfile
	request(t, c, http.MethodGet, path, nil, &unchanged, http.StatusOK)
	if unchanged.Name != profile.Name || unchanged.Version != profile.Version {
		t.Fatal("a different scope modified the personal profile")
	}
	request(t, c, http.MethodPut, path, patch, &profile, http.StatusOK)
	if profile.Name != name || profile.Version != 2 {
		t.Fatalf("unexpected updated profile: %+v", profile)
	}

	rollback := map[string]int{"version": 1}
	request(t, teamClient, http.MethodPost, path+"/rollback", rollback, nil, http.StatusForbidden, http.StatusNotFound)
	request(t, teamClient, http.MethodDelete, path, nil, nil, http.StatusForbidden, http.StatusNotFound)
	request(t, c, http.MethodGet, path, nil, &unchanged, http.StatusOK)
	if unchanged.Version != 2 || unchanged.Name != name {
		t.Fatalf("another scope changed the personal profile: %+v", unchanged)
	}
	request(t, c, http.MethodPost, path+"/rollback", rollback, &profile, http.StatusOK)
	if profile.Version != 3 || profile.Name != originalName {
		t.Fatalf("unexpected rolled-back profile: %+v", profile)
	}
	transfer := map[string]string{
		"resource_type": "session_profile", "resource_id": profile.ID,
		"target_scope": "team", "target_team_id": team.ID,
	}
	request(t, teamClient, http.MethodPost, "/resources/transfer", transfer, nil, http.StatusForbidden, http.StatusNotFound)
	var copied transferResult
	request(t, c, http.MethodPost, "/resources/transfer", transfer, &copied, http.StatusOK)
	if copied.Status != "copied" || copied.TargetResourceID == "" || copied.TargetResourceID == profile.ID {
		t.Fatalf("unexpected profile copy: %+v", copied)
	}
	copiedPath := "/session-profiles/" + url.PathEscape(copied.TargetResourceID)
	cleanupAuthorizationResource(t, c, copiedPath)
	request(t, teamClient, http.MethodGet, copiedPath, nil, nil, http.StatusOK)
	request(t, teamClient, http.MethodGet, copiedPath+"/versions", nil, nil, http.StatusOK)
	request(t, teamClient, http.MethodPut, copiedPath, patch, &profile, http.StatusOK)
	request(t, teamClient, http.MethodPost, copiedPath+"/rollback", rollback, &profile, http.StatusOK)
	request(t, teamClient, http.MethodDelete, copiedPath, nil, nil, http.StatusNoContent)

	request(t, c, http.MethodDelete, "/api-tokens/"+url.PathEscape(sessionOnly.Token.ID), nil, nil, http.StatusNoContent)
	request(t, sessionClient, http.MethodGet, path, nil, nil, http.StatusUnauthorized)
	request(t, c, http.MethodDelete, path, nil, nil, http.StatusNoContent)
	request(t, c, http.MethodGet, path, nil, nil, http.StatusNotFound)
}
