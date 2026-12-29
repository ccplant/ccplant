package controllers

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	runnercore "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"io"
	"log"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/esmcontrol"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	infraesmcontrol "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/esmcontrol"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/heartbeat"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
)

// SessionRuntimeController exposes a per-session reverse-RPC channel used by a
// Session Pod to communicate directly with the parent proxy.
type SessionRuntimeController struct {
	store   core.Store
	runners runnercore.Store
	routes  repositories.SessionRouteRepository
	status  interface {
		RecordRemoteSessionStatus(context.Context, *repositories.SessionRoute, string) error
	}
}

// Checkpoint asks the connected runtime to persist its workspace and ACP state.
// External session managers call this parent-owned endpoint instead of joining
// the parent's Redis control stream.
func (c *SessionRuntimeController) Checkpoint(ctx echo.Context) error {
	route, status := c.checkpointRoute(ctx)
	if status != http.StatusOK {
		return ctx.NoContent(status)
	}
	grant, ok := c.runtimeGrant(ctx, route, requestCheckpoint)
	if !ok {
		return ctx.NoContent(http.StatusForbidden)
	}

	tunnel := infraesmcontrol.NewTunnel(c.store)
	target := "http://session.local/internal/checkpoint-session-state"
	if snapshotID := ctx.QueryParam("snapshot_id"); snapshotID != "" {
		target += "?snapshot_id=" + url.QueryEscape(snapshotID)
	}
	if ctx.QueryParam("park_herdr") == "true" {
		separator := "?"
		if strings.Contains(target, "?") {
			separator = "&"
		}
		target += separator + "park_herdr=true"
	}
	req, err := http.NewRequestWithContext(ctx.Request().Context(), http.MethodPost, target, nil)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if !grant.current(c, ctx, requestCheckpoint) {
		return ctx.NoContent(http.StatusForbidden)
	}
	resp, err := tunnel.Do(ctx.Request().Context(), route.SessionID, route.SessionID, route.RemoteSessionID, req)
	if err != nil {
		return c.unavailable(ctx, route, "checkpoint tunnel", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if ctx.Request().Header.Get("X-Checkpoint-Token") != "" {
			return ctx.NoContent(http.StatusBadGateway)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return echo.NewHTTPError(resp.StatusCode, string(body))
	}
	return ctx.NoContent(http.StatusNoContent)
}

func NewSessionRuntimeController(store core.Store, routes repositories.SessionRouteRepository, recorders ...interface {
	RecordRemoteSessionStatus(context.Context, *repositories.SessionRoute, string) error
}) *SessionRuntimeController {
	c := &SessionRuntimeController{store: store, routes: routes}
	if len(recorders) > 0 {
		c.status = recorders[0]
	}
	return c
}

func (c *SessionRuntimeController) WithRunnerStore(store runnercore.Store) *SessionRuntimeController {
	c.runners = store
	return c
}

func (c *SessionRuntimeController) UpdateStatus(ctx echo.Context) error {
	route, status := c.authorize(ctx)
	if status != http.StatusOK {
		return ctx.NoContent(status)
	}
	grant, ok := c.runtimeGrant(ctx, route, reportStatus)
	if !ok {
		return ctx.NoContent(http.StatusForbidden)
	}

	var input struct {
		Status         string `json:"status"`
		InitialOutcome string `json:"initial_outcome,omitempty"`
	}
	if err := ctx.Bind(&input); err != nil || input.Status == "" && input.InitialOutcome == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "status is required")
	}
	if input.InitialOutcome != "" && !terminalCompletion(input.InitialOutcome) {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid initial_outcome")
	}
	if _, valid := entities.NormalizeSessionStatus(input.Status); input.InitialOutcome != "" && input.Status != "" && !valid {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid status")
	}
	if c.status == nil {
		return c.unavailable(ctx, route, "record status", errors.New("status recorder is unavailable"))
	}
	if !grant.current(c, ctx, reportStatus) {
		return ctx.NoContent(http.StatusForbidden)
	}
	// Save the turn result before publishing a terminal lifecycle status.
	// A retry can carry just the result if the local runtime is already down.
	if input.InitialOutcome != "" {
		if recorder, ok := c.status.(interface {
			RecordInitialOutcome(context.Context, *repositories.SessionRoute, string) error
		}); ok {
			if err := recorder.RecordInitialOutcome(ctx.Request().Context(), route, input.InitialOutcome); err != nil {
				return c.unavailable(ctx, route, "record initial outcome", err)
			}
			ctx.Response().Header().Set("X-CCPlant-Completion-Ack", input.InitialOutcome)
		}
		if input.Status == "" {
			return ctx.NoContent(http.StatusNoContent)
		}
		if !grant.current(c, ctx, reportStatus) {
			return ctx.NoContent(http.StatusForbidden)
		}
	}
	if err := c.status.RecordRemoteSessionStatus(ctx.Request().Context(), route, input.Status); err != nil {
		return c.unavailable(ctx, route, "record status "+strconv.Quote(input.Status), err)
	}
	return ctx.NoContent(http.StatusNoContent)
}

