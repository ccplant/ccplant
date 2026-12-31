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

func TestPoolStockReplenishment(t *testing.T) {
	if !strings.EqualFold(os.Getenv("E2E_PARAM_LIVE_SESSION"), "true") {
		t.Skip("set E2E_PARAM_LIVE_SESSION=true to provision idle runners")
	}
	manager := strings.TrimSpace(os.Getenv("E2E_PARAM_MANAGER_ID"))
	if manager == "" {
		t.Fatal("E2E_PARAM_MANAGER_ID must identify the preview Session Manager")
	}
	c := client(t)
	pool := apitest.UniqueName()
	path := "/session-pools/" + pool
	request(t, c, http.MethodPost, "/session-pools", map[string]any{"name": pool}, nil, http.StatusCreated)
	t.Cleanup(func() {
		request(t, c, http.MethodDelete, path, nil, nil, http.StatusNoContent, http.StatusNotFound)
	})
	supplier := path + "/suppliers/" + url.PathEscape(manager)
	request(t, c, http.MethodPost, supplier, map[string]any{
		"enabled": true, "min_idle": 1, "max_runners": 1,
	}, nil, http.StatusCreated)

	waitIdle := func(previous string) string {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline); time.Sleep(3 * time.Second) {
			var inventory struct {
				Runners []runnerInventoryItem `json:"session_runners"`
			}
			request(t, c, http.MethodGet, "/admin/session-runners", nil, &inventory, http.StatusOK)
			for _, r := range inventory.Runners {
				if r.Pool == pool && r.ManagerID == manager && r.ID != "" && r.ID != previous && r.Status == "idle" && r.SessionID == "" {
					return r.ID
				}
			}
		}
		t.Fatalf("pool %s did not produce a new idle runner (previous %q)", pool, previous)
		return ""
	}
	first := waitIdle("")
	request(t, c, http.MethodDelete, "/admin/session-runners/"+url.PathEscape(first)+"?manager_id="+url.QueryEscape(manager), nil, nil, http.StatusNoContent)
	waitIdle(first)
}
