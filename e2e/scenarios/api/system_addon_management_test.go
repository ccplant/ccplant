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

type systemAddonE2E struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	UIOrigin    string `json:"ui_origin"`
	Access      string `json:"access"`
	Enabled     bool   `json:"enabled"`
	TagPolicy   *struct {
		Required map[string]string `json:"required"`
	} `json:"tag_policy,omitempty"`
}

func TestSystemAddonManagement(t *testing.T) {
	c := client(t)
	name := apitest.UniqueName()
	path := "/admin/system-addons/" + url.PathEscape(name)
	origin := strings.TrimSpace(os.Getenv("E2E_PARAM_ADDON_MANIFEST_ORIGIN"))
	if origin == "" {
		t.Skip("E2E_PARAM_ADDON_MANIFEST_ORIGIN is required")
	}
	var manifest struct {
		Digest string `json:"digest"`
	}
	request(t, c, http.MethodPost, "/admin/system-addons/manifest", map[string]any{"ui_origin": origin}, &manifest, http.StatusOK)
	var created systemAddonE2E
	request(t, c, http.MethodPost, "/admin/system-addons", map[string]any{
		"name": name, "display_name": "System addon E2E", "publisher": "E2E", "ui_origin": origin,
		"access": "authenticated", "manifest_digest": manifest.Digest,
	}, &created, http.StatusCreated)
	if created.Name != name || created.UIOrigin != origin || !created.Enabled {
		t.Fatalf("unexpected system addon: %+v", created)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, path, nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("delete system addon: %v", err)
		}
	})

	var catalog struct {
		Addons []struct{ Name, Scope string } `json:"addons"`
	}
	request(t, c, http.MethodGet, "/addon-catalog", nil, &catalog, http.StatusOK)
	found := false
	for _, addon := range catalog.Addons {
		found = found || addon.Name == name && addon.Scope == "operator"
	}
	if !found {
		t.Fatal("system addon was not immediately visible in the catalog")
	}

	var updated systemAddonE2E
	request(t, c, http.MethodPut, path, map[string]any{
		"name": name, "display_name": "System addon E2E updated", "publisher": "E2E", "ui_origin": origin,
		"access": "admin", "manifest_digest": manifest.Digest, "enabled": false,
	}, &updated, http.StatusOK)
	if updated.Access != "admin" || updated.Enabled {
		t.Fatalf("system addon update was not persisted: %+v", updated)
	}

	var listed struct {
		Addons []systemAddonE2E `json:"addons"`
	}
	request(t, c, http.MethodGet, "/admin/system-addons", nil, &listed, http.StatusOK)
	found = false
	for _, addon := range listed.Addons {
		found = found || addon.Name == name && !addon.Enabled
	}
	if !found {
		t.Fatal("disabled addon is missing from the admin management list")
	}
	request(t, c, http.MethodDelete, path, nil, nil, http.StatusNoContent)
}
