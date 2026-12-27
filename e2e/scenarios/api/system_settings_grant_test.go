//go:build e2e

package api_test

import (
	"net/http"
	"testing"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestSystemSettingsGrant(t *testing.T) {
	owner := client(t)
	const path = "/admin/system-settings"
	const versions = path + "/versions"
	// Exercise the authorized CAS check without creating a snapshot of real deployment secrets.
	stale := map[string]any{"base_version": int64(1 << 62), "sections": map[string]any{}}
	adminOnly, _ := userFileToken(t, owner, "", "admin")
	nonAdmin, _ := userFileToken(t, owner, "", "system_settings:read", "system_settings:list_versions", "system_settings:update")
	reader, revoke := userFileToken(t, owner, "", "admin", "system_settings:read")
	history, _ := userFileToken(t, owner, "", "admin", "system_settings:list_versions")
	writer, _ := userFileToken(t, owner, "", "admin", "system_settings:update")
	check := func(actor *apitest.Client, method, target string, input any, status int) {
		t.Helper()
		// Never include response bodies in a failure report.
		if err := actor.Do(t.Context(), method, target, input, nil, status); err != nil {
			t.Fatalf("%s %s expected %d", method, target, status)
		}
	}
	for _, actor := range []*apitest.Client{adminOnly, nonAdmin} {
		check(actor, http.MethodGet, path, nil, 403)
		check(actor, http.MethodGet, versions, nil, 403)
		check(actor, http.MethodPut, path, stale, 403)
	}
	check(reader, http.MethodGet, path, nil, 200)
	check(reader, http.MethodGet, versions, nil, 403)
	check(reader, http.MethodPut, path, stale, 403)
	check(history, http.MethodGet, versions, nil, 200)
	check(history, http.MethodGet, path, nil, 403)
	check(writer, http.MethodGet, path, nil, 403)
	check(writer, http.MethodPut, path, stale, 409)
	request(t, owner, http.MethodDelete, revoke, nil, nil, http.StatusNoContent)
	check(reader, http.MethodGet, path, nil, 401)
}
