package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

type staticGitHubConnectionCredentialResolver struct {
	credential *auth.GitHubConnectionCredential
}

type staticGitHubMembershipResolver struct{}

func (staticGitHubMembershipResolver) ResolveTeamMemberships(context.Context, string) ([]auth.GitHubTeamMembership, bool, error) {
	return nil, false, nil
}

func (staticGitHubMembershipResolver) ResolveApplicationUserForExternalIdentity(context.Context, string, int64) (string, string, error) {
	return "user-1", "principal-1", nil
}

func (r staticGitHubConnectionCredentialResolver) ResolveGitHubConnectionCredential(context.Context, string) (*auth.GitHubConnectionCredential, error) {
	return r.credential, nil
}

func TestGitHubConnectionAuthenticationCoalescesConcurrentRequests(t *testing.T) {
	var userRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user" {
			http.NotFound(w, r)
			return
		}
		userRequests.Add(1)
		time.Sleep(50 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"login":"octocat","id":1,"name":"Octo Cat"}`))
	}))
	defer server.Close()

	svc := NewSimpleAuthService()
	svc.SetGitHubAuthConfig(&config.GitHubAuthConfig{
		Enabled:     true,
		UserMapping: config.GitHubUserMapping{AllowUsersWithoutTeam: true},
	})
	svc.SetGitHubConnectionCredentialResolver(staticGitHubConnectionCredentialResolver{
		credential: &auth.GitHubConnectionCredential{ConnectionID: "github-main", APIURL: server.URL, AccessToken: "token"},
	})
	svc.SetGitHubMembershipResolver(staticGitHubMembershipResolver{})
	credential, err := auth.SealGitHubConnectionCredential("github-main", "token", "secret")
	require.NoError(t, err)

	const requestCount = 8
	errs := make(chan error, requestCount)
	var wg sync.WaitGroup
	for range requestCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, authErr := svc.AuthenticateUser(context.Background(), &services.Credentials{
				Type: services.CredentialTypeToken, Token: credential,
			})
			errs <- authErr
		}()
	}
	wg.Wait()
	close(errs)
	for authErr := range errs {
		require.NoError(t, authErr)
	}
	require.Equal(t, int32(1), userRequests.Load())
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
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"login":"octocat","id":1}`))
	}))
	defer server.Close()

	for _, tc := range []struct {
		name     string
		existing bool
	}{{"new user", false}, {"existing user", true}} {
		t.Run(tc.name, func(t *testing.T) {
			svc := NewSimpleAuthService()
			svc.SetGitHubAuthConfig(&config.GitHubAuthConfig{
				BaseURL: server.URL, Enabled: true, UserMapping: config.GitHubUserMapping{AllowUsersWithoutTeam: true},
			})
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
					user, err := svc.AuthenticateUser(ctx, &services.Credentials{Type: services.CredentialTypeToken, Token: "token"})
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
			require.NotNil(t, stored)
			require.NotContains(t, stored.Permissions(), entities.PermissionAdmin)
			require.False(t, stored.IsMemberOfTeam("old-team"))
			if tc.existing {
				require.Nil(t, stored.GitHubInfo())
			} else {
				require.True(t, stored.IsMemberOfTeam("fresh-team"))
				require.Empty(t, stored.GitHubInfo().Teams())
			}
		})
	}
}
