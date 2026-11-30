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

func TestStorageStateMachine(t *testing.T) {
	c := client(t)
	pool := strings.TrimSpace(os.Getenv("E2E_PARAM_POOL"))
	if pool == "" {
		t.Fatal("E2E_PARAM_POOL must identify the dedicated session pool")
	}
	name := apitest.UniqueName()
	var storage struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}
	request(t, c, http.MethodPost, "/storages", map[string]any{
		"name": name, "scope": "user", "kind": "object_snapshot",
	}, &storage, http.StatusCreated)
	if storage.ID == "" || storage.State != "ready" {
		t.Fatalf("created storage = %#v, want a ready resource", storage)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = c.Do(ctx, http.MethodDelete, "/storages/"+url.PathEscape(storage.ID), nil, nil,
			http.StatusNoContent, http.StatusNotFound, http.StatusConflict)
	})

	attachment := map[string]any{
		"scope": "user", "tags": map[string]string{"e2e_run": name},
		"params": map[string]any{"pool": pool, "storages": []map[string]any{{
			"storage_id": storage.ID, "mount_path": "/home/agentapi/storage-sm12",
		}}},
	}
	request(t, c, http.MethodPost, "/start?dry_run=true", attachment, nil, http.StatusOK)
	request(t, c, http.MethodPut, "/storages/"+url.PathEscape(storage.ID)+"/files/probe.txt", []byte("ready"), nil, http.StatusOK)

	request(t, c, http.MethodDelete, "/storages/"+url.PathEscape(storage.ID), nil, nil, http.StatusNoContent)
	request(t, c, http.MethodGet, "/storages/"+url.PathEscape(storage.ID), nil, nil, http.StatusNotFound)
	request(t, c, http.MethodPut, "/storages/"+url.PathEscape(storage.ID)+"/files/late.txt", []byte("late"), nil, http.StatusNotFound)
	request(t, c, http.MethodPost, "/start?dry_run=true", attachment, nil,
		http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusInternalServerError)
	request(t, c, http.MethodGet, "/storages/"+url.PathEscape(storage.ID), nil, nil, http.StatusNotFound)
}
