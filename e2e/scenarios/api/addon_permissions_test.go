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

func TestAddonPermissions(t *testing.T) {
	owner := client(t)
	createTeam := func() string {
		t.Helper()
		var team struct {
			ID string `json:"team_id"`
		}
		request(t, owner, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, http.StatusCreated)
		if team.ID == "" {
			t.Fatal("team ID is missing")
		}
		cleanupAuthorizationResource(t, owner, "/teams/"+url.PathEscape(team.ID))
		return team.ID
	}
	team, otherTeam := createTeam(), createTeam()
	origin := os.Getenv("E2E_PARAM_ADDON_MANIFEST_ORIGIN")
	if origin == "" {
		t.Fatal("dedicated addon manifest origin required")
	}
	issue := func(team string, permissions ...string) (*apitest.Client, string) {
		t.Helper()
		var token tokenStateCreateResponse
		request(t, owner, "POST", "/api-tokens", map[string]any{"name": apitest.UniqueName(), "scope": "team", "team_id": team, "permissions": permissions, "expires_at": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339)}, &token, 201)
		if token.Token.ID == "" || token.PlaintextToken == "" {
			t.Fatal("missing token")
		}
		path := "/api-tokens/" + url.PathEscape(token.Token.ID)
		cleanupAuthorizationResource(t, owner, path)
		return owner.WithBearer(token.PlaintextToken), path
	}
	perms := []string{"team_addon:list", "team_addon:create", "team_addon:discover", "team_addon:update", "team_addon:delete", "team_addon:approve", "addon_catalog:list", "addon:execute"}
	a, _ := issue(team, perms...)
	b, _ := issue(otherTeam, perms...)
	legacy, _ := issue(team, "session:read", "session:create", "session:update", "session:delete")
	reader, tokenPath := issue(team, "addon_catalog:list", "team_addon:create", "system_addon:list")
	const base = "/team-addons"
	data := map[string]any{"team_id": team, "ui_origin": origin, "display_name": apitest.UniqueName()}
	request(t, legacy, "GET", base, nil, nil, 403)
	request(t, legacy, "POST", base, data, nil, 403)
	request(t, reader, "GET", "/admin/system-addons", nil, nil, 403)
	request(t, b, "GET", base+"?team_id="+url.QueryEscape(team), nil, nil, 403)
	discovery := map[string]string{"team_id": team, "ui_origin": origin}
	request(t, b, "POST", base+"/manifest", discovery, nil, 403)
	var manifest struct{ Digest string }
	request(t, a, "POST", base+"/manifest", discovery, &manifest, 200)
	if len(manifest.Digest) != 64 {
		t.Fatal("missing approval digest")
	}
	data["manifest_digest"] = strings.Repeat("0", 64)
	request(t, a, "POST", base, data, nil, 409)
	data["manifest_digest"] = manifest.Digest
	request(t, reader, "POST", base, data, nil, 403)
	var added teamAddonE2E
	request(t, a, "POST", base, data, &added, 201)
	if added.TeamID != team || !strings.HasPrefix(added.ID, "ta-") {
		t.Fatal("incorrect addon ownership")
	}
	path := base + "/" + url.PathEscape(added.ID)
	cleanupAuthorizationResource(t, a, path)
	check := "/addon-catalog/" + url.PathEscape(added.ID) + "/validate-manifest"
	request(t, a, "GET", base, nil, nil, 200)
	request(t, reader, "GET", "/addon-catalog", nil, nil, 200)
	request(t, reader, "GET", check, nil, nil, 403)
	request(t, b, "GET", check, nil, nil, 404)
	request(t, b, "DELETE", path, nil, nil, 403, 404)
	request(t, a, "GET", check, nil, nil, 200)
	data["enabled"] = false
	request(t, a, "PUT", path, data, nil, 200)
	request(t, a, "GET", check, nil, nil, 404)
	request(t, a, "DELETE", path, nil, nil, 204)
	request(t, owner, "DELETE", tokenPath, nil, nil, 200, 204)
	request(t, reader, "GET", "/addon-catalog", nil, nil, 401)
}
