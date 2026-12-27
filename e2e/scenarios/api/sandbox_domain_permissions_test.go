//go:build e2e

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"slices"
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

	var revoked *apitest.Client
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
			if tc.write == http.StatusOK {
				revoked = restricted
			}
			request(t, restricted, http.MethodGet, path+"/domains", nil, nil, tc.read)
			request(t, restricted, http.MethodPut, path+"/domains/ignored", map[string][]string{
				"ignored": {"ignored.example"},
			}, nil, tc.write)
			if tc.name == "legacy names" {
				request(t, restricted, http.MethodPost, "/resources/transfer", map[string]any{
					"resource_type": "sandbox_policy", "resource_id": policy.ID, "dry_run": true,
				}, nil, http.StatusForbidden)
				request(t, restricted, http.MethodDelete, path, nil, nil, http.StatusForbidden)
			}
			request(t, owner, http.MethodDelete, tokenPath, nil, nil, http.StatusOK, http.StatusNoContent)
			request(t, restricted, http.MethodGet, path+"/domains", nil, nil, http.StatusUnauthorized)
		})
	}
	if revoked == nil {
		t.Fatal("missing revoked writer")
	}
	// Both writes must be accepted in some serial order. A revoked writer
	// cannot replace either result, even when racing a valid request.
	writes := [][]string{{"a.example", "b.example"}, {"c.example", "d.example"}}
	start := make(chan struct{})
	done := make(chan error, len(writes)+1)
	for _, ignored := range writes {
		go func() {
			<-start
			done <- owner.Do(t.Context(), http.MethodPut, path+"/domains/ignored", map[string][]string{"ignored": ignored}, nil, http.StatusOK)
		}()
	}
	go func() {
		<-start
		done <- revoked.Do(t.Context(), http.MethodPut, path+"/domains/ignored", map[string][]string{"ignored": {"revoked.example"}}, nil, http.StatusUnauthorized)
	}()
	close(start)
	for range len(writes) + 1 {
		if err := <-done; err != nil {
			t.Errorf("concurrent ignored replacement: %v", err)
		}
	}
	var published struct {
		Ignored []string `json:"ignored"`
	}
	request(t, owner, http.MethodGet, path+"/domains", nil, &published, http.StatusOK)
	if !slices.Equal(published.Ignored, writes[0]) && !slices.Equal(published.Ignored, writes[1]) {
		t.Fatal("published ignored list is not a complete authorized replacement")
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
			"permissions": []string{"sandbox_domain:read_policy", "sandbox_domain:replace_ignored", "sandbox_policy:read", "sandbox_policy:update"},
			"expires_at":  time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
		}, &token, http.StatusCreated)
		if token.Token.ID == "" || token.PlaintextToken == "" {
			t.Fatal("team token is missing")
		}
		cleanupAuthorizationResource(t, owner, "/api-tokens/"+url.PathEscape(token.Token.ID))
		member := owner.WithBearer(token.PlaintextToken)
		request(t, member, http.MethodGet, path, nil, nil, tc.read)
		request(t, member, http.MethodPut, path, map[string]string{"description": "team"}, nil, tc.read)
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

func TestSandboxDomainPolicyTransferAndDelete(t *testing.T) {
	owner := client(t)
	var team struct {
		ID string `json:"team_id"`
	}
	request(t, owner, http.MethodPost, "/teams", map[string]string{"name": apitest.UniqueName()}, &team, http.StatusCreated)
	if team.ID == "" {
		t.Fatal("team ID is missing")
	}
	cleanupAuthorizationResource(t, owner, "/teams/"+url.PathEscape(team.ID))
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

	var token tokenStateCreateResponse
	request(t, owner, http.MethodPost, "/api-tokens", map[string]any{
		"name": apitest.UniqueName(), "scope": "team", "team_id": team.ID,
		"permissions": []string{"sandbox_domain:read_policy"},
		"expires_at":  time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
	}, &token, http.StatusCreated)
	if token.Token.ID == "" || token.PlaintextToken == "" {
		t.Fatal("team token is missing")
	}
	cleanupAuthorizationResource(t, owner, "/api-tokens/"+url.PathEscape(token.Token.ID))
	member := owner.WithBearer(token.PlaintextToken)
	request(t, member, http.MethodGet, path+"/domains", nil, nil, http.StatusNotFound)
	request(t, owner, http.MethodPut, path+"/domains/ignored", map[string][]string{
		"ignored": {"keep.example"},
	}, nil, http.StatusOK)

	move := map[string]any{
		"resource_type": "sandbox_policy", "resource_id": policy.ID, "target_scope": "team", "target_team_id": team.ID, "dry_run": true,
	}
	request(t, owner, http.MethodPost, "/resources/transfer", move, nil, http.StatusOK)
	request(t, member, http.MethodGet, path+"/domains", nil, nil, http.StatusNotFound)
	move["dry_run"] = false
	request(t, owner, http.MethodPost, "/resources/transfer", move, nil, http.StatusOK)
	var observed struct {
		Ignored []string `json:"ignored"`
	}
	request(t, member, http.MethodGet, path+"/domains", nil, &observed, http.StatusOK)
	if len(observed.Ignored) != 1 || observed.Ignored[0] != "keep.example" {
		t.Fatalf("transfer changed the published domain record: %v", observed.Ignored)
	}
	var transferToken tokenStateCreateResponse
	request(t, owner, http.MethodPost, "/api-tokens", map[string]any{
		"name": apitest.UniqueName(), "scope": "personal",
		"permissions": []string{"sandbox_policy:transfer"},
		"expires_at":  time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
	}, &transferToken, http.StatusCreated)
	if transferToken.Token.ID == "" || transferToken.PlaintextToken == "" {
		t.Fatal("policy transfer token is missing")
	}
	cleanupAuthorizationResource(t, owner, "/api-tokens/"+url.PathEscape(transferToken.Token.ID))
	request(t, owner.WithBearer(transferToken.PlaintextToken), http.MethodPost, "/resources/transfer", map[string]any{
		"resource_type": "sandbox_policy", "resource_id": policy.ID, "target_scope": "user", "dry_run": true,
	}, nil, http.StatusForbidden)

	request(t, owner, http.MethodDelete, path, nil, nil, http.StatusOK)
	request(t, member, http.MethodGet, path+"/domains", nil, nil, http.StatusNotFound)
}

