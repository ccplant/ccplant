//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

const storageTombstoneMountPath = "/home/agentapi/storage-tombstone-e2e"

func TestStorageTombstoneConsistency(t *testing.T) {
	testStorageSync(t, nil)
}

// The operator restarts only the dedicated preview API. No infrastructure
// credentials or restart permissions are needed by the test process.
func TestStorageBrokerRestart(t *testing.T) {
	signal := os.Getenv("E2E_PARAM_RESTART_SIGNAL")
	if signal == "" {
		t.Fatal("set E2E_PARAM_RESTART_SIGNAL to a new file path")
	}
	if _, err := os.Stat(signal); !os.IsNotExist(err) {
		t.Fatal("restart signal must not exist before the test")
	}
	testStorageSync(t, func() {
		t.Log("Storage synchronized. Restart the dedicated preview API and create the signal file after health succeeds.")
		deadline := time.Now().Add(3 * time.Minute)
		for time.Now().Before(deadline) {
			if info, err := os.Stat(signal); err == nil && info.Mode().IsRegular() {
				return
			}
			time.Sleep(time.Second)
		}
		t.Fatal("timed out waiting for preview API restart")
	})
}

func testStorageSync(t *testing.T, afterSync func()) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to run storage tombstone consistency")
	}
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the dedicated preview pool")
	}
	agentType := envOrDefault("E2E_PARAM_AGENT_TYPE", "pi")
	c := client(t)
	name := apitest.UniqueName()
	var storage, profile storageNamespaceResource
	var sessionIDs []string
	t.Cleanup(func() { cleanupStorageNamespaceResources(t, c, sessionIDs, profile.ID, storage.ID) })

	request(t, c, http.MethodPost, "/storages", map[string]any{
		"name": name + "-storage", "description": "XSM-07 E2E; automatically deleted",
		"scope": "user", "kind": "object_snapshot",
	}, &storage, http.StatusCreated)

	// Keep changing shared.txt so it is dirty when the remote tombstone arrives.
	// The background observer publishes converged.txt only after sync removes it.
	wrapper := "mkdir -p " + storageTombstoneMountPath + "; " +
		"printf initial > " + storageTombstoneMountPath + "/shared.txt; " +
		"(while test -e " + storageTombstoneMountPath + "/shared.txt; do " +
		"printf x >> " + storageTombstoneMountPath + "/shared.txt; sleep 1; done; " +
		"printf converged > " + storageTombstoneMountPath + "/converged.txt) & exec {{ .Command }}"
	config := map[string]any{
		"pool": pool, "command_wrapper_template": wrapper,
		"params": map[string]any{"agent_type": agentType, "session_ttl": "10m", "storages": []map[string]any{{
			"storage_id": storage.ID, "mount_path": storageTombstoneMountPath,
		}}},
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": name + "-profile", "scope": "user", "is_default": false, "config": config,
	}, &profile, http.StatusCreated)

	var started struct {
		SessionID string `json:"session_id"`
	}
	request(t, c, http.MethodPost, "/start", map[string]any{
		"scope": "user", "session_profile_id": profile.ID,
		"tags": map[string]string{"e2e_run": name},
	}, &started, http.StatusOK)
	if started.SessionID == "" {
		t.Fatal("start response must contain session_id")
	}
	sessionIDs = append(sessionIDs, started.SessionID)
	waitForSessionStatus(t, c, name, started.SessionID, 4*time.Minute, "active", "running", "stable")
	waitForStorageFiles(t, c, storage.ID, 2*time.Minute, "shared.txt")

	if afterSync != nil {
		afterSync()
	}
	filePath := "/storages/" + url.PathEscape(storage.ID) + "/files/shared.txt"
	request(t, c, http.MethodDelete, filePath, nil, nil, http.StatusOK)
	waitForStorageFiles(t, c, storage.ID, 2*time.Minute, "converged.txt")
	request(t, c, http.MethodPut, filePath, []byte("stale"), nil, http.StatusConflict)

	var manifest struct {
		Files []struct {
			Path    string `json:"path"`
			Deleted bool   `json:"deleted"`
		} `json:"files"`
	}
	request(t, c, http.MethodGet, "/storages/"+url.PathEscape(storage.ID)+"/files?include_deleted=true", nil, &manifest, http.StatusOK)
	foundTombstone := false
	for _, file := range manifest.Files {
		foundTombstone = foundTombstone || file.Path == "shared.txt" && file.Deleted
	}
	if !foundTombstone {
		t.Fatalf("manifest did not retain shared.txt tombstone: %#v", manifest)
	}

	request(t, c, http.MethodDelete, "/storages/"+url.PathEscape(storage.ID), nil, nil, http.StatusNoContent)
	request(t, c, http.MethodPost, "/start?dry_run=true", map[string]any{
		"scope": "user", "session_profile_id": profile.ID,
	}, nil, http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusInternalServerError)
	request(t, c, http.MethodGet, "/storages/"+url.PathEscape(storage.ID), nil, nil, http.StatusNotFound)
}
