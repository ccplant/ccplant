package services

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

func TestGitHubMiddlewareRejectsFailedLookups(t *testing.T) {
	for _, tc := range []struct {
		name           string
		upstream, want int
		team           bool
	}{
		{"expired", 401, 401, false},
		{"denied", 403, 403, false},
		{"limited", 429, 429, false},
		{"outage", 502, 503, false},
		{"team limited", 429, 429, true},
		{"team revoked", 404, 403, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.team && r.URL.Path == "/user" {
					_, _ = w.Write([]byte(`{"login":"alice","id":1}`))
					return
				}
				w.WriteHeader(tc.upstream)
			}))
			defer github.Close()
			cfg := &config.Config{}
			cfg.Auth.GitHub = &config.GitHubAuthConfig{Enabled: true, BaseURL: github.URL, TokenHeader: "Authorization", UserMapping: config.GitHubUserMapping{
				TeamRoleMapping: map[string]config.TeamRoleRule{"org/team": {Role: "user"}},
			}}
			service := NewSimpleAuthService()
			service.SetGitHubAuthConfig(cfg.Auth.GitHub)
			e := echo.New()
			e.GET("/user/info", func(c echo.Context) error { return c.String(200, "protected") }, auth.AuthMiddleware(cfg, service))
			req := httptest.NewRequest("GET", "/user/info", nil)
			req.Header.Set("Authorization", "Bearer user_invalid")
			response := httptest.NewRecorder()
			e.ServeHTTP(response, req)
			require.Equal(t, tc.want, response.Code, response.Body.String())
			require.NotContains(t, response.Body.String(), "protected")
			require.Equal(t, tc.want == 429 || tc.want == 503, response.Header().Get("Retry-After") != "")
		})
	}
}