// AuthorizeSessionRuntimeCredential checks the token and generation bound to a session route.
func AuthorizeSessionRuntimeCredential(ctx echo.Context, routes repositories.SessionRouteRepository) (*repositories.SessionRoute, int) {
	if routes == nil {
		return nil, http.StatusUnauthorized
	}
	if ctx.Param("sessionId") == "" || len(ctx.QueryParams()["generation"]) != 1 || len(ctx.Request().Header.Values("Authorization")) != 1 {
		return nil, http.StatusUnauthorized
	}
	route, err := freshSessionRoute(ctx.Request().Context(), routes, ctx.Param("sessionId"))
	if err != nil || route == nil || route.SessionID != ctx.Param("sessionId") || route.Generation <= 0 || route.DeletionRequestID != "" || route.Transport != repositories.SessionRouteTransportDirectRuntime || route.RuntimeTokenHash == "" {
		return nil, http.StatusUnauthorized
	}
	generation, err := strconv.ParseInt(ctx.QueryParam("generation"), 10, 64)
	if err != nil {
		return nil, http.StatusUnauthorized
	}
	if generation != route.Generation {
		return route, http.StatusConflict
	}
	const prefix = "Bearer "
	header := ctx.Request().Header.Get("Authorization")
	if len(header) <= len(prefix) || header[:len(prefix)] != prefix {
		return nil, http.StatusUnauthorized
	}
	digest := sha256.Sum256([]byte(header[len(prefix):]))
	actual := hex.EncodeToString(digest[:])
	if subtle.ConstantTimeCompare([]byte(actual), []byte(route.RuntimeTokenHash)) != 1 {
		return nil, http.StatusUnauthorized
	}
	return route, http.StatusOK
}

func (c *SessionRuntimeController) authorize(ctx echo.Context) (*repositories.SessionRoute, int) {
	if c == nil || c.store == nil {
		return nil, http.StatusUnauthorized
	}
	route, status := AuthorizeSessionRuntimeCredential(ctx, c.routes)
	if status != http.StatusOK {
		return route, status
	}
	if _, ok := currentRuntimeAssignment(ctx.Request().Context(), c.runners, route, time.Now()); !ok {
		return nil, http.StatusForbidden
	}
	generation := route.Generation
	if c.runners != nil {
		if err := c.runners.MarkStarted(ctx.Request().Context(), route.SessionID, generation); err != nil && !errors.Is(err, runnercore.ErrNotFound) {
			status := http.StatusServiceUnavailable
			if errors.Is(err, runnercore.ErrConflict) {
				status = http.StatusConflict
			}
			logSessionRuntimeFailure(ctx, route, "mark allocation started", status, err)
			return route, status
		}
	}
	return route, http.StatusOK
}

