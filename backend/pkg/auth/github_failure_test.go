package auth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

func TestGitHubAuthFailures(t *testing.T) {
	for _, tc := range []struct {
		name          string
		code, want    int
		header, value string
	}{
		{"expired", 401, 401, "", ""},
		{"forbidden", 403, 403, "X-RateLimit-Remaining", "10"},
		{"primary", 403, 429, "X-RateLimit-Remaining", "0"},
		{"secondary", 403, 429, "Retry-After", "45"},
		{"limited", 429, 429, "", ""},
		{"outage", 500, 503, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/login/oauth/access_token" {
					_, _ = fmt.Fprint(w, `{"access_token":"sensitive"}`)
					return
				}
				if tc.header != "" {
					w.Header().Set(tc.header, tc.value)
				}
				w.Header().Set("X-RateLimit-Reset", fmt.Sprint(time.Now().Add(2*time.Minute).Unix()))
				w.WriteHeader(tc.code)
				_, _ = fmt.Fprint(w, `{"message":"sensitive"}`)
			}))
			defer server.Close()
			provider := NewGitHubAuthProvider(&config.GitHubAuthConfig{BaseURL: server.URL})
			oauth := NewGitHubOAuthProvider(&config.GitHubOAuthConfig{BaseURL: server.URL}, provider)
			_, state, err := oauth.GenerateAuthURL("http://localhost/callback")
			require.NoError(t, err)
			user, err := oauth.ExchangeCode(t.Context(), "code", state)
			require.Nil(t, user)
			var failure *githubFailure
			require.ErrorAs(t, err, &failure)
			require.Equal(t, tc.want, failure.status)
			require.NotContains(t, err.Error(), "sensitive")
			c := echo.New().NewContext(httptest.NewRequest("GET", "/", nil), httptest.NewRecorder())
			rejection := GitHubHTTPError(c, err)
			if tc.want == 401 {
				require.Nil(t, rejection)
				return
			}
			require.Equal(t, tc.want, rejection.Code)
			require.Equal(t, tc.want != 403, c.Response().Header().Get("Retry-After") != "")
			if tc.name == "primary" {
				require.Greater(t, time.Until(failure.retryAt), time.Minute)
			}
		})
	}
	require.Equal(t, 504, GitHubUnavailable(context.DeadlineExceeded).(*githubFailure).status)
}

func TestGitHubBackoffRecovery(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
			return
		}
		_, _ = fmt.Fprint(w, `{"login":"alice","id":1}`)
	}))
	defer server.Close()
	p := NewGitHubAuthProvider(&config.GitHubAuthConfig{BaseURL: server.URL, UserMapping: config.GitHubUserMapping{AllowUsersWithoutTeam: true}})
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			user, err := p.Authenticate(t.Context(), "token")
			if user != nil || err == nil {
				t.Error("unexpected access")
			}
		})
	}
	wg.Wait()
	require.EqualValues(t, 1, calls.Load())
	user, err := p.Authenticate(t.Context(), "other")
	require.NoError(t, err)
	require.Equal(t, "alice", user.UserID)
	time.Sleep(time.Second)
	user, err = p.Authenticate(t.Context(), "token")
	require.NoError(t, err)
	require.Equal(t, "alice", user.UserID)
	require.EqualValues(t, 3, calls.Load())
}
