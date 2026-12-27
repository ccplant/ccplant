package controllers

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestSessionGrantBinding(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/session-1/status", nil)
	c := echo.New().NewContext(req, httptest.NewRecorder())
	c.SetParamNames("sessionId")
	c.SetParamValues("session-1")
	op := entities.PermissionSessionStatus
	target := sessionTarget{"session-1", "owner", "team", "a"}
	_, ok := grantSession(c, op, target)
	require.False(t, ok)
	authenticateShareTest(t, c, entities.NewServiceAccountUser("reader", "a", []entities.Permission{op}))
	g, ok := grantSession(c, op, target)
	require.True(t, ok)
	require.False(t, g.matches(c, entities.PermissionSessionTerminate, target))
	other := target
	other.team = "b"
	require.False(t, g.matches(c, op, other))
	_, ok = grantSession(c, op, other)
	require.False(t, ok)
	c.SetParamValues("z")
	require.False(t, g.matches(c, op, target))
	c.SetParamValues("session-1")
	req = c.Request()
	c.SetRequest(req.Clone(req.Context()))
	require.False(t, g.matches(c, op, target))
	c.SetRequest(req.WithContext(authzscope.WithoutPrincipal(req.Context())))
	_, ok = grantSession(c, op, target)
	require.False(t, ok)
	require.ErrorIs(t, (&ACPController{}).HandleTrustedSessionSSE(c), echo.ErrForbidden)
}
