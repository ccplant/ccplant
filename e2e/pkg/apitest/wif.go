package apitest

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"
)

// EnsureWIFTeamSettings prepares the profile owner settings required by personal sessions,
// even when the profile only supplies tags. Use a dedicated, idle preview team.
func EnsureWIFTeamSettings(t testing.TB, c *Client, team string) {
	t.Helper()
	path := "/settings/" + url.PathEscape(team)
	var current struct {
		Name    string `json:"name"`
		Message string `json:"message"`
	}
	if err := c.Do(t.Context(), http.MethodGet, path, nil, &current, http.StatusOK, http.StatusNotFound); err != nil {
		t.Fatal(err)
	}
	if current.Name == team {
		return
	}
	if current.Name != "" || current.Message != "Settings not found" {
		t.Fatal("unexpected team settings response")
	}
	if err := c.Do(t.Context(), http.MethodPut, path, struct{}{}, nil, http.StatusOK); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, path, nil, nil, http.StatusOK, http.StatusNotFound); err != nil {
			t.Errorf("clean up WIF team settings: %v", err)
		}
	})
}
