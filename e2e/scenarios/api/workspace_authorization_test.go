//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestWorkspaceAuthorization(t *testing.T) {
	owner := client(t)
	var team struct {
		ID string `json:"team_id"`
	}
	request(t, owner, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, http.StatusCreated)
	cleanupAuthorizationResource(t, owner, "/teams/"+url.PathEscape(team.ID))

	importWorkspace := func(scope, teamID string) string {
		t.Helper()
		var workspace struct {
			ID string `json:"id"`
		}
		if err := owner.DoMultipartFile(t.Context(), "/workspaces/imports/claude",
			map[string]string{"scope": scope, "team_id": teamID}, "transcript", apitest.UniqueName()+".jsonl",
			strings.NewReader("{\"type\":\"summary\"}\n"), &workspace, http.StatusCreated); err != nil {
			t.Fatal(err)
		}
		if workspace.ID == "" {
			t.Fatal("import response omitted the workspace ID")
		}
		cleanupAuthorizationResource(t, owner, "/workspaces/"+url.PathEscape(workspace.ID))
		return workspace.ID
	}

	createToken := func(permissions []string, teamID string) (*apitest.Client, string) {
		t.Helper()
		scope := "personal"
		if teamID != "" {
			scope = "team"
		}
		var issued tokenStateCreateResponse
		request(t, owner, http.MethodPost, "/api-tokens", map[string]any{
			"name": apitest.UniqueName(), "scope": scope, "team_id": teamID,
			"permissions": permissions, "expires_at": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
		}, &issued, http.StatusCreated)
		if issued.Token.ID == "" || issued.PlaintextToken == "" {
			t.Fatal("token creation response omitted credentials")
		}
		path := "/api-tokens/" + url.PathEscape(issued.Token.ID)
		cleanupAuthorizationResource(t, owner, path)
		return owner.WithBearer(issued.PlaintextToken), path
	}

	personalID := importWorkspace("user", "")
	teamWorkspaceID := importWorkspace("team", team.ID)
	personalPath := "/workspaces/" + url.PathEscape(personalID)
	teamPath := "/workspaces/" + url.PathEscape(teamWorkspaceID)

	sessionOnly, _ := createToken([]string{"session:read", "session:create"}, "")
	request(t, sessionOnly, http.MethodGet, personalPath, nil, nil, http.StatusForbidden)
	request(t, sessionOnly, http.MethodGet, "/workspaces", nil, nil, http.StatusForbidden)
	request(t, sessionOnly, http.MethodPost, "/start?dry_run=true",
		map[string]string{"scope": "user", "workspace_id": personalID}, nil, http.StatusForbidden)

	alias := "/session-context-templates/"
	request(t, sessionOnly, http.MethodGet, alias+personalID, nil, nil, http.StatusForbidden)
	request(t, sessionOnly, http.MethodPatch, alias+personalID, map[string]string{"name": "denied"}, nil, http.StatusForbidden)
	request(t, sessionOnly, http.MethodDelete, alias+personalID, nil, nil, http.StatusForbidden)
	request(t, sessionOnly, http.MethodPost, "/start?dry_run=true", map[string]string{"scope": "user", "context_template_id": personalID}, nil, http.StatusForbidden)

	// A selector resolves only visible ready revisions, even without list/read.
	launcher, launcherPath := createToken([]string{"session:create", "workspace:use"}, team.ID)
	start := func(selector map[string]string, want int) {
		t.Helper()
		request(t, launcher, http.MethodPost, "/start?dry_run=true", map[string]any{"scope": "team", "team_id": team.ID, "workspace_selector": selector}, nil, want)
	}
	start(map[string]string{"id": personalID}, http.StatusNotFound)
	request(t, launcher, http.MethodPost, "/start?dry_run=true", map[string]string{"scope": "team", "team_id": team.ID, "context_template_id": personalID}, nil, http.StatusForbidden)
	duplicate := importWorkspace("team", team.ID)
	name := apitest.UniqueName()
	for _, id := range []string{teamWorkspaceID, duplicate} {
		request(t, owner, http.MethodPatch, alias+id, map[string]string{"name": name}, nil, http.StatusOK)
	}
	start(map[string]string{"name": name}, http.StatusConflict)
	request(t, owner, http.MethodDelete, launcherPath, nil, nil, http.StatusNoContent)
	start(map[string]string{"name": name}, http.StatusUnauthorized)

	reader, readerTokenPath := createToken([]string{"workspace:list", "workspace:read"}, team.ID)
	request(t, reader, http.MethodGet, teamPath, nil, nil, http.StatusOK)
	request(t, reader, http.MethodGet, "/session-context-templates/"+url.PathEscape(teamWorkspaceID), nil, nil, http.StatusOK)
	request(t, reader, http.MethodGet, personalPath, nil, nil, http.StatusForbidden)
	request(t, reader, http.MethodPatch, teamPath, map[string]string{"name": apitest.UniqueName()}, nil, http.StatusForbidden)
	request(t, reader, http.MethodDelete, teamPath, nil, nil, http.StatusForbidden)

	var listed struct {
		Workspaces []struct {
			ID string `json:"id"`
		} `json:"workspaces"`
	}
	request(t, reader, http.MethodGet, "/workspaces", nil, &listed, http.StatusOK)
	var ids []string
	for _, workspace := range listed.Workspaces {
		ids = append(ids, workspace.ID)
	}
	if !slices.Contains(ids, teamWorkspaceID) || slices.Contains(ids, personalID) {
		t.Fatalf("unexpected workspace visibility: %v", ids)
	}
	writer, _ := createToken([]string{"workspace:update", "workspace:delete"}, "")
	request(t, writer, http.MethodPatch, personalPath, map[string]string{"name": apitest.UniqueName()}, nil, http.StatusOK)
	request(t, writer, http.MethodGet, personalPath, nil, nil, http.StatusForbidden)
	request(t, writer, http.MethodDelete, personalPath, nil, nil, http.StatusNoContent)
	request(t, owner, http.MethodGet, personalPath, nil, nil, http.StatusNotFound)

	request(t, owner, http.MethodDelete, readerTokenPath, nil, nil, http.StatusNoContent)
	request(t, reader, http.MethodGet, teamPath, nil, nil, http.StatusUnauthorized)
}