func (c *SessionRuntimeController) WaitRequests(ctx echo.Context) error {
	return observeHeartbeat(ctx, "controllers.SessionRuntimeController.WaitRequests", heartbeat.RuntimePoll, ctx.Param("sessionId"), func(stage *string) error {
		return c.waitRequests(ctx, stage)
	})
}

func (c *SessionRuntimeController) waitRequests(ctx echo.Context, stage *string) error {
	*stage = "authorize_runtime"
	route, status := c.authorize(ctx)
	if status != http.StatusOK {
		return ctx.NoContent(status)
	}
	grant, ok := c.runtimeGrant(ctx, route, readCommands)
	if !ok {
		return ctx.NoContent(http.StatusForbidden)
	}

	*stage = "persist_runtime_liveness"
	if err := c.store.TouchManager(ctx.Request().Context(), route.SessionID, ctx.QueryParam("instance_id")); err != nil {
		return c.unavailableJSON(ctx, route, "touch manager", err)
	}
	*stage = "read_runtime_commands"
	requests, err := c.store.ReadCommands(ctx.Request().Context(), route.SessionID, ctx.QueryParam("after"), parseWait(ctx.QueryParam("wait")), parseControlCount(ctx.QueryParam("count")))
	if err != nil {
		return c.unavailableJSON(ctx, route, "read commands", err)
	}
	if len(requests) == 0 {
		return ctx.NoContent(http.StatusNoContent)
	}
	if !grant.current(c, ctx, readCommands) {
		return ctx.NoContent(http.StatusForbidden)
	}
	cursor := requests[len(requests)-1].StreamID
	outgoing := make([]core.Command, 0, len(requests))
	for _, cmd := range requests {
		if cmd.Path == core.RuntimeLifecyclePath && !c.prepareLifecycle(ctx.Request().Context(), grant, route, &cmd) {
			continue
		}
		outgoing = append(outgoing, cmd)
	}
	if !grant.current(c, ctx, readCommands) {
		return ctx.NoContent(http.StatusForbidden)
	}
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.JSON(http.StatusOK, map[string]interface{}{"requests": outgoing, "next_cursor": cursor})
}

func (c *SessionRuntimeController) AppendFrames(ctx echo.Context) error {
	route, status := c.authorize(ctx)
	if status != http.StatusOK {
		return ctx.NoContent(status)
	}
	grant, ok := c.runtimeGrant(ctx, route, postFrames)
	if !ok {
		return ctx.NoContent(http.StatusForbidden)
	}

	if err := c.store.TouchManager(ctx.Request().Context(), route.SessionID, ctx.QueryParam("instance_id")); err != nil {
		return c.unavailableJSON(ctx, route, "touch manager", err)
	}
	if ctx.Request().Header.Get("Content-Encoding") == "gzip" {
		reader, err := gzip.NewReader(ctx.Request().Body)
		if err != nil {
			return ctx.JSON(http.StatusBadRequest, map[string]string{"error": "invalid gzip request body"})
		}
		defer func() { _ = reader.Close() }()
		ctx.Request().Body = reader
		ctx.Request().Header.Del("Content-Encoding")
	}
	var request struct {
		Frames []core.ResponseFrame `json:"frames"`
	}
	if err := ctx.Bind(&request); err != nil || len(request.Frames) == 0 || len(request.Frames) > 100 {
		return ctx.JSON(http.StatusBadRequest, map[string]string{"error": "frames must contain between 1 and 100 entries"})
	}
	requestID := request.Frames[0].RequestID
	belongs, err := c.store.RequestBelongsToManager(ctx.Request().Context(), requestID, route.SessionID)
	if err != nil {
		return c.unavailableJSON(ctx, route, "check request ownership", err)
	}
	if !belongs {
		return ctx.NoContent(http.StatusForbidden)
	}
	for i := range request.Frames {
		frame := &request.Frames[i]
		if frame.RequestID != requestID || frame.ID == "" {
			return ctx.JSON(http.StatusBadRequest, map[string]string{"error": "all frames must have the same request_id and a non-empty id"})
		}
	}
	if !grant.current(c, ctx, postFrames) {
		return ctx.NoContent(http.StatusForbidden)
	}
	last, err := telemetry.Operation(ctx.Request().Context(), "esmcontrol.Store.AppendFrames", func(operationCtx context.Context) (string, error) {
		return c.store.AppendFrames(operationCtx, requestID, request.Frames)
	}, telemetry.Int64("esm.response.frame_count", int64(len(request.Frames))), telemetry.Int64("esm.response.body.size", responseFrameBytes(request.Frames)))
	if err != nil {
		return c.unavailableJSON(ctx, route, "append frames", err)
	}
	for _, frame := range request.Frames {
		if frame.CommandStreamID != "" {
			if !grant.current(c, ctx, postFrames) {
				return ctx.NoContent(http.StatusForbidden)
			}
			if err := c.store.AckCommand(ctx.Request().Context(), route.SessionID, frame.CommandStreamID); err != nil {
				return c.unavailableJSON(ctx, route, "ack command", err)
			}
		}
	}
	return ctx.JSON(http.StatusAccepted, map[string]string{"accepted_through": last})
}

