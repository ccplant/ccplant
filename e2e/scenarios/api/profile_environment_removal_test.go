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

func TestProfileEnvironmentSecretRemoval(t *testing.T) {
	api, _ := githubFixtureServer(t)
	c := api.WithBearer("gho_fixture_admin")
	var created struct {
		ID string `json:"id"`
	}
	request(t, c, http.MethodPost, "/session-profiles", map[string]any{
		"name": apitest.UniqueName(), "scope": "user",
		"config": map[string]any{"environment": map[string]string{"KEEP": "one", "PI_MODEL": "two"}},
	}, &created, http.StatusCreated)
	if created.ID == "" {
		t.Fatal("missing profile ID")
	}
	path := "/session-profiles/" + url.PathEscape(created.ID)
	t.Cleanup(func() { request(t, c, http.MethodDelete, path, nil, nil, http.StatusNoContent, http.StatusNotFound) })
	read := func(want ...string) []map[string]string {
		t.Helper()
		var saved struct {
			Config struct {
				Keys     []string            `json:"environment_keys"`
				Bindings []map[string]string `json:"secret_bindings"`
			} `json:"config"`
		}
		request(t, c, http.MethodGet, path, nil, &saved, http.StatusOK)
		if !slices.Equal(saved.Config.Keys, want) || len(saved.Config.Bindings) != len(want) {
			t.Fatalf("saved keys %v and %d bindings, want %v", saved.Config.Keys, len(saved.Config.Bindings), want)
		}
		return saved.Config.Bindings
	}
	bindings := read("KEEP", "PI_MODEL")
	if bindings[0]["secret_id"] == "" || bindings[0]["secret_id"] != bindings[1]["secret_id"] {
		t.Fatal("expected one shared Secret")
	}
	for _, b := range bindings {
		if b["key"] != b["name"] {
			t.Fatal("expected variable name as Secret key")
		}
	}
	request(t, c, http.MethodPut, path, map[string]any{"config": map[string]any{
		"remove_environment_keys": []string{"PI_MODEL"}, "secret_bindings": bindings,
	}}, nil, http.StatusOK)
	read("KEEP")
	request(t, c, http.MethodPut, path, map[string]any{"config": map[string]any{
		"remove_environment_keys": []string{"KEEP"},
	}}, nil, http.StatusOK)
	read()
}
