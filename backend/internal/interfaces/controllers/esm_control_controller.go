package controllers

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/esmcontrol"
	sessionrunner "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
)

type ESMControlController struct {
	store       core.Store
	provisioner *ProvisionerController
	managers    sessionrunner.Store
}

func NewESMControlController(store core.Store, provisioner *ProvisionerController, managerStores ...sessionrunner.Store) *ESMControlController {
	controller := &ESMControlController{store: store, provisioner: provisioner}
	if len(managerStores) > 0 {
		controller.managers = managerStores[0]
	}
	return controller
}

func (c *ESMControlController) authorize(ctx echo.Context) (string, bool) {
	if c == nil {
		return "", false
	}
	req := ctx.Request()
	pathID := ctx.Param("managerId")
	if len(req.Header.Values("Authorization")) > 1 || len(req.Header.Values("X-Session-Manager-Token")) > 1 || req.Context().Err() != nil {
		return "", false
	}
	token := req.Header.Get("X-Session-Manager-Token")
	if token == "" {
		token = bearerToken(req)
	}
	if token == "" {
		return "", false
	}
	known := map[string]bool{}
	found := ""
	if c.managers != nil {
		managers, err := c.managers.ListManagers(req.Context())
		if err != nil {
			return "", false
		}
		for _, m := range managers {
			if m == nil || m.ID == "" {
				continue
			}
			known[m.ID] = true
			if verifySessionRunnerToken(m.ConnectionTokenHash, token) {
				if !m.Enabled || found != "" {
					return "", false
				}
				found = m.ID
			}
		}
	}
	if found != "" {
		return found, pathID == "" || pathID == found
	}
	if c.provisioner == nil {
		return "", false
	}
	id, _, ok := c.provisioner.authorizedExternalManager(ctx)
	return id, ok && id != "" && !known[id] && (pathID == "" || id == pathID)
}

type esmGrant struct {
	request         *http.Request
	manager, method string
}

func (c *ESMControlController) issue(ctx echo.Context, method string) (esmGrant, bool) {
	id, ok := c.authorize(ctx)
	return esmGrant{ctx.Request(), id, method}, ok && ctx.Request().Method == method
}
func (g esmGrant) valid(c *ESMControlController, ctx echo.Context, method string) bool {
	current, ok := c.issue(ctx, method)
	return ok && current == g
}

// Direct runtime and ESM share the queue implementation. Never forward
// session commands, even when a queue key collides with a manager ID.
func managementCommand(cmd core.Command, id string) bool {
	if id == "" || cmd.ManagerID != id || cmd.ID == "" || cmd.RemoteSessionID != "" {
		return false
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
	grant, ok := c.issue(ctx, http.MethodGet)
	managerID := grant.manager
	if !ok {
		return ctx.NoContent(http.StatusUnauthorized)
	}
	commands, err := c.store.ReadCommands(ctx.Request().Context(), managerID, ctx.QueryParam("after"), parseWait(ctx.QueryParam("wait")), parseControlCount(ctx.QueryParam("count")))
	if err != nil {
		return ctx.JSON(http.StatusServiceUnavailable, map[string]string{"error": "manager control unavailable"})
	}
	if !grant.valid(c, ctx, http.MethodGet) {
		return ctx.NoContent(http.StatusUnauthorized)
	}
	for _, cmd := range commands {
		if !managementCommand(cmd, managerID) {
			return ctx.NoContent(http.StatusForbidden)
		}
	}
	if len(commands) == 0 {
		return ctx.NoContent(http.StatusNoContent)
	}
	return ctx.JSON(http.StatusOK, map[string]interface{}{"commands": commands, "next_cursor": commands[len(commands)-1].StreamID})
}

func (c *ESMControlController) AppendFrames(ctx echo.Context) error {
	grant, ok := c.issue(ctx, http.MethodPost)
	managerID := grant.manager
	if !ok {
		return ctx.NoContent(http.StatusUnauthorized)
	}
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
		checked[stream] = true
	}
	if !grant.valid(c, ctx, http.MethodPost) {
		return ctx.NoContent(http.StatusUnauthorized)
	}
	last, err := telemetry.Operation(ctx.Request().Context(), "esmcontrol.Store.AppendFrames", func(operationCtx context.Context) (string, error) {
		return c.store.AppendFrames(operationCtx, requestID, request.Frames)
	}, telemetry.Int64("esm.response.frame_count", int64(len(request.Frames))), telemetry.Int64("esm.response.body.size", responseFrameBytes(request.Frames)))
	if err != nil {
		return ctx.JSON(http.StatusServiceUnavailable, map[string]string{"error": "manager control unavailable"})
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
