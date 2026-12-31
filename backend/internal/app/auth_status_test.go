package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

func TestLegacyAuthStatusRoute(t *testing.T) {
	e := echo.New()
	s := &Server{echo: e}
	s.setupAuthRoutes()
	e.Any("/:sessionId/*", func(c echo.Context) error {
		t.Fatal("auth/status reached the session proxy")
		return nil
	})
	check := func(expected string) {
		t.Helper()
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/auth/status", nil))
		require.Equal(t, http.StatusOK, rec.Code)
		require.JSONEq(t, expected, rec.Body.String())
	}
	check(`{"authenticated":false}`)

	user := entities.NewGitHubUser("id1", "alice", "a@example.org",
		entities.NewGitHubUserInfo(42, "alice", "Alice", "a@example.org", "", "", ""))
	user.SetPermissions([]entities.Permission{entities.PermissionSessionRead})
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Set("internal_user", user)
			return next(c)
		}
	})
	permissions, err := json.Marshal(user.Permissions())
	require.NoError(t, err)
	check(`{"authenticated":true,"auth_type":"github","user_id":"id1","role":"user",
		"permissions":` + string(permissions) + `,"github_user":{"id":42,"login":"alice",
		"name":"Alice","email":"a@example.org","organizations":null,"teams":null}}`)
}
