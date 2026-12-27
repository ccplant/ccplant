package settingsaccess

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
)

func TestSettingsWorkerBoundary(t *testing.T) {
	workers := serviceauth.NewWorkers("control", "slack")
	for _, tc := range []struct {
		name       string
		middleware echo.MiddlewareFunc
		allowed    bool
	}{
		{"control", workers.Control, false}, {"slack", workers.Slack, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var after context.Context
			c := echo.New().NewContext(httptest.NewRequest("GET", "/", nil), httptest.NewRecorder())
			c.Request().Header.Set("Authorization", "Bearer "+tc.name)
			require.NoError(t, tc.middleware(func(c echo.Context) error {
				ctx := c.Request().Context()
				require.Equal(t, tc.allowed, Allows(Slack(ctx, "alice"), "alice"))
				require.Equal(t, tc.allowed, List(ChallengeIndex(ctx)))
				require.Equal(t, tc.allowed, List(HomeIndex(ctx)))
				require.False(t, List(ManagerIndex(ctx)))
				require.False(t, Allows(Secret(ctx, "base"), "base"))
				after = Base(ctx)
				require.True(t, Allows(after, "base"))
				return nil
			})(c))
			require.NotNil(t, after)
			require.False(t, Allows(context.WithoutCancel(after), "base"))
		})
	}
}
