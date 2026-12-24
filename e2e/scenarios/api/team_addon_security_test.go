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

type teamAddonE2E struct {
	ID           string   `json:"id"`
	TeamID       string   `json:"team_id"`
	DisplayName  string   `json:"display_name"`
	UIOrigin     string   `json:"ui_origin"`
	Capabilities []string `json:"capabilities"`
	TagPolicy    *struct {
		Required    map[string]string `json:"required"`
		VisibleKeys []string          `json:"visible_keys"`
	} `json:"tag_policy,omitempty"`
}

func TestTeamAddonSecurityBoundary(t *testing.T) {
	c := client(t)
	var user struct {
		Teams []string `json:"teams"`
	}
	request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if len(user.Teams) == 0 {
		t.Fatal("team addon E2E requires an authenticated user with a dedicated team binding")
	}
	teamID := user.Teams[0]
	origin := strings.TrimSpace(os.Getenv("E2E_PARAM_ADDON_MANIFEST_ORIGIN"))
	if origin == "" {
		t.Skip("E2E_PARAM_ADDON_MANIFEST_ORIGIN is required")
	}
	var manifest struct {
		Digest string `json:"digest"`
	}
	request(t, c, http.MethodPost, "/team-addons/manifest", map[string]any{"team_id": teamID, "ui_origin": origin}, &manifest, http.StatusOK)

	request(t, c, http.MethodPost, "/team-addons", map[string]any{
		"team_id": teamID, "display_name": "Unsafe", "ui_origin": "http://unsafe.example.test",
	}, nil, http.StatusBadRequest)
	request(t, c, http.MethodPost, "/team-addons", map[string]any{
		"team_id": "e2e/not-a-member-" + apitest.UniqueName(), "display_name": "Escape", "ui_origin": "https://escape.example.test",
	}, nil, http.StatusForbidden)

	name := "Team " + apitest.UniqueName()
	var created teamAddonE2E
	request(t, c, http.MethodPost, "/team-addons", map[string]any{
		"team_id": teamID, "display_name": name, "description": "team ownership E2E",
		"ui_origin": origin, "manifest_digest": manifest.Digest,
	}, &created, http.StatusCreated)
	if !strings.HasPrefix(created.ID, "ta-") || created.TeamID != teamID {
		t.Fatalf("unexpected team addon identity: %+v", created)
	}
	if len(created.Capabilities) == 0 {
		t.Fatalf("manifest capabilities were not persisted: %+v", created.Capabilities)
	}
	path := "/team-addons/" + url.PathEscape(created.ID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, path, nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete team addon: %v", err)
		}
	})

	var catalog struct {
		Addons []struct {
			Name      string `json:"name"`
			Scope     string `json:"scope"`
			TeamID    string `json:"team_id"`
			TagPolicy *struct {
				Required map[string]string `json:"required"`
			} `json:"tag_policy"`
		} `json:"addons"`
	}
	request(t, c, http.MethodGet, "/addon-catalog", nil, &catalog, http.StatusOK)
	found := false
	for _, addon := range catalog.Addons {
		if addon.Name == created.ID {
			found = addon.Scope == "team" && addon.TeamID == teamID
		}
	}
	if !found {
		t.Fatal("team registration was not catalogued with its immutable team scope")
	}

	request(t, c, http.MethodPut, path, map[string]any{
		"team_id": "e2e/other", "display_name": name, "ui_origin": created.UIOrigin, "manifest_digest": manifest.Digest,
	}, nil, http.StatusBadRequest)
	var listed struct {
		Addons []teamAddonE2E `json:"addons"`
	}
	request(t, c, http.MethodGet, "/team-addons?team_id="+url.QueryEscape(teamID), nil, &listed, http.StatusOK)
	visible := false
	for _, addon := range listed.Addons {
		visible = visible || addon.ID == created.ID
	}
	if !visible {
		t.Fatal("created registration is missing from its team management list")
	}
}
