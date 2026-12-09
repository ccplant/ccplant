//go:build e2e

package api_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

type addonResource struct {
	ID     string            `json:"id"`
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels"`
}

func requireOnlyAddonResources(t *testing.T, raw json.RawMessage, addon, expectedID string) {
	t.Helper()
	var rows []addonResource
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("invalid resource list: %v", err)
	}
	found := false
	for _, row := range rows {
		if row.Labels["ccplant.io/addon"] != addon {
			t.Fatalf("label filter leaked resource %s from another addon", row.ID)
		}
		found = found || row.ID == expectedID
	}
	if !found {
		t.Fatalf("created addon resource %s missing from filtered list", expectedID)
	}
}

func TestAddonSecurityBoundary(t *testing.T) {
	c := client(t)

	t.Run("catalog requires authentication and is browser safe", func(t *testing.T) {
		out := object(t, c, "/addon-catalog")
		requireArray(t, out, "addons")
		anonymous := &apitest.Client{BaseURL: c.BaseURL, HTTP: c.HTTP}
		request(t, anonymous, http.MethodGet, "/addon-catalog", nil, nil, 401, 403)
	})

	addon := "e2e-" + apitest.UniqueName()
	labels := map[string]string{
		"ccplant.io/addon":           addon,
		"ccplant.io/addon-instance":  apitest.UniqueName(),
		"ccplant.io/addon-component": "primary",
	}
	filter := url.QueryEscape("ccplant.io/addon=" + addon)

	t.Run("schedule labels compose and isolate resources", func(t *testing.T) {
		var created addonResource
		request(t, c, http.MethodPost, "/schedules", map[string]any{
			"name": apitest.UniqueName(), "scope": "user", "status": "paused",
			"cron_expr": "0 0 1 1 *", "timezone": "UTC", "session_config": map[string]any{}, "labels": labels,
		}, &created, 201)
		if created.ID == "" || created.Labels["ccplant.io/addon"] != addon {
			t.Fatal("schedule did not preserve addon labels")
		}
		t.Cleanup(func() { request(t, c, http.MethodDelete, "/schedules/"+url.PathEscape(created.ID), nil, nil, 200, 404) })
		out := object(t, c, "/schedules?scope=user&label="+filter)
		requireOnlyAddonResources(t, out["schedules"], addon, created.ID)
	})

	t.Run("webhook labels compose and isolate resources", func(t *testing.T) {
		var created addonResource
		request(t, c, http.MethodPost, "/webhooks", map[string]any{
			"name": apitest.UniqueName(), "scope": "user", "status": "paused", "type": "custom", "labels": labels,
			"triggers": []any{map[string]any{"name": "disabled", "enabled": false, "conditions": map[string]any{"go_template": "{{ false }}"}}},
		}, &created, 201)
		if created.ID == "" || created.Labels["ccplant.io/addon"] != addon {
			t.Fatal("webhook did not preserve addon labels")
		}
		t.Cleanup(func() { request(t, c, http.MethodDelete, "/webhooks/"+url.PathEscape(created.ID), nil, nil, 200, 404) })
		out := object(t, c, "/webhooks?scope=user&label="+filter)
		requireOnlyAddonResources(t, out["webhooks"], addon, created.ID)
	})

	t.Run("invalid label is rejected", func(t *testing.T) {
		request(t, c, http.MethodPost, "/schedules", map[string]any{
			"name": apitest.UniqueName(), "scope": "user", "status": "paused", "cron_expr": "0 0 1 1 *",
			"labels": map[string]string{"bad label": "value"},
		}, nil, 400)
	})
}
