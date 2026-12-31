package controllers

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/esmcontrol"
	sessionrunner "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	repositories "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
)

type ESMControlController struct {
	sessions    *SessionController
	store       core.Store
	provisioner *ProvisionerController
	managers    sessionrunner.Store
	routes      repositories.SessionRouteRepository
}

func NewESMControlController(store core.Store, provisioner *ProvisionerController, managerStores ...sessionrunner.Store) *ESMControlController {
	controller := &ESMControlController{store: store, provisioner: provisioner}
	if len(managerStores) > 0 {
		controller.managers = managerStores[0]
	}
	return controller
}

func (c *ESMControlController) authorize(ctx echo.Context) (string, error) {
	if c == nil {
		return "", echo.ErrUnauthorized
	}
	req := ctx.Request()
	pathID := ctx.Param("managerId")
	if len(req.Header.Values("Authorization")) > 1 || len(req.Header.Values("X-Session-Manager-Token")) > 1 {
		return "", echo.ErrUnauthorized
	}
	if err := req.Context().Err(); err != nil {
		return "", echo.NewHTTPError(http.StatusServiceUnavailable).SetInternal(err)
	}
	token := req.Header.Get("X-Session-Manager-Token")
	if token == "" {
		token = bearerToken(req)
	}
	if token == "" {
		return "", echo.ErrUnauthorized
	}
	known := map[string]bool{}
	found := ""
	if c.managers != nil {
		managers, err := c.managers.ListManagers(req.Context())
		if err != nil {
			return "", echo.NewHTTPError(http.StatusServiceUnavailable).SetInternal(err)
		}
		for _, m := range managers {
			if m == nil || m.ID == "" {
				continue
			}
			known[m.ID] = true
			if verifySessionRunnerToken(m.ConnectionTokenHash, token) {
				if !m.Enabled || found != "" {
					return "", echo.ErrUnauthorized
				}
				found = m.ID
			}
		}
	}
	if found != "" {
		if pathID != "" && pathID != found {
			return "", echo.ErrUnauthorized
		}
		return found, nil
	}
	if c.provisioner == nil {
		return "", echo.ErrUnauthorized
	}
	id, _, ok := c.provisioner.authorizedExternalManager(ctx)
	if !ok || id == "" || known[id] || (pathID != "" && id != pathID) {
		return "", echo.ErrUnauthorized
	}
	return id, nil
}

type esmGrant struct {
	request         *http.Request
	manager, method string
}

func (c *ESMControlController) issue(ctx echo.Context, method string) (esmGrant, error) {
	if ctx.Request().Method != method {
		return esmGrant{}, echo.ErrUnauthorized
	}
	id, err := c.authorize(ctx)
	if err != nil {
		return esmGrant{}, err
	}
	return esmGrant{ctx.Request(), id, method}, nil
}

func (g esmGrant) validate(c *ESMControlController, ctx echo.Context, method string) error {
	current, err := c.issue(ctx, method)
	if err != nil {
		return err
	}
	if current != g {
		return echo.ErrUnauthorized
	}
	return nil
}

func (c *ESMControlController) SetSessionController(sessions *SessionController) {
	c.sessions = sessions
}

func (c *ESMControlController) SetRoutes(routes repositories.SessionRouteRepository) {
	c.routes = routes
}

var workloadSegment = regexp.MustCompile("^[a-zA-Z0-9_-][a-zA-Z0-9_.-]*$")

// The manager may retire an assigned workload but cannot read its session.
// Check the live assignment when issuing the command, before the runner disappears.
func (c *ESMControlController) assignedWorkload(ctx context.Context, cmd core.Command) (bool, error) {
	if c.routes == nil || c.managers == nil || cmd.CreatedAt.IsZero() || !time.Now().Before(cmd.Deadline) {
		return false, nil
	}
	get := c.routes.Get
	if fresh, ok := c.routes.(interface {
		GetFresh(context.Context, string) (*repositories.SessionRoute, error)
	}); ok {
		get = fresh.GetFresh
	}
	r, err := get(ctx, cmd.SessionID)
	if err != nil {
		return false, err
	}
	if r == nil || r.Transport != repositories.SessionRouteTransportDirectRuntime ||
		r.SessionID != cmd.SessionID || r.ManagerID != cmd.ManagerID || r.RemoteSessionID != cmd.RemoteSessionID ||
		r.Generation <= 0 || r.Pool == "" || r.RuntimeTokenHash == "" || (r.DeletionRequestID != "" && r.DeletionRequestID != cmd.ID) {
		return false, nil
	}
	a, err := c.managers.GetAllocation(ctx, r.SessionID)
	if err != nil && !errors.Is(err, sessionrunner.ErrNotFound) {
		return false, err
	}
	if err != nil || a == nil || a.SessionID != r.SessionID || a.ManagerID != r.ManagerID || a.RunnerID != r.RemoteSessionID ||
		a.Generation != r.Generation || a.Pool != r.Pool || a.RuntimeTokenHash != r.RuntimeTokenHash || a.CreatedAt.After(cmd.CreatedAt) {
		return false, nil
	}
	runner, err := c.managers.GetRunner(ctx, a.RunnerID)
	if err != nil && !errors.Is(err, sessionrunner.ErrNotFound) {
		return false, err
	}
	return err == nil && runner != nil && runner.ID == a.RunnerID && runner.ManagerID == r.ManagerID && runner.Pool == r.Pool && !runner.CreatedAt.After(cmd.CreatedAt), nil
}

