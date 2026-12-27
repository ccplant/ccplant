package serviceauth_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
)

func TestServiceIdentity(t *testing.T) {
	w := serviceauth.NewWorkers("control", "slack")
	for _, tt := range []struct {
		middleware echo.MiddlewareFunc
		token      string
		want       serviceauth.Kind
	}{
		{w.Control, "control", serviceauth.Worker}, {w.Slack, "slack", serviceauth.SlackWorker},
		{w.Control, "slack", 0}, {w.Slack, "control", 0}, {w.Control, "", 0}, {w.Slack, "admin", 0},
		{serviceauth.NewWorkers("same", "same").Control, "same", 0}, {serviceauth.NewWorkers("same", "same").Slack, "same", 0},
		{serviceauth.NewWorkers("", "").Control, "", 0},
	} {
		r := httptest.NewRequest(http.MethodGet, "/internal/worker/stock?service=worker", nil)
		r.Header.Set("X-Service", "worker")
		r.Header.Set("Authorization", "Bearer "+tt.token)
		rec := httptest.NewRecorder()
		_, ok := serviceauth.FromContext(r.Context())
		require.False(t, ok)
		called := false
		var detached context.Context
		require.NoError(t, tt.middleware(func(c echo.Context) error {
			called = true
			ctx := c.Request().Context()
			p, ok := serviceauth.FromContext(ctx)
			require.True(t, ok)
			require.Equal(t, tt.want, p.Kind())
			require.True(t, p.Matches(ctx))
			detached = context.WithoutCancel(ctx)
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			require.False(t, p.Matches(cancelled))
			other := httptest.NewRequest(http.MethodGet, "/", nil)
			other.Header = r.Header.Clone()
			return tt.middleware(func(other echo.Context) error {
				require.False(t, p.Matches(other.Request().Context()))
				return nil
			})(echo.New().NewContext(other, httptest.NewRecorder()))
		})(echo.New().NewContext(r, rec)))
		require.Equal(t, tt.want != 0, called)
		if !called {
			require.Equal(t, 401, rec.Code)
			continue
		}
		_, ok = serviceauth.FromContext(detached)
		require.False(t, ok, "WithoutCancel must not extend the service lifetime")
	}
}

func TestServiceRejectsCancelledAndAmbiguousRequests(t *testing.T) {
	w := serviceauth.NewWorkers("control", "slack")
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Add("Authorization", "Bearer control")
	r.Header.Add("Authorization", "Bearer slack")
	require.False(t, w.AcceptsControl(r))
	r.Header.Set("Authorization", "Bearer control")
	ctx, cancel := context.WithCancel(r.Context())
	cancel()
	require.False(t, w.AcceptsControl(r.WithContext(ctx)))
}
