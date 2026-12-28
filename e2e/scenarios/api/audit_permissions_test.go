//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestAuditPermissions(t *testing.T) {
	owner := client(t)
	const base = "/admin/audit-events"
	const settings = base + "/retention"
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
	legacy, _ := issue("", "admin", "session:read", "session:create")
	ordinary, _ := issue("", "audit_event:list", "audit_event:read", "audit_event:sensitive")
	service, _ := issue(team.ID, "audit_event:list", "audit_event:retention_update")
	for _, c := range []*apitest.Client{legacy, ordinary, service} {
		request(t, c, "GET", base, nil, nil, 403)
		request(t, c, "GET", settings, nil, nil, 403)
		request(t, c, "PUT", settings, map[string]any{"days": 0, "version": "0"}, nil, 403)
	}
	reader, revoke := issue("", "admin", "audit_event:list", "audit_event:read")
	var page struct {
		Events []struct {
			Actor    string `json:"actor_id"`
			Owner    string
			API      *struct{ IP string }
			Executor *struct {
				Args      []string
				Directory string
			}
		}
	}
	request(t, reader, "GET", base+"?limit=5", nil, &page, 200)
	for _, e := range page.Events {
		if e.Actor != "" || e.Owner != "" || e.API != nil && e.API.IP != "" || e.Executor != nil && (len(e.Executor.Args) != 0 || e.Executor.Directory != "") {
			t.Fatal("sensitive audit data in summary")
		}
	}
	request(t, reader, "GET", base+"/executor/00000000-0000-0000-0000-000000000001", nil, nil, 403)
	request(t, reader, "GET", settings, nil, nil, 403)
	req, err := http.NewRequestWithContext(t.Context(), "GET", owner.BaseURL+"/health", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := owner.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if id := resp.Header.Get("X-Audit-Event-ID"); id != "" {
		var event struct {
			ID  string
			API *struct{ IP string }
		}
		path := base + "/" + url.PathEscape(id)
		request(t, ordinary, "GET", path, nil, nil, 403)
		request(t, reader, "GET", path, nil, &event, 200)
		if event.ID != id || event.API == nil || event.API.IP != "" {
			t.Fatal("incorrect redacted health event")
		}
		request(t, owner, "GET", path, nil, &event, 200)
		if event.API.IP == "" {
			t.Fatal("missing health event address")
		}
	} else {
		t.Log("API request recording disabled or header unavailable")
	}
	request(t, owner, "DELETE", revoke, nil, nil, 204, 200)
	request(t, reader, "GET", base, nil, nil, 401)

	type policy struct {
		Days    int    `json:"days"`
		Version string `json:"version"`
	}
	var current, saved policy
	request(t, owner, "GET", settings, nil, &current, 200)
	if current.Version == "" {
		t.Fatal("missing policy revision")
	}
	// Keep the exact same retention period. Only its CAS version changes.
	request(t, owner, "PUT", settings, current, &saved, 200)
	if saved.Days != current.Days || saved.Version == current.Version {
		t.Fatal("unexpected policy")
	}
	request(t, owner, "PUT", settings, current, nil, 409)
	request(t, owner, "PUT", settings, policy{-1, saved.Version}, nil, 400)
}
