//go:build e2e

package api_test

import (
	"net/http"
	"testing"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestWorkspaceSaveRestore(t *testing.T) {
	runWorkspaceRoundTrip(t, "workspace", "context_template_id")
}

func requireListedWorkspace(t *testing.T, c *apitest.Client, id, snapshotID string) {
	t.Helper()
	var listed struct {
		Workspaces []struct {
			ID         string `json:"id"`
			SnapshotID string `json:"snapshot_id"`
			Status     string `json:"status"`
		} `json:"workspaces"`
	}
	request(t, c, http.MethodGet, "/workspaces", nil, &listed, http.StatusOK)
	for _, item := range listed.Workspaces {
		if item.ID == id && item.Status == "ready" && item.SnapshotID == snapshotID {
			return
		}
	}
	t.Fatalf("ready workspace %s with snapshot %s missing from /workspaces", id, snapshotID)
}
