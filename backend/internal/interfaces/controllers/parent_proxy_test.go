package controllers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/hmacutil"
)

func TestParentProxyScope(t *testing.T) {
	cfg := &config.Config{}
	cfg.SessionManager.HMACSecret = "test-parent"
	for _, tc := range []struct {
		method, path, team string
		op                 entities.Permission
	}{
		{http.MethodDelete, "/sessions/one", "", entities.PermissionSessionTerminate},
		{http.MethodPost, "/sessions/one/resume", "team", entities.PermissionSessionResume},
		{http.MethodGet, "/settings/alice", "", ""},
		{http.MethodGet, "/schedules", "team", ""},
		{http.MethodPost, "/webhooks", "team", ""},
		{http.MethodPost, "/start", "", ""},
		{http.MethodGet, "/sessions/one", "", ""},
		{http.MethodDelete, "/sessions/one?force=1", "", ""},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			e := echo.New()
			r := httptest.NewRequest(tc.method, tc.path, nil)
			ts := hmacutil.NowTimestamp()
			r.Header.Set("X-Forwarded-User", "alice")
			if tc.team != "" {
				r.Header.Set("X-Forwarded-Team", tc.team)
			}
			r.Header.Set(hmacutil.TimestampHeader, ts)
			r.Header.Set("X-Hub-Signature-256", hmacutil.Sign([]byte(cfg.SessionManager.HMACSecret), hmacutil.BuildMessage(tc.method, r.URL.RequestURI(), ts, nil)))
			c := e.NewContext(r, httptest.NewRecorder())
			c.SetParamNames("sessionId")
			c.SetParamValues("one")
			var retained context.Context
			err := auth.AuthMiddleware(cfg, nil)(func(c echo.Context) error {
				retained = c.Request().Context()
				service, ok := serviceauth.FromContext(retained)
				require.True(t, ok)
				require.Equal(t, serviceauth.ParentProxy, service.Kind())
				principal, ok := auth.AuthenticatedPrincipalFromContext(retained)
				require.True(t, ok)
				for _, p := range []entities.Permission{"settings:read", "schedule:create", "webhook:create", "session:create", "session:read", "session_profile:update", "slackbot:create", "session:start"} {
					require.False(t, principal.HasPermission(p), p)
					require.False(t, auth.GetUserFromContext(c).HasPermission(p), p)
				}
				scope := "user"
				if tc.team != "" {
					scope = "team"
				}
				require.True(t, sessionAllowed(c, tc.op, "one", "alice", scope, tc.team))
				require.False(t, sessionAllowed(c, tc.op, "two", "alice", scope, tc.team))
				require.False(t, sessionAllowed(c, tc.op, "one", "bob", "user", ""))
				require.False(t, sessionAllowed(c, tc.op, "one", "alice", "team", "other"))
				require.False(t, sessionAllowed(c, entities.PermissionSessionStart, "one", "alice", scope, tc.team))
				if tc.team != "" {
					require.False(t, sessionAllowed(c, tc.op, "one", "alice", "user", ""))
				}
				return nil
			})(c)
			if tc.op == "" {
				require.ErrorIs(t, err, echo.ErrForbidden)
				require.Nil(t, retained)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, retained)
			_, live := auth.AuthenticatedPrincipalFromContext(context.WithoutCancel(retained))
			require.False(t, live)
			_, ok := serviceauth.FromContext(context.WithoutCancel(retained))
			require.False(t, ok)
		})
	}
}
