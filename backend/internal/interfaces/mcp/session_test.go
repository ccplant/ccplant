package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/labstack/echo/v4"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

func TestMCPSessionRoutes(t *testing.T) {
	const id = "725a13b5-e38d-4626-83c8-9228fee06733"
	e := echo.New()
	seen := make(chan string, 1)
	deny := make(chan bool, 1)
	e.Any("/*", func(c echo.Context) error {
		r := c.Request()
		seen <- r.Method + " " + r.URL.Path
		if <-deny {
			return echo.NewHTTPError(http.StatusForbidden, "private detail")
		}
		return c.JSON(200, map[string]any{"session_id": id, "status": "running", "sessions": []any{}, "messages": []any{}, "private": "hidden"})
	})
	server := NewMCPServer(newEchoResourceRequester(e, nil), nil)
	server.RegisterTools()
	ctx := t.Context()
	a, b := sdk.NewInMemoryTransports()
	ss, err := server.server.Connect(ctx, a, nil)
	require.NoError(t, err)
	defer func() { require.NoError(t, ss.Close()) }()
	client := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, b, nil)
	require.NoError(t, err)
	defer func() { require.NoError(t, cs.Close()) }()
	target := map[string]string{"session_id": id}
	for _, tc := range []struct {
		name, path string
		args       map[string]string
	}{
		{"list_sessions", "GET /search", map[string]string{}},
		{"create_session", "POST /start", map[string]string{}},
		{"get_session_status", "GET /" + id + "/status", target},
		{"get_messages", "GET /" + id + "/messages", target},
		{"send_message", "POST /" + id + "/message", map[string]string{"session_id": id, "message": "test"}},
		{"delete_session", "DELETE /sessions/" + id, target},
	} {
		for _, blocked := range []bool{false, true} {
			deny <- blocked
			result, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: tc.name, Arguments: tc.args})
			require.NoError(t, err)
			require.Len(t, seen, 1)
			require.Equal(t, tc.path, <-seen)
			require.Equal(t, blocked, result.IsError)
			require.NotContains(t, result.Content[0].(*sdk.TextContent).Text, "private")
		}
	}
	for _, bad := range []string{"", id + "/../admin", id + "?x", id + "%2Fstatus", "{" + id + "}"} {
		require.False(t, validSessionID(bad))
	}
}

type mcpAuth struct {
	services.AuthService
	switched bool
	calls    atomic.Int32
}

func (a *mcpAuth) ValidateAPIKey(context.Context, string) (*entities.User, error) {
	id := entities.UserID("fixture")
	if a.calls.Add(1) > 1 && a.switched {
		id = "other"
	}
	user := entities.NewUser(id, entities.UserTypeRegular, string(id))
	user.SetPermissions([]entities.Permission{entities.PermissionSessionStatus})
	user.MarkNamedAPIToken()
	return user, nil
}

func TestMCPCallerBinding(t *testing.T) {
	for _, switched := range []bool{false, true} {
		e := echo.New()
		svc := &mcpAuth{switched: switched}
		e.Use(auth.AuthMiddleware(&config.Config{}, svc))
		require.NoError(t, newMCPHandler(e).RegisterRoutes(e))
		var reached atomic.Bool
		e.Any("/:sessionId/*", func(c echo.Context) error {
			if c.Request().Header.Get("X-API-Key") != "" {
				return echo.ErrForbidden
			}
			reached.Store(true)
			return c.JSON(200, map[string]string{"status": "running"})
		})
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_session_status","arguments":{"session_id":"725a13b5-e38d-4626-83c8-9228fee06733"}}}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("X-API-Key", "fixture")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, int32(2), svc.calls.Load())
		require.Equal(t, !switched, reached.Load())
		if switched {
			require.Contains(t, rec.Body.String(), "session operation failed")
		} else {
			require.Contains(t, rec.Body.String(), `"status":"running"`)
		}
	}
}
