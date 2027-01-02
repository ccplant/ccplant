//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestProfileEnvironmentRemoval(t *testing.T) {
	c := client(t)
	var created struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": apitest.UniqueName(), "scope": "user",
		"config": map[string]any{"environment": map[string]string{"KEEP": "one", "DROP": "two"}},
	}, &created, http.StatusCreated)
	if created.ID == "" {
		t.Fatal("missing profile ID")
	}
	path := "/session-profiles/" + url.PathEscape(created.ID)
	t.Cleanup(func() { request(t, c, http.MethodDelete, path, nil, nil, http.StatusNoContent, http.StatusNotFound) })
	check := func(want ...string) {
		t.Helper()
		var saved struct {
			Config struct {
				Keys []string `json:"environment_keys"`
			} `json:"config"`
		}
		request(t, c, http.MethodGet, path, nil, &saved, http.StatusOK)
		if !slices.Equal(saved.Config.Keys, want) {
			t.Fatalf("saved keys %v, want %v", saved.Config.Keys, want)
		}
	}
	remove := func(key string) {
		t.Helper()
		request(t, c, http.MethodPut, path, map[string]any{"config": map[string]any{"remove_environment_keys": []string{key}}}, nil, http.StatusOK)
	}
	check("DROP", "KEEP")
	remove("DROP")
	check("KEEP")
	remove("KEEP")
	check()
}
