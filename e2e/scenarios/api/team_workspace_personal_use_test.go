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

func TestTeamWorkspacePersonalUse(t *testing.T) {
	c := client(t)
	teamID := strings.TrimSpace(os.Getenv("E2E_PARAM_TEAM_ID"))
	if teamID == "" {
		var user struct {
			Teams []string `json:"teams"`
		}
		request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
		if len(user.Teams) == 0 {
			t.Fatal("team workspace E2E requires E2E_PARAM_TEAM_ID or a team membership")
		}
		teamID = user.Teams[0]
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the preview session pool")
	}

	var workspace struct {
		ID               string `json:"id"`
		AllowPersonalUse bool   `json:"allow_personal_use"`
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	err := c.DoMultipartFile(ctx, "/workspaces/imports/claude", map[string]string{
		"scope": "team", "team_id": teamID,
	}, "transcript", apitest.UniqueName()+".jsonl", strings.NewReader("{\"type\":\"summary\"}\n"), &workspace, http.StatusCreated)
	cancel()
	if err != nil || workspace.ID == "" {
		t.Fatalf("import team workspace: id=%q err=%v", workspace.ID, err)
	}
	path := "/workspaces/" + url.PathEscape(workspace.ID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, path, nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete workspace: %v", err)
		}
	})
	if workspace.AllowPersonalUse {
		t.Fatal("new team workspace already allows personal use")
	}

	start := map[string]any{
		"scope": "user", "workspace_id": workspace.ID,
		"params": map[string]any{"pool": pool},
	}
	const preview = "/start?dry_run=true"
	request(t, c, http.MethodPost, preview, start, nil, http.StatusBadRequest)
	request(t, c, http.MethodPatch, path, map[string]bool{"allow_personal_use": true}, nil, http.StatusOK)
	request(t, c, http.MethodGet, path, nil, &workspace, http.StatusOK)
	if !workspace.AllowPersonalUse {
		t.Fatal("personal-use permission was not persisted")
	}

	var result struct {
		EffectiveRequest struct {
			Scope       string `json:"scope"`
			TeamID      string `json:"team_id"`
			WorkspaceID string `json:"workspace_id"`
		} `json:"effective_request"`
	}
	request(t, c, http.MethodPost, preview, start, &result, http.StatusOK)
	if req := result.EffectiveRequest; req.Scope != "user" || req.TeamID != "" || req.WorkspaceID != workspace.ID {
		t.Fatalf("unexpected personal launch request: %#v", req)
	}
	request(t, c, http.MethodPatch, path, map[string]bool{"allow_personal_use": false}, nil, http.StatusOK)
	request(t, c, http.MethodPost, preview, start, nil, http.StatusBadRequest)
}
