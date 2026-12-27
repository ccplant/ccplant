//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

type memoryItem struct{ ID, Title, Content, Revision string }

func memoryConditional(c *apitest.Client, rev string) *apitest.Client {
	copy := *c
	httpClient := *c.HTTP
	httpClient.Transport = &userFileTransport{etag: `"` + rev + `"`}
	copy.HTTP = &httpClient
	return &copy
}

func TestMemoryGrant(t *testing.T) {
	owner := client(t)
	createTeam := func() string {
		t.Helper()
		var team struct {
			ID string `json:"team_id"`
		}
		request(t, owner, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, http.StatusCreated)
		if team.ID == "" {
			t.Fatal("missing test team")
		}
		cleanupAuthorizationResource(t, owner, "/teams/"+url.PathEscape(team.ID))
		return team.ID
	}
	team, other := createTeam(), createTeam()
	ops := []string{"memory:save", "memory:search", "memory:read", "memory:update", "memory:delete"}
	generic, _ := userFileToken(t, owner, "", "session:create", "session:read", "session:update", "session:delete")
	personal, _ := userFileToken(t, owner, "", ops...)
	member, _ := userFileToken(t, owner, team, ops...)
	outsider, _ := userFileToken(t, owner, other, ops...)
	reader, revoke := userFileToken(t, owner, "", "memory:read")
	searcher, _ := userFileToken(t, owner, team, "memory:search")
	marker := apitest.UniqueName()
	create := func(actor *apitest.Client, scope, teamID string) memoryItem {
		t.Helper()
		var m memoryItem
		request(t, actor, http.MethodPost, "/memories", map[string]string{"scope": scope, "team_id": teamID, "title": marker, "content": "only-test-data"}, &m, http.StatusCreated)
		if m.ID == "" || m.Revision == "" || m.Title != marker {
			t.Fatal("invalid test memory")
		}
		target := "/memories/" + url.PathEscape(m.ID) + "?scope=" + scope + "&team_id=" + url.QueryEscape(teamID)
		t.Cleanup(func() {
			var latest memoryItem
			request(t, actor, http.MethodGet, target, nil, &latest, http.StatusOK, http.StatusNotFound)
			if latest.ID == m.ID && latest.Title == marker {
				request(t, memoryConditional(actor, latest.Revision), http.MethodDelete, target, nil, nil, http.StatusNoContent, http.StatusNotFound)
			}
		})
		return m
	}
	request(t, generic, http.MethodPost, "/memories", map[string]string{"title": marker}, nil, http.StatusForbidden)
	me := create(personal, "user", "")
	shared := create(member, "team", team)
	mine := "/memories/" + url.PathEscape(me.ID)
	scope := "?scope=team&team_id=" + url.QueryEscape(team)
	target := "/memories/" + url.PathEscape(shared.ID) + scope
	query := "/memories" + scope + "&q=" + url.QueryEscape(marker)
	request(t, reader, http.MethodGet, mine, nil, nil, http.StatusOK)
	request(t, owner, http.MethodDelete, revoke, nil, nil, http.StatusNoContent)
	request(t, reader, http.MethodGet, mine, nil, nil, http.StatusUnauthorized)
	request(t, member, http.MethodGet, mine, nil, nil, http.StatusForbidden)
	request(t, personal, http.MethodGet, target, nil, nil, http.StatusOK)
	request(t, member, http.MethodGet, "/memories/"+url.PathEscape(me.ID)+scope, nil, nil, http.StatusNotFound)
	for _, actor := range []*apitest.Client{generic, outsider} {
		request(t, actor, http.MethodGet, query, nil, nil, http.StatusForbidden)
		request(t, actor, http.MethodGet, target, nil, nil, http.StatusForbidden)
		request(t, memoryConditional(actor, shared.Revision), http.MethodPut, target, map[string]string{"content": "denied"}, nil, http.StatusForbidden)
		request(t, memoryConditional(actor, shared.Revision), http.MethodDelete, target, nil, nil, http.StatusForbidden)
	}
	var found struct{ Memories []memoryItem }
	request(t, searcher, http.MethodGet, target, nil, nil, http.StatusForbidden)
	request(t, reader, http.MethodGet, "/memories?q="+url.QueryEscape(marker), nil, nil, http.StatusForbidden)
	request(t, searcher, http.MethodGet, query, nil, &found, http.StatusOK)
	if len(found.Memories) != 1 || found.Memories[0].ID != shared.ID || found.Memories[0].Content != "" {
		t.Fatal("scope leak in search")
	}
	stale := memoryConditional(member, shared.Revision)
	request(t, stale, http.MethodPut, target, map[string]string{"content": "test-updated"}, nil, http.StatusNoContent)
	request(t, stale, http.MethodPut, target, map[string]string{"content": "stale"}, nil, http.StatusConflict)
	request(t, stale, http.MethodDelete, target, nil, nil, http.StatusConflict)
	var current memoryItem
	request(t, member, http.MethodGet, target, nil, &current, http.StatusOK)
	if current.Content != "test-updated" || current.Revision == shared.Revision {
		t.Fatal("revision was not preserved")
	}
	request(t, memoryConditional(member, current.Revision), http.MethodDelete, target, nil, nil, http.StatusNoContent)
	request(t, member, http.MethodGet, target, nil, nil, http.StatusNotFound)
}
