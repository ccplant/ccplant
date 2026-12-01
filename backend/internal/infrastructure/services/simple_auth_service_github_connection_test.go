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