func managementCommand(cmd core.Command, id string) bool {
	if id == "" || cmd.ManagerID != id || cmd.ID == "" {
		return false
	}
	if cmd.RemoteSessionID != "" {
		return cmd.SessionID != "" && cmd.SessionID != id && cmd.CancelRequestID == "" && cmd.Method == http.MethodDelete &&
			workloadSegment.MatchString(cmd.RemoteSessionID) && cmd.Path == "/api/v1/sessions/"+cmd.RemoteSessionID && cmd.RawQuery == "" && len(cmd.Body) == 0
	}
	if cmd.CancelRequestID != "" {
		return cmd.Method == "" && cmd.Path == "" && len(cmd.Body) == 0
	}
	const device = "/api/v1/codex-device-auth"
	if cmd.SessionID != "" {
		return !strings.ContainsAny(cmd.SessionID, "/\\") && ((cmd.Method == http.MethodPost && cmd.Path == device) || (cmd.Method == http.MethodDelete && cmd.Path == device+"/"+cmd.SessionID))
	}
	const base = "/internal/esm-management/"
	switch cmd.Method {
	case http.MethodGet:
		return cmd.Path == base+"status" || cmd.Path == base+"logs"
	case http.MethodPost:
		return cmd.Path == base+"restart" || cmd.Path == base+"upgrade" || cmd.Path == base+"workload-identity/authorize"
	case http.MethodDelete:
		runner, ok := strings.CutPrefix(cmd.Path, base+"runners/")
		return ok && runner != "" && runner != "." && runner != ".." && !strings.ContainsAny(runner, "/\\")
	}
	return false
}

func (c *ESMControlController) WaitCommands(ctx echo.Context) error {
	grant, err := c.issue(ctx, http.MethodGet)
	if err != nil {
		return err
	}
	managerID := grant.manager
	commands, err := c.store.ReadCommands(ctx.Request().Context(), managerID, ctx.QueryParam("after"), parseWait(ctx.QueryParam("wait")), parseControlCount(ctx.QueryParam("count")))
	if err != nil {
		return ctx.JSON(http.StatusServiceUnavailable, map[string]string{"error": "manager control unavailable"})
	}
	if err := grant.validate(c, ctx, http.MethodGet); err != nil {
		return err
	}
	if len(commands) == 0 {
		return ctx.NoContent(http.StatusNoContent)
	}
	// Advance across rejected entries too. Retrying the same batch would starve
	// every subsequent status request. Never ACK past outstanding valid commands.
	allowed := make([]core.Command, 0, len(commands))
	cursor := commands[len(commands)-1].StreamID
	for i, cmd := range commands {
		if !managementCommand(cmd, managerID) {
			continue
		}
		if cmd.RemoteSessionID != "" {
			assigned, lookupErr := c.assignedWorkload(ctx.Request().Context(), cmd)
			if lookupErr != nil {
				// Preserve the failed entry for retry, without replaying a successful prefix.
				if i == 0 {
					return ctx.NoContent(http.StatusServiceUnavailable)
				}
				cursor = commands[i-1].StreamID
				break
			}
			if !assigned {
				// Release the pending deletion so a caller can retry against the current route.
				c.rejectWorkloadDelete(ctx.Request().Context(), cmd)
				continue
			}
			// The local worker signs the request itself.
			cmd.Headers = nil
			cmd.SessionID = ""
		}
		allowed = append(allowed, cmd)
	}
	if err := grant.validate(c, ctx, http.MethodGet); err != nil {
		return err
	}
	return ctx.JSON(http.StatusOK, map[string]interface{}{"commands": allowed, "next_cursor": cursor})
}