func TestSandboxPolicyPermissions(t *testing.T) {
	owner := client(t)
	issue := func(perms ...string) (*apitest.Client, string) {
		t.Helper()
		var issued tokenStateCreateResponse
		request(t, owner, http.MethodPost, "/api-tokens", map[string]any{"name": apitest.UniqueName(), "scope": "personal", "permissions": perms, "expires_at": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339)}, &issued, http.StatusCreated)
		if issued.Token.ID == "" || issued.PlaintextToken == "" {
			t.Fatal("missing token")
		}
		path := "/api-tokens/" + url.PathEscape(issued.Token.ID)
		cleanupAuthorizationResource(t, owner, path)
		return owner.WithBearer(issued.PlaintextToken), path
	}
	const base = "/sandbox-policies"
	legacy, _ := issue("session:read", "session:create")
	input := map[string]string{"name": apitest.UniqueName(), "scope": "user"}
	request(t, legacy, http.MethodPost, base, input, nil, http.StatusForbidden)
	creator, _ := issue("sandbox_policy:create")
	var policy struct{ ID string }
	request(t, creator, http.MethodPost, base, input, &policy, http.StatusCreated)
	if policy.ID == "" {
		t.Fatal("missing policy")
	}
	path := base + "/" + url.PathEscape(policy.ID)
	cleanupSandboxDomainPolicy(t, owner, path)
	for _, c := range []*apitest.Client{legacy, creator} {
		request(t, c, http.MethodGet, base, nil, nil, http.StatusForbidden)
		request(t, c, http.MethodGet, path, nil, nil, http.StatusForbidden)
		request(t, c, http.MethodPut, path, input, nil, http.StatusForbidden)
		request(t, c, http.MethodDelete, path, nil, nil, http.StatusForbidden)
	}
	reader, readerPath := issue("sandbox_policy:read")
	request(t, reader, http.MethodGet, path, nil, nil, http.StatusOK)
	request(t, reader, http.MethodGet, path+"/domains", nil, nil, http.StatusForbidden)
	request(t, reader, http.MethodGet, base, nil, nil, http.StatusForbidden)
	lister, _ := issue("sandbox_policy:list")
	var result struct {
		Policies []struct{ ID string } `json:"sandbox_policies"`
	}
	request(t, lister, http.MethodGet, base+"?scope=user", nil, &result, http.StatusOK)
	found := false
	for _, p := range result.Policies {
		if p.ID == policy.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("personal policy missing")
	}
	writer, _ := issue("sandbox_policy:update")
	request(t, writer, http.MethodPut, path, map[string]string{"name": apitest.UniqueName()}, nil, http.StatusOK)
	request(t, owner, http.MethodDelete, readerPath, nil, nil, http.StatusNoContent)
	request(t, reader, http.MethodGet, path, nil, nil, http.StatusUnauthorized)
	profile := map[string]any{"name": apitest.UniqueName(), "scope": "user", "config": map[string]any{"sandbox_policy_id": policy.ID}}
	profileOnly, _ := issue("session_profile:create", "session:create")
	request(t, profileOnly, http.MethodPost, "/session-profiles", profile, nil, http.StatusForbidden)
	assign, _ := issue("session_profile:create", "sandbox_policy:assign")
	var created struct{ ID string }
	request(t, assign, http.MethodPost, "/session-profiles", profile, &created, http.StatusCreated)
	if created.ID == "" {
		t.Fatal("missing profile")
	}
	cleanupAuthorizationResource(t, owner, "/session-profiles/"+url.PathEscape(created.ID))
}
