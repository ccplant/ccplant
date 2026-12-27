package mcp

import (
	"context"
	"log"
	"log/slog"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/takutakahashi/agentapi-proxy/internal/app"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

type callerKey struct{}

// The application registers authentication before custom handlers. Require the
// inner API request to authenticate as the original caller and keep credentials
// out of the runtime proxy after authentication.
func bindCaller(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		id, bound := c.Request().Context().Value(callerKey{}).(string)
		if !bound {
			return next(c)
		}
		actor, ok := auth.AuthenticatedPrincipalFromContext(c.Request().Context())
		user := auth.GetUserFromContext(c)
		if !ok || user == nil || id == "" || actor.StorageIdentity().ActorID != id || string(user.ID()) != id {
			return echo.ErrUnauthorized
		}
		if c.Path() == "/:sessionId/*" {
			c.Request().Header = http.Header{"Accept": {"application/json"}, "Content-Type": {"application/json"}}
		}
		return next(c)
	}
}

type MCPHandler struct{ httpHandler http.Handler }

func NewMCPHandler(server *app.Server) *MCPHandler {
	return newMCPHandler(server.GetEcho())
}
func newMCPHandler(e *echo.Echo) *MCPHandler {
	httpOpts := &mcp.StreamableHTTPOptions{
		Stateless: true,
		Logger:    slog.Default(),
	}

	httpHandler := mcp.NewStreamableHTTPHandler(func(req *http.Request) *mcp.Server {
		opts := &mcp.ServerOptions{
			Logger: slog.Default(),
			Capabilities: &mcp.ServerCapabilities{
				Tools: &mcp.ToolCapabilities{},
			},
		}

		requester := newEchoResourceRequester(e, req.Header)
		requester.caller, _ = req.Context().Value(callerKey{}).(string)
		mcpServer := NewMCPServer(requester, opts)
		// Register all tools
		mcpServer.RegisterTools()

		return mcpServer.GetServer()
	}, httpOpts)

	return &MCPHandler{httpHandler: httpHandler}
}

// GetName returns the name of this handler for logging
func (h *MCPHandler) GetName() string {
	return "MCPHandler"
}

// RegisterRoutes registers the /mcp endpoint with Echo
func (h *MCPHandler) RegisterRoutes(e *echo.Echo) error {
	// Each tool re-enters the API for its own operation and scope check.
	e.Use(bindCaller)
	e.Any("/mcp", func(c echo.Context) error {
		actor, ok := auth.AuthenticatedPrincipalFromContext(c.Request().Context())
		user := auth.GetUserFromContext(c)
		if !ok || user == nil || user.ID() == "" || actor.StorageIdentity().ActorID != string(user.ID()) {
			return echo.ErrUnauthorized
		}
		ctx := context.WithValue(c.Request().Context(), callerKey{}, string(user.ID()))
		h.httpHandler.ServeHTTP(c.Response(), c.Request().WithContext(ctx))
		return nil
	})
	log.Printf("[MCP] Registered /mcp endpoint successfully with authentication")
	return nil
}
