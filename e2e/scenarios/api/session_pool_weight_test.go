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

func TestSessionPoolWeightedRouting(t *testing.T) {
	managerID := strings.TrimSpace(os.Getenv("E2E_PARAM_MANAGER_ID"))
	if managerID == "" {
		t.Fatal("E2E_PARAM_MANAGER_ID must identify an online preview Session Manager")
	}

	c := client(t)
	group := apitest.UniqueName()
	var profile struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": group + "-profile", "scope": "user", "is_default": false,
		"config": map[string]any{"params": map[string]any{"agent_type": "pi"}},
	}, &profile, http.StatusCreated)
	if profile.ID == "" {
		t.Fatal("weighted routing profile response omitted id")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, "/session-profiles/"+url.PathEscape(profile.ID), nil, nil,
			http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete weighted routing profile: %v", err)
		}
	})
	pools := []struct {
		name   string
		weight int
	}{
		{name: apitest.UniqueName(), weight: 1},
		{name: apitest.UniqueName(), weight: 9},
	}

	for _, pool := range pools {
		poolPath := "/session-pools/" + url.PathEscape(pool.name)
		request(t, c, http.MethodPost, "/session-pools", map[string]any{
			"name": pool.name, "labels": map[string]string{"e2e-weight-group": group},
		}, nil, http.StatusCreated)
		poolName := pool.name
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := c.Do(ctx, http.MethodDelete, "/session-pools/"+url.PathEscape(poolName)+"/suppliers/"+url.PathEscape(managerID), nil, nil,
				http.StatusNoContent, http.StatusNotFound); err != nil {
				t.Errorf("delete weighted routing supplier for %q: %v", poolName, err)
			}
			if err := c.Do(ctx, http.MethodDelete, "/session-pools/"+url.PathEscape(poolName), nil, nil,
				http.StatusNoContent, http.StatusNotFound); err != nil {
				t.Errorf("delete weighted routing pool %q: %v", poolName, err)
			}
		})

		request(t, c, http.MethodPost, poolPath+"/suppliers/"+url.PathEscape(managerID), map[string]any{
			"enabled": true, "min_idle": 0, "max_runners": 0,
		}, nil, http.StatusCreated)

		var listed struct {
			Bindings []struct {
				ID     string `json:"id"`
				Weight int    `json:"weight"`
			} `json:"pool_bindings"`
		}
		request(t, c, http.MethodGet, poolPath+"/bindings", nil, &listed, http.StatusOK)
		if len(listed.Bindings) != 1 || listed.Bindings[0].ID == "" {
			t.Fatalf("pool %q bindings = %+v, want the creator binding", pool.name, listed.Bindings)
		}
		bindingPath := poolPath + "/bindings/" + url.PathEscape(listed.Bindings[0].ID)
		request(t, c, http.MethodPatch, bindingPath, map[string]any{"weight": 0}, nil, http.StatusBadRequest)
		var weighted struct {
			Weight int `json:"weight"`
		}
		request(t, c, http.MethodPatch, bindingPath, map[string]any{"weight": pool.weight}, &weighted, http.StatusOK)
		if weighted.Weight != pool.weight {
			t.Fatalf("pool %q binding weight = %d, want %d", pool.name, weighted.Weight, pool.weight)
		}
	}

	counts := map[string]int{}
	for range 100 {
		var preview struct {
			DryRun    bool `json:"dry_run"`
			Placement struct {
				Pool string `json:"pool"`
			} `json:"placement"`
		}
		request(t, c, http.MethodPost, "/start?dry_run=true", map[string]any{
			"scope":              "user",
			"session_profile_id": profile.ID,
			"tags":               map[string]string{"allocator.e2e-weight-group": group},
			"params":             map[string]any{"agent_type": "pi", "docker": map[string]any{"enabled": false}},
		}, &preview, http.StatusOK)
		if !preview.DryRun {
			t.Fatal("weighted routing preview did not report dry_run")
		}
		if preview.Placement.Pool != pools[0].name && preview.Placement.Pool != pools[1].name {
			t.Fatalf("weighted routing selected pool outside the labeled candidates: %q", preview.Placement.Pool)
		}
		counts[preview.Placement.Pool]++
	}

	light, heavy := counts[pools[0].name], counts[pools[1].name]
	if light == 0 || heavy == 0 {
		t.Fatalf("weighted routing must optimistically reach both pools across 100 decisions: counts=%v", counts)
	}
	if heavy <= light {
		t.Fatalf("weight 9 pool should be selected more often than weight 1 pool: counts=%v", counts)
	}
}
