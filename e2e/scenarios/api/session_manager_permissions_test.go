//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestSessionManagerPermissions(t *testing.T) {
	owner := client(t)
	const base = "/session-managers"
	var team struct {
		ID string `json:"team_id"`
	}
	request(t, owner, "POST", "/teams", map[string]string{"name": apitest.UniqueName()}, &team, 201)
	if team.ID == "" {
		t.Fatal("missing fixture team")
	}
	cleanupAuthorizationResource(t, owner, "/teams/"+url.PathEscape(team.ID))
	issue := func(teamID string, permissions ...string) (*apitest.Client, string) {
		t.Helper()
		body := map[string]any{"name": apitest.UniqueName(), "permissions": permissions, "scope": "personal", "expires_at": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339)}
		if teamID != "" {
			body["scope"] = "team"
			body["team_id"] = teamID
		}
		var tok tokenStateCreateResponse
		request(t, owner, "POST", "/api-tokens", body, &tok, 201)
		if tok.Token.ID == "" || tok.PlaintextToken == "" {
			t.Fatal("missing fixture token")
		}
		path := "/api-tokens/" + url.PathEscape(tok.Token.ID)
		cleanupAuthorizationResource(t, owner, path)
		return owner.WithBearer(tok.PlaintextToken), path
	}
	legacy, _ := issue("", "admin", "session:create", "session:read")
	available, _ := issue("", "settings:list", "session_manager:available")
	request(t, available, "GET", "/settings/managers", nil, nil, 200)
	request(t, legacy, "GET", "/settings/managers", nil, nil, 403)
	request(t, legacy, http.MethodGet, base, nil, nil, 403)
	request(t, legacy, "POST", base+"/registration-tokens", map[string]string{"name": "fixture"}, nil, 403)
	personal, _ := issue("", "session_manager:register", "session_manager:read", "session_manager:list", "session_manager:update", "session_manager:rotate", "session_manager:delete")
	reader, readerPath := issue("", "session_manager:read")
	member, _ := issue(team.ID, "session_manager:register", "session_manager:read", "session_manager:delete")
	type registration struct {
		Manager struct {
			ID string `json:"id"`
		} `json:"manager"`
		RegistrationToken string `json:"registration_token"`
	}
	register := func(c *apitest.Client, scope, teamID string) registration {
		t.Helper()
		var result registration
		request(t, c, "POST", base+"/registration-tokens", map[string]string{"name": apitest.UniqueName(), "scope": scope, "team_id": teamID}, &result, 201)
		if result.Manager.ID == "" || result.RegistrationToken == "" {
			t.Fatal("missing manager registration")
		}
		cleanupAuthorizationResource(t, owner, base+"/"+url.PathEscape(result.Manager.ID))
		return result
	}
	mine := register(personal, "user", "")
	path := base + "/" + url.PathEscape(mine.Manager.ID)
	teamReg := register(member, "team", team.ID)
	teamPath := base + "/" + url.PathEscape(teamReg.Manager.ID)
	request(t, member, "GET", teamPath, nil, nil, 200)
	request(t, member, "GET", path, nil, nil, 404)
	request(t, member, "POST", base+"/registration-tokens", map[string]string{"name": "fixture", "scope": "system"}, nil, 403)
	request(t, member, "GET", "/admin"+path+"/logs", nil, nil, 403)
	request(t, reader, "GET", path, nil, nil, 200)
	request(t, reader, "PATCH", path, map[string]bool{"enabled": true}, nil, 403)
	request(t, reader, "DELETE", path, nil, nil, 403)
	request(t, reader, "POST", path+"/restart", nil, nil, 403)
	request(t, owner, "DELETE", readerPath, nil, nil, 204)
	request(t, reader, "GET", path, nil, nil, 401, 403)
	request(t, personal, "GET", base, nil, nil, 200)
	request(t, personal, "PATCH", path, map[string]string{"name": apitest.UniqueName()}, nil, 200)
	enroll := map[string]string{"instance_id": apitest.UniqueName(), "registration_token": mine.RegistrationToken}
	var connection struct {
		Token string `json:"connection_token"`
	}
	request(t, owner, "POST", base+"/enroll", enroll, &connection, 200)
	if connection.Token == "" {
		t.Fatal("missing connection credential")
	}
	request(t, owner, "POST", base+"/enroll", enroll, nil, 401)
	manager := owner.WithBearer(connection.Token)
	const currentCommands = "/internal/external-session-manager/control/commands?wait=100ms"
	legacyCommands := "/internal/external-session-managers/" + url.PathEscape(mine.Manager.ID) + "/control/commands?wait=100ms"
	request(t, manager, "GET", currentCommands, nil, nil, 204)
	request(t, manager, "GET", legacyCommands, nil, nil, 204)
	request(t, manager, "GET", "/internal"+path+"/version", nil, nil, 200)
	request(t, manager, "GET", "/internal"+teamPath+"/version", nil, nil, 401)
	request(t, manager, "GET", "/internal/external-session-managers/"+teamReg.Manager.ID+"/control/commands", nil, nil, 401)
	request(t, manager, "GET", "/internal"+path+"/sessions/fixture/template-snapshots/tpl_fixture?generation=1", nil, nil, 401)
	request(t, manager, "PUT", "/internal"+path+"/sessions/fixture/managed-files?generation=1", map[string]string{"owner": "fixture"}, nil, 401)
	request(t, personal, "POST", path+"/registration-token", nil, nil, 200)
	request(t, manager, "GET", "/internal"+path+"/version", nil, nil, 401)
	request(t, manager, "GET", currentCommands, nil, nil, 401)
	request(t, manager, "GET", legacyCommands, nil, nil, 401)
	request(t, personal, "DELETE", path, nil, nil, 204)
	request(t, member, "DELETE", teamPath, nil, nil, 204)
}

// Run against an existing dedicated manager, including after workload retirement.
// These two independent API reads both need the control queue to make progress.
func TestSessionManagerControlProgress(t *testing.T) {
	id, pool := os.Getenv("E2E_PARAM_MANAGER_ID"), os.Getenv("E2E_PARAM_POOL")
	if id == "" || pool == "" {
		t.Skip("requires a dedicated preview manager and pool")
	}
	c := client(t)
	waitForTeamPoolOnline(t, c, pool, id, 15*time.Second)
	request(t, c, http.MethodGet, "/admin/session-runners", nil, nil, http.StatusOK)
}