func responseFrameBytes(frames []core.ResponseFrame) int64 {
	var total int64
	for _, frame := range frames {
		total += int64(len(frame.Body))
	}
	return total
}

// unavailable logs why a runtime request is rejected with 503 before returning
// the error to the Session Pod. The runtime only reports the HTTP status in its
// own logs, so without this the cause of a failed start cannot be recovered.
func (c *SessionRuntimeController) unavailable(ctx echo.Context, route *repositories.SessionRoute, operation string, err error) error {
	logSessionRuntimeFailure(ctx, route, operation, http.StatusServiceUnavailable, err)
	return echo.NewHTTPError(http.StatusServiceUnavailable, err.Error())
}

func (c *SessionRuntimeController) unavailableJSON(ctx echo.Context, route *repositories.SessionRoute, operation string, err error) error {
	logSessionRuntimeFailure(ctx, route, operation, http.StatusServiceUnavailable, err)
	return ctx.JSON(http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
}

func logSessionRuntimeFailure(ctx echo.Context, route *repositories.SessionRoute, operation string, status int, err error) {
	sessionID := ctx.Param("sessionId")
	if route != nil && route.SessionID != "" {
		sessionID = route.SessionID
	}
	log.Printf("[SESSION_RUNTIME] %s %s rejected with HTTP %d for session %s (generation=%s, operation=%s): %v",
		ctx.Request().Method, path.Base(ctx.Request().URL.Path), status, sessionID, ctx.QueryParam("generation"), operation, err)
}

// A Manager can trigger a checkpoint but never read the runtime stream or
// response data. Other runtime handlers do not accept this credential.
func (c *SessionRuntimeController) checkpointRoute(ctx echo.Context) (*repositories.SessionRoute, int) {
	req := ctx.Request()
	values := req.Header.Values("X-Checkpoint-Token")
	if len(values) == 0 {
		return c.authorize(ctx)
	}
	if len(values) != 1 || values[0] == "" || len(req.Header.Values("Authorization")) != 0 || c.routes == nil || c.store == nil || len(ctx.QueryParams()["generation"]) != 1 {
		return nil, http.StatusUnauthorized
	}
	r, err := freshSessionRoute(req.Context(), c.routes, ctx.Param("sessionId"))
	if err != nil || r == nil || ctx.QueryParam("generation") != strconv.FormatInt(r.Generation, 10) {
		return nil, http.StatusUnauthorized
	}
	expected := sessionsettings.CheckpointCredential(r.RuntimeTokenHash, r.ManagerID, r.SessionID, r.Generation)
	if expected == "" || subtle.ConstantTimeCompare([]byte(expected), []byte(values[0])) != 1 {
		return nil, http.StatusUnauthorized
	}
	if _, err := verifyPersistenceAssignment(ctx, c.runners, r, r.ManagerID); err != nil {
		return nil, http.StatusForbidden
	}
	return r, http.StatusOK
}
