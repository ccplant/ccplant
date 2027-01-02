package services

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

func TestGitHubMiddlewareRejectsProviderCredentialsWithoutLookup(t *testing.T) {
	var calls atomic.Int32
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"login":"alice","id":1}`))
	}))
	defer github.Close()
	cfg := &config.Config{}
	cfg.Auth.GitHub = &config.GitHubAuthConfig{Enabled: true, BaseURL: github.URL, TokenHeader: "X-GitHub-Token", UserMapping: config.GitHubUserMapping{AllowUsersWithoutTeam: true}}
	svc := NewSimpleAuthService()
	svc.SetGitHubAuthConfig(cfg.Auth.GitHub)
	e := echo.New()
	e.GET("/user/info", func(c echo.Context) error { return c.String(200, "protected") }, auth.AuthMiddleware(cfg, svc))
	const sealed = "ccp-gh-v1.Z2l0aHVi.cHJvdmlkZXItdG9rZW4.HxNbdSvQp1N-mJTIYn_sB_VlisPuLZKWbM4w3pGP3ss"
	for _, tc := range []struct{ header, value string }{
		{"Authorization", "Bearer gho_old"}, {"Authorization", "Bearer " + sealed}, {"Authorization", "Bearer ghp_personal"}, {"X-API-Key", "github_pat_test"}, {"X-GitHub-Token", "Bearer custom-token"},
	} {
		req := httptest.NewRequest("GET", "/user/info", nil)
		req.Header.Set(tc.header, tc.value)
		response := httptest.NewRecorder()
		e.ServeHTTP(response, req)
		require.Equal(t, http.StatusUnauthorized, response.Code)
		require.NotContains(t, response.Body.String(), "protected")
	}
	require.Zero(t, calls.Load())
}
