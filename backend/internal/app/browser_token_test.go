package app

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestBrowserTokenLifecycle(t *testing.T) {
	s, github := setupTestServerWithOAuth(t)
	defer github.Close()
	call := func(method, path, header, value string, want int) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		if header != "" {
			req.Header.Set(header, value)
		}
		rec := httptest.NewRecorder()
		s.echo.ServeHTTP(rec, req)
		require.Equal(t, want, rec.Code, path)
		return rec
	}
	login := func(code string) OAuthSessionResponse {
		_, state, err := s.oauthProvider.GenerateAuthURL("http://localhost:3000/callback")
		require.NoError(t, err)
		rec := call("GET", "/oauth/callback?code="+code+"&state="+url.QueryEscape(state), "", "", 200)
		var resp OAuthSessionResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Equal(t, "testuser", resp.User.UserID)
		require.False(t, resp.LegacyGitHubToken)
		require.NotContains(t, rec.Body.String(), "gho_")
		item, err := s.persistenceClient.CoreV1().Secrets(s.namespace).Get(t.Context(), browserSecretName(resp.SessionID), metav1.GetOptions{})
		require.NoError(t, err)
		require.NotContains(t, string(item.Data["record.json"]), resp.AccessToken)
		require.NotContains(t, string(item.Data["record.json"]), "gho_")
		return resp
	}
	first := login("first")
	second := login("renew")
	require.NotEqual(t, first.AccessToken, second.AccessToken)
	github.Close()
	for _, raw := range []string{"gho_test_token", "ccp-gh-v1.invalid", first.SessionID} {
		call("GET", "/user/info", "Authorization", "Bearer "+raw, 401)
	}
	call("GET", "/user/info", "Authorization", "Bearer "+first.AccessToken, 200)
	s.echo.GET("/test-login", func(c echo.Context) error {
		cred, ok := auth.GetCredentialContext(c)
		require.True(t, ok)
		token, err := cred.ResolveGitHubToken(c.Request().Context())
		require.NoError(t, err)
		require.Equal(t, "gho_replaced", token)
		return c.NoContent(204)
	})
	call("GET", "/test-login", "X-API-Key", first.AccessToken, 204)
	call("POST", "/oauth/logout", "X-Session-ID", first.SessionID, 200)
	call("GET", "/user/info", "X-API-Key", first.AccessToken, 401)
	call("GET", "/user/info", "X-API-Key", second.AccessToken, 200)
	s.deleteExpiredBrowserSessions(time.Now().Add(25 * time.Hour))
	call("GET", "/user/info", "X-API-Key", second.AccessToken, 401)
}

func TestLegacyGitHubLoginOptIn(t *testing.T) {
	s, github := setupTestServerWithOAuthMode(t, true)
	defer github.Close()
	_, state, err := s.oauthProvider.GenerateAuthURL("http://localhost:3000/callback")
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	s.echo.ServeHTTP(rec, httptest.NewRequest("GET", "/oauth/callback?code=test&state="+url.QueryEscape(state), nil))
	require.Equal(t, 200, rec.Code)
	var resp OAuthSessionResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.True(t, resp.LegacyGitHubToken)
	require.Equal(t, "gho_test_token", resp.AccessToken)
	// The provider mock accepts any token. Only legacy provider formats may reach it.
	for token, status := range map[string]int{resp.AccessToken: 200, "ghp_example": 200, "ccp-gh-v1.invalid": 401, "ccp-session-v1.invalid": 401, "invalid-api-key": 401} {
		req := httptest.NewRequest("GET", "/user/info", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		out := httptest.NewRecorder()
		s.echo.ServeHTTP(out, req)
		require.Equal(t, status, out.Code)
	}
}
