package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp/jsonrpc"
)

type ForkLoader func(ctx context.Context, sessionID, historyFile string) (*Bridge, error)

type forkRoutes struct {
	dir     string
	load    ForkLoader
	verbose bool
	mu      sync.Mutex
	servers map[string]*Server
}

func (s *Server) EnableForks(dir string, load ForkLoader) {
	routes := &forkRoutes{dir: dir, load: load, verbose: s.verbose, servers: make(map[string]*Server)}
	s.forks = routes
	s.echo.Use(routes.route)
}

func (f *forkRoutes) route(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		id := c.QueryParam("acpFork")
		if id == "" {
			return next(c)
		}
		path := c.Request().URL.Path
		if path != "/rpc" && path != "/session" && path != "/messages" && path != "/sse" && path != "/events" {
			return echo.NewHTTPError(http.StatusNotFound)
		}
		parsed, err := uuid.Parse(id)
		if err != nil || parsed.String() != id {
			return echo.NewHTTPError(http.StatusNotFound)
		}
		child, err := f.open(c.Request().Context(), id)
		if errors.Is(err, os.ErrNotExist) {
			return echo.NewHTTPError(http.StatusNotFound, "ACP fork not found")
		}
		if err != nil {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "ACP fork could not be restored")
		}
		child.echo.ServeHTTP(c.Response(), c.Request())
		return nil
	}
}

func (f *forkRoutes) open(ctx context.Context, id string) (*Server, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if server := f.servers[id]; server != nil {
		select {
		case <-server.bridge.runDone:
			delete(f.servers, id)
		default:
			return server, nil
		}
	}
	sessionID, err := os.ReadFile(filepath.Join(f.dir, id+".id"))
	if err != nil {
		return nil, err
	}
	return f.attach(ctx, id, string(sessionID))
}

func (f *forkRoutes) attach(ctx context.Context, id, sessionID string) (*Server, error) {
	child, err := f.load(ctx, sessionID, filepath.Join(f.dir, id+".jsonl"))
	if err != nil {
		return nil, err
	}
	server := NewServer(child, f.verbose)
	server.forks = f
	f.servers[id] = server
	return server, nil
}

func (f *forkRoutes) create(sessionID string) (string, error) {
	id := uuid.NewString()
	if err := WriteSessionFile(filepath.Join(f.dir, id+".id"), []byte(sessionID)); err != nil {
		return "", err
	}
	return id, nil
}

func (s *Server) handleFork(c echo.Context, env rpcEnvelope) error {
	b := s.bridge
	var params struct {
		SessionID string `json:"sessionId"`
		CursorID  string `json:"cursorId"`
	}
	if env.ID == nil || json.Unmarshal(env.Params, &params) != nil || params.SessionID != b.SessionID() || params.CursorID == "" {
		return c.JSON(http.StatusBadRequest, rpcErrorResp(env.ID, -32602, "invalid cursor fork params"))
	}
	if !b.operationMu.TryLock() {
		return c.JSON(http.StatusConflict, rpcErrorResp(env.ID, -32000, "session operation in progress"))
	}
	defer b.operationMu.Unlock()
	if b.rewindUncertain {
		return c.JSON(http.StatusConflict, rpcErrorResp(env.ID, -32000, "session rewind outcome is unknown"))
	}
	if b.acp != nil {
		b.drainUpdates()
	}
	if s.forks == nil || b.acp == nil || !slices.Contains(b.Cursors(), Cursor{ID: params.CursorID, Fork: true}) {
		return c.JSON(http.StatusBadRequest, rpcErrorResp(env.ID, -32602, "cursor cannot be forked"))
	}
	if b.Status() != "stable" && b.Status() != "error" {
		return c.JSON(http.StatusConflict, rpcErrorResp(env.ID, -32000, "wait for the current turn to finish before forking"))
	}
	id, err := b.acp.ForkSession(c.Request().Context(), params.CursorID)
	if err != nil {
		var rpcErr *jsonrpc.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == -32602 {
			b.revokeCursor(params.CursorID)
			return c.JSON(http.StatusBadRequest, rpcErrorResp(env.ID, -32602, "adapter rejected this cursor"))
		}
		return c.JSON(http.StatusBadGateway, rpcErrorResp(env.ID, -32000, "adapter could not fork the session"))
	}
	forkID, err := s.forks.create(id)
	if err != nil {
		return fmt.Errorf("open forked ACP session: %w", err)
	}
	return c.JSON(http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": env.ID, "result": map[string]string{"sessionId": id, "forkId": forkID}})
}
