//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

type slackBotWorkspaceSelector struct {
	ID   string            `json:"id,omitempty"`
	Name string            `json:"name,omitempty"`
	Tags map[string]string `json:"tags,omitempty"`
}

func TestSlackBotWorkspaceSelectorFollowsReplacement(t *testing.T) {
	c := client(t)
	name := apitest.UniqueName()
	workspaceName := name + "-workspace"
	workspaceIDs := make([]string, 0, 2)
	var botPath string
	t.Cleanup(func() {
		if botPath != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			_ = c.Do(ctx, http.MethodDelete, botPath, nil, nil, http.StatusNoContent, http.StatusNotFound)
			cancel()
		}
		for _, id := range workspaceIDs {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			_ = c.Do(ctx, http.MethodDelete, "/workspaces/"+url.PathEscape(id), nil, nil, http.StatusNoContent, http.StatusNotFound)
			cancel()
		}
	})

	importWorkspace := func(filename string) string {
		var workspace struct {
			ID string `json:"id"`
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		err := c.DoMultipartFile(ctx, "/workspaces/imports/claude", map[string]string{
			"scope": "user", "name": workspaceName,
		}, "transcript", filename+".jsonl", strings.NewReader("{\"type\":\"summary\"}\n"), &workspace, http.StatusCreated)
		cancel()
		if err != nil || workspace.ID == "" {
			t.Fatalf("import workspace %q: id=%q err=%v", filename, workspace.ID, err)
		}
		workspaceIDs = append(workspaceIDs, workspace.ID)
		return workspace.ID
	}

	oldID := importWorkspace(name + "-old")
	var created struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/slackbots", map[string]any{
		"name": name, "scope": "user", "status": "paused",
		"allowed_channel_names": []string{name},
		"bot_token":             "xoxb-" + name, "app_token": "xapp-" + name,
		"session_config": map[string]any{
			"workspace_selector": map[string]any{"name": workspaceName},
		},
	}, &created, http.StatusCreated)
	if created.ID == "" {
		t.Fatal("created SlackBot has no ID")
	}
	botPath = "/slackbots/" + url.PathEscape(created.ID)

	readSelector := func() slackBotWorkspaceSelector {
		var bot struct {
			SessionConfig struct {
				WorkspaceSelector slackBotWorkspaceSelector `json:"workspace_selector"`
			} `json:"session_config"`
		}
		request(t, c, http.MethodGet, botPath, nil, &bot, http.StatusOK)
		if bot.SessionConfig.WorkspaceSelector.Name != workspaceName {
			t.Fatalf("stored workspace selector=%+v", bot.SessionConfig.WorkspaceSelector)
		}
		return bot.SessionConfig.WorkspaceSelector
	}
	previewWorkspace := func(selector slackBotWorkspaceSelector) string {
		var preview struct {
			EffectiveRequest struct {
				WorkspaceID string `json:"workspace_id"`
			} `json:"effective_request"`
		}
		request(t, c, http.MethodPost, "/start?dry_run=true", map[string]any{
			"scope": "user", "workspace_selector": selector,
		}, &preview, http.StatusOK)
		return preview.EffectiveRequest.WorkspaceID
	}

	selector := readSelector()
	if got := previewWorkspace(selector); got != oldID {
		t.Fatalf("initial selector resolved workspace %q, want %q", got, oldID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err := c.Do(ctx, http.MethodDelete, "/workspaces/"+url.PathEscape(oldID), nil, nil, http.StatusNoContent); err != nil {
		cancel()
		t.Fatalf("delete old workspace: %v", err)
	}
	cancel()

	newID := importWorkspace(name + "-new")
	if got := previewWorkspace(readSelector()); got != newID {
		t.Fatalf("replacement selector resolved workspace %q, want %q", got, newID)
	}
}
