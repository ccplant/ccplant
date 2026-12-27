package deliveryauth

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
)

func TestDeliveryGrantRejectsAnotherWorkerAndRequest(t *testing.T) {
	workers := serviceauth.NewWorkers("control", "slack")
	var saved context.Context
	target := Target{ID: "assigned"}
	check := func(context.Context, *entities.Delivery) bool { return true }
	invoke := func(token string, m echo.MiddlewareFunc, fn func(context.Context)) {
		c := echo.New().NewContext(httptest.NewRequest("GET", "/", nil), httptest.NewRecorder())
		c.Request().Header.Set("Authorization", "Bearer "+token)
		require.NoError(t, m(func(c echo.Context) error { fn(c.Request().Context()); return nil })(c))
	}
	invoke("control", workers.Control, func(ctx context.Context) { require.False(t, Allows[Read](Bind[Read](ctx, target, check), target)) })
	invoke("slack", workers.Slack, func(ctx context.Context) {
		bound := Bind[Read](ctx, target, check)
		require.True(t, Allows[Read](bound, target))
		require.False(t, Allows[Trace](bound, target))
		require.False(t, Allows[Read](bound, Target{ID: "other"}))
		invoke("slack", workers.Slack, func(other context.Context) {
			require.False(t, Allows[Read](context.WithValue(other, key{}, bound.Value(key{})), target))
		})
		saved = context.WithoutCancel(bound)
	})
	require.False(t, Allows[Read](saved, target))
}
