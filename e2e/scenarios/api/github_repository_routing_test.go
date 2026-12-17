//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestPersonalSessionGitHubRepositoryRouting(t *testing.T) {
	c := client(t)
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" {
		t.Fatal("set E2E_PARAM_LIVE_SESSION=true to allocate real sessions")
	}
	pool := os.Getenv("E2E_PARAM_POOL")
	namespace := os.Getenv("E2E_PARAM_MANAGER_NAMESPACE")
	repository := os.Getenv("E2E_PARAM_REPOSITORY")
	connectionID := os.Getenv("E2E_PARAM_CONNECTION_ID")
	teamID := os.Getenv("E2E_PARAM_TEAM_ID")
	if pool == "" || namespace == "" || repository == "" || connectionID == "" || teamID == "" {
		t.Fatal("pool, manager_namespace, repository, connection_id and team_id are required")
	}

	for _, scope := range []string{"user", "team"} {
		t.Run(scope+"_workspace", func(t *testing.T) {
			var workspace struct {
				ID string `json:"id"`
			}
			fields := map[string]string{"scope": scope}
			if scope == "team" {
				fields["team_id"] = teamID
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			err := c.DoMultipartFile(ctx, "/workspaces/imports/claude", fields, "transcript",
				apitest.UniqueName()+".jsonl", strings.NewReader("{\"type\":\"summary\"}\n"), &workspace, http.StatusCreated)
			cancel()
			if err != nil || workspace.ID == "" {
				t.Fatalf("import workspace: id=%q err=%v", workspace.ID, err)
			}
			workspacePath := "/workspaces/" + url.PathEscape(workspace.ID)
			t.Cleanup(func() {
				request(t, c, http.MethodDelete, workspacePath, nil, nil, http.StatusNoContent, http.StatusNotFound)
			})
			if scope == "team" {
				request(t, c, http.MethodPatch, workspacePath, map[string]bool{"allow_personal_use": true}, nil, http.StatusOK)
			}

			tag := "github-routing-" + apitest.UniqueName()
			var created struct {
				SessionID string `json:"session_id"`
			}
			request(t, c, http.MethodPost, "/start", map[string]any{
				"scope": "user", "workspace_id": workspace.ID,
				"tags":   map[string]string{"repository": repository, "e2e_run": tag},
				"params": map[string]any{"pool": pool, "agent_type": "pi", "session_ttl": "10m"},
			}, &created, http.StatusOK, http.StatusCreated, http.StatusAccepted)
			if created.SessionID == "" {
				t.Fatal("start response omitted session_id")
			}
			t.Cleanup(func() {
				deleteAndWaitForNoRunnerOwner(t, c, "/sessions/"+url.PathEscape(created.SessionID), created.SessionID, 2*time.Minute)
			})

			waitForSessionStatus(t, c, tag, created.SessionID, 3*time.Minute, "active", "stable", "running")
			runnerID := waitForDinDRunnerID(t, c, created.SessionID, pool, 30*time.Second)
			pod := networkSandboxPodName(t, namespace, runnerID)
			ctx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			logs, err := apitest.KubectlCommand(ctx, namespace, "logs", pod, "-c", "agentapi").Output()
			if err != nil {
				t.Fatalf("read provisioner logs: %v", err)
			}
			marker := "[GITHUB_BROKER] Configuring broker-backed GitHub authentication for host github.com connection_id=" + strconv.Quote(connectionID)
			if !strings.Contains(string(logs), marker) {
				t.Fatal("provisioner did not report the expected github.com organization connection")
			}
			remote, err := apitest.KubectlCommand(ctx, namespace, "exec", pod, "-c", "agentapi", "--",
				"git", "-C", "/home/agentapi/workdir/repo", "config", "--get", "remote.origin.url").Output()
			if err != nil {
				t.Fatalf("read repository origin: %v", err)
			}
			want := "https://github.com/" + repository
			if strings.TrimSuffix(strings.TrimSpace(string(remote)), ".git") != want {
				t.Fatalf("repository origin did not match %s", want)
			}
		})
	}
}
