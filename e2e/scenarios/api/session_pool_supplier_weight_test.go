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

func TestSessionPoolSupplierWeightedRouting(t *testing.T) {
	managerIDs := []string{
		strings.TrimSpace(os.Getenv("E2E_PARAM_MANAGER_ID")),
		strings.TrimSpace(os.Getenv("E2E_PARAM_MANAGER_ID_2")),
	}
	if managerIDs[0] == "" || managerIDs[1] == "" || managerIDs[0] == managerIDs[1] {
		t.Fatal("E2E_PARAM_MANAGER_ID and E2E_PARAM_MANAGER_ID_2 must identify two distinct online preview Session Managers")
	}

	c := client(t)
	pool := apitest.UniqueName()
	request(t, c, http.MethodPost, "/session-pools", map[string]any{"name": pool}, nil, http.StatusCreated)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, managerID := range managerIDs {
			if err := c.Do(ctx, http.MethodDelete, "/session-pools/"+url.PathEscape(pool)+"/suppliers/"+url.PathEscape(managerID), nil, nil,
				http.StatusNoContent, http.StatusNotFound); err != nil {
				t.Errorf("delete weighted supplier %q: %v", managerID, err)
			}
		}
		if err := c.Do(ctx, http.MethodDelete, "/session-pools/"+url.PathEscape(pool), nil, nil,
			http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete weighted supplier pool: %v", err)
		}
	})

	weights := []int{1, 9}
	for index, managerID := range managerIDs {
		path := "/session-pools/" + url.PathEscape(pool) + "/suppliers/" + url.PathEscape(managerID)
		var supplier struct {
			Weight int `json:"weight"`
		}
		request(t, c, http.MethodPost, path, map[string]any{"enabled": true, "weight": weights[index]}, &supplier, http.StatusCreated)
		if supplier.Weight != weights[index] {
			t.Fatalf("supplier %q weight=%d, want %d", managerID, supplier.Weight, weights[index])
		}
	}

	lightPath := "/session-pools/" + url.PathEscape(pool) + "/suppliers/" + url.PathEscape(managerIDs[0])
	request(t, c, http.MethodPatch, lightPath, map[string]any{"weight": 0}, nil, http.StatusBadRequest)

	counts := map[string]int{}
	for range 100 {
		var preview struct {
			DryRun    bool `json:"dry_run"`
			Placement struct {
				Pool      string `json:"pool"`
				ManagerID string `json:"manager_id"`
			} `json:"placement"`
		}
		request(t, c, http.MethodPost, "/start?dry_run=true", map[string]any{
			"scope":  "user",
			"params": map[string]any{"pool": pool, "agent_type": "pi", "docker": map[string]any{"enabled": false}},
		}, &preview, http.StatusOK)
		if !preview.DryRun || preview.Placement.Pool != pool {
			t.Fatalf("unexpected weighted supplier preview: %+v", preview)
		}
		if preview.Placement.ManagerID != managerIDs[0] && preview.Placement.ManagerID != managerIDs[1] {
			t.Fatalf("weighted supplier selected manager outside candidates: %q", preview.Placement.ManagerID)
		}
		counts[preview.Placement.ManagerID]++
	}

	light, heavy := counts[managerIDs[0]], counts[managerIDs[1]]
	if light == 0 || heavy == 0 {
		t.Fatalf("weighted supplier routing must optimistically reach both managers: counts=%v", counts)
	}
	if heavy <= light {
		t.Fatalf("weight 9 supplier should be selected more often than weight 1 supplier: counts=%v", counts)
	}
}
