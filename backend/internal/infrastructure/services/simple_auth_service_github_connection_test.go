package services

import (
	"context"
	"net/http"
	"net/http/httptest"

	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

func TestGitHubCredentialsDoNotAuthenticateAPIRequests(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer server.Close()
	svc := NewSimpleAuthService()
	svc.SetGitHubAuthConfig(&config.GitHubAuthConfig{Enabled: true, BaseURL: server.URL})
	const sealed = "ccp-gh-v1.Z2l0aHVi.cHJvdmlkZXItdG9rZW4.HxNbdSvQp1N-mJTIYn_sB_VlisPuLZKWbM4w3pGP3ss"
	for _, token := range []string{"provider-token", sealed} {
		_, err := svc.AuthenticateUser(t.Context(), &services.Credentials{Type: services.CredentialTypeToken, Token: token})
		require.Error(t, err)
	}
	require.Zero(t, calls.Load())
}

// Hold one database lookup open while a second request authenticates the
// same identity against a different membership snapshot.
type blockingGitHubTeamRepository struct {
	*memoryTeamConfigRepository
	entered chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (r *blockingGitHubTeamRepository) ListRelevant(ctx context.Context, _ []entities.GitHubTeamMembership, id string) ([]*entities.TeamConfig, error) {
	name := "fresh-team"
	if r.calls.Add(1) == 1 {
		close(r.entered)
		select {
		case <-r.release:
			name = "old-team"
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	team := entities.NewTeamConfig(name, nil, nil)
	team.SetOwnerIDs([]string{id})
	return []*entities.TeamConfig{team}, nil
}

func TestGitHubAuthenticationDoesNotSerializeMembershipLookups(t *testing.T) {
	for _, tc := range []struct {
		name     string
		existing bool
	}{{"new user", false}, {"existing user", true}} {
		t.Run(tc.name, func(t *testing.T) {
			svc := NewSimpleAuthService()
			if tc.existing {
				svc.AddUser(entities.NewUser("octocat", entities.UserTypeRegular, "octocat"))
			}
			repo := &blockingGitHubTeamRepository{entered: make(chan struct{}), release: make(chan struct{})}
			svc.SetTeamMembershipResolver(repo, nil)

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			type result struct {
				user *entities.User
				err  error
			}
			start := func() <-chan result {
				done := make(chan result, 1)
				go func() {
					user, err := svc.GitHubSessionUser(ctx, &auth.UserContext{UserID: "octocat", GitHubUser: &auth.GitHubUserInfo{Login: "octocat", ID: 1}})
					done <- result{user, err}
				}()
				return done
			}
			slow := start()
			select {
			case <-repo.entered:
			case <-ctx.Done():
				t.Fatal("first request did not reach membership lookup")
			}
			select {
			case fast := <-start():
				require.NoError(t, fast.err)
				require.True(t, fast.user.IsMemberOfTeam("fresh-team"))
				require.False(t, fast.user.IsMemberOfTeam("old-team"))
				// Mutations performed downstream must stay request-local.
				fast.user.AddPermission(entities.PermissionAdmin)
				fast.user.SetGitHubInfo(fast.user.GitHubInfo(), []entities.GitHubTeamMembership{{Organization: "another", TeamSlug: "team"}})
			case <-ctx.Done():
				t.Fatal("second authentication waited on the first membership lookup")
			}
			close(repo.release)
			first := <-slow
			require.NoError(t, first.err)
			require.True(t, first.user.IsMemberOfTeam("old-team"))
			require.False(t, first.user.IsMemberOfTeam("fresh-team"))
			require.Equal(t, int32(2), repo.calls.Load())

			stored := svc.users["octocat"]
			if tc.existing {
				require.NotNil(t, stored)
				require.Nil(t, stored.GitHubInfo())
				require.NotContains(t, stored.Permissions(), entities.PermissionAdmin)
			} else {
				require.Nil(t, stored)
			}
		})
	}
}