func (c *ESMControlController) AppendFrames(ctx echo.Context) error {
	grant, err := c.issue(ctx, http.MethodPost)
	if err != nil {
		return err
	}
	managerID := grant.manager
	var request struct {
		Frames []core.ResponseFrame `json:"frames"`
	}
	if err := ctx.Bind(&request); err != nil || len(request.Frames) == 0 || len(request.Frames) > 100 {
		return ctx.JSON(http.StatusBadRequest, map[string]string{"error": "frames must contain between 1 and 100 entries"})
	}
	requestID := request.Frames[0].RequestID
	belongs, err := c.store.RequestBelongsToManager(ctx.Request().Context(), requestID, managerID)
	if err != nil {
		return ctx.JSON(http.StatusServiceUnavailable, map[string]string{"error": "manager control unavailable"})
	}
	if !belongs {
		return ctx.NoContent(http.StatusForbidden)
	}
	for i := range request.Frames {
		if request.Frames[i].RequestID != requestID {
			return ctx.JSON(http.StatusBadRequest, map[string]string{"error": "all frames must have the same request_id"})
		}
		if request.Frames[i].ID == "" {
			return ctx.JSON(http.StatusBadRequest, map[string]string{"error": "frame id is required"})
		}
		if request.Frames[i].CreatedAt.IsZero() {
			request.Frames[i].CreatedAt = time.Now().UTC()
		}
	}
	lookup, ok := c.store.(interface {
		CommandAt(context.Context, string, string) (core.Command, error)
	})
	var deletion *core.Command
	checked := map[string]bool{}
	for _, frame := range request.Frames {
		stream := frame.CommandStreamID
		if stream == "" || checked[stream] {
			continue
		}
		if !ok {
			return ctx.NoContent(http.StatusForbidden)
		}
		cmd, e := lookup.CommandAt(ctx.Request().Context(), managerID, stream)
		if e != nil || cmd.ID != requestID || !managementCommand(cmd, managerID) {
			return ctx.NoContent(http.StatusForbidden)
		}
		if cmd.RemoteSessionID != "" {
			deletion = &cmd
		}
		checked[stream] = true
	}
	if err := grant.validate(c, ctx, http.MethodPost); err != nil {
		return err
	}
	last, err := telemetry.Operation(ctx.Request().Context(), "esmcontrol.Store.AppendFrames", func(operationCtx context.Context) (string, error) {
		return c.store.AppendFrames(operationCtx, requestID, request.Frames)
	}, telemetry.Int64("esm.response.frame_count", int64(len(request.Frames))), telemetry.Int64("esm.response.body.size", responseFrameBytes(request.Frames)))
	if err != nil {
		return ctx.JSON(http.StatusServiceUnavailable, map[string]string{"error": "manager control unavailable"})
	}
	// The manager may finish after the original DELETE returned 202.
	// Use the authenticated command and durable result, never a client-supplied session ID.
	if deletion != nil && c.sessions != nil && c.routes != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx.Request().Context()), 20*time.Second)
		defer cancel()
		route, err := freshSessionRoute(cleanup, c.routes, deletion.SessionID)
		if err == nil && route != nil && route.Transport == repositories.SessionRouteTransportDirectRuntime &&
			route.SessionID == deletion.SessionID && route.ManagerID == managerID &&
			route.RemoteSessionID == deletion.RemoteSessionID && route.DeletionRequestID == requestID {
			c.sessions.reconcileQueuedDeletion(cleanup, route)
		}
	}
	for _, frame := range request.Frames {
		if frame.CommandStreamID != "" {
			if err := c.store.AckCommand(ctx.Request().Context(), managerID, frame.CommandStreamID); err != nil {
				return ctx.JSON(http.StatusServiceUnavailable, map[string]string{"error": "manager control unavailable"})
			}
		}
	}
	return ctx.JSON(http.StatusAccepted, map[string]string{"accepted_through": last})
}

// Rejections never acknowledge a stream offset or reveal a session to a worker.
// A failed response write must not block unrelated management commands.
func (c *ESMControlController) rejectWorkloadDelete(ctx context.Context, cmd core.Command) {
	owned, err := c.store.RequestBelongsToManager(ctx, cmd.ID, cmd.ManagerID)
	if err != nil || !owned {
		return
	}
	_, _ = c.store.AppendFrames(ctx, cmd.ID, []core.ResponseFrame{{ID: "rejected-" + cmd.ID, RequestID: cmd.ID, Status: http.StatusForbidden, Done: true, CreatedAt: time.Now().UTC()}})
}
