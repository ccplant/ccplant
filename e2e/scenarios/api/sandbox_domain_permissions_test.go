//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestSandboxDomainPermissions(t *testing.T) {
	owner := client(t)
	var policy struct {
		ID string `json:"id"`
	}
	request(t, owner, http.MethodPost, "/sandbox-policies", map[string]string{
		"name": apitest.UniqueName(), "scope": "user",
	}, &policy, http.StatusCreated)
	if policy.ID == "" {
		t.Fatal("sandbox policy ID is missing")
	}
	path := "/sandbox-policies/" + url.PathEscape(policy.ID)
	cleanupSandboxDomainPolicy(t, owner, path)
	request(t, owner, http.MethodGet, path+"/domains", nil, nil, http.StatusOK)

	for _, tc := range []struct {
		name        string
		permissions []string
		read, write int
	}{
		{"legacy names", []string{"session:read", "session:create"}, http.StatusForbidden, http.StatusForbidden},
		{"policy read", []string{"sandbox_domain:read_policy"}, http.StatusOK, http.StatusForbidden},
		{"ignored replacement", []string{"sandbox_domain:replace_ignored"}, http.StatusForbidden, http.StatusOK},
		{"session read", []string{"sandbox_domain:read_session"}, http.StatusForbidden, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var token tokenStateCreateResponse
			request(t, owner, http.MethodPost, "/api-tokens", map[string]any{
				"name": apitest.UniqueName(), "scope": "personal", "permissions": tc.permissions,
				"expires_at": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
			}, &token, http.StatusCreated)
			if token.Token.ID == "" || token.PlaintextToken == "" {
				t.Fatal("personal token is missing")
			}
			tokenPath := "/api-tokens/" + url.PathEscape(token.Token.ID)
			cleanupAuthorizationResource(t, owner, tokenPath)
			restricted := owner.WithBearer(token.PlaintextToken)
			request(t, restricted, http.MethodGet, path+"/domains", nil, nil, tc.read)
			request(t, restricted, http.MethodPut, path+"/domains/ignored", map[string][]string{
				"ignored": {"ignored.example"},
			}, nil, tc.write)
			request(t, owner, http.MethodDelete, tokenPath, nil, nil, http.StatusOK, http.StatusNoContent)
			request(t, restricted, http.MethodGet, path+"/domains", nil, nil, http.StatusUnauthorized)
		})
	}
}

func TestSandboxDomainTeamScope(t *testing.T) {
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
	var policy struct {
		ID string `json:"id"`
	}
	request(t, owner, http.MethodPost, "/sandbox-policies", map[string]string{
		"name": apitest.UniqueName(), "scope": "team", "team_id": team,
	}, &policy, http.StatusCreated)
	if policy.ID == "" {
		t.Fatal("sandbox policy ID is missing")
	}
	path := "/sandbox-policies/" + url.PathEscape(policy.ID)
	cleanupSandboxDomainPolicy(t, owner, path)

	for _, tc := range []struct {
		team    string
		ignored string
		read    int
		write   []int
	}{
		{team, "member.example", http.StatusOK, []int{http.StatusOK}},
		{otherTeam, "outsider.example", http.StatusNotFound, []int{http.StatusForbidden, http.StatusNotFound}},
	} {
		var token tokenStateCreateResponse
		request(t, owner, http.MethodPost, "/api-tokens", map[string]any{
			"name": apitest.UniqueName(), "scope": "team", "team_id": tc.team,
			"permissions": []string{"sandbox_domain:read_policy", "sandbox_domain:replace_ignored"},
			"expires_at":  time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
		}, &token, http.StatusCreated)
		if token.Token.ID == "" || token.PlaintextToken == "" {
			t.Fatal("team token is missing")
		}
		cleanupAuthorizationResource(t, owner, "/api-tokens/"+url.PathEscape(token.Token.ID))
		member := owner.WithBearer(token.PlaintextToken)
		request(t, member, http.MethodGet, path+"/domains", nil, nil, tc.read)
		request(t, member, http.MethodPut, path+"/domains/ignored", map[string][]string{
			"ignored": {tc.ignored},
		}, nil, tc.write...)
	}
	var observed struct {
		Ignored []string `json:"ignored"`
	}
	request(t, owner, http.MethodGet, path+"/domains", nil, &observed, http.StatusOK)
	if len(observed.Ignored) != 1 || observed.Ignored[0] != "member.example" {
		t.Fatalf("unexpected ignored domains after cross-team request: %v", observed.Ignored)
	}
}

func cleanupSandboxDomainPolicy(t *testing.T, c *apitest.Client, path string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, path, nil, nil, http.StatusOK, http.StatusNotFound); err != nil {
			t.Errorf("cleanup %s: %v", path, err)
		}
	})
}
