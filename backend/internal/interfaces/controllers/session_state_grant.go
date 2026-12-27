package controllers

import (
	"context"
	"github.com/labstack/echo/v4"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"net/http"
	"strings"
	"time"
)

type stateOperation uint8

const (
	stateSave stateOperation = iota + 1
	stateLoad
	stateBegin
	statePart
	stateComplete
	stateAbort
	stateDownload
	stateSuspend
	stateTerminate
)

type sessionStateGrant struct {
	request                                              *http.Request
	op                                                   stateOperation
	runtime, session, allocation, snapshot, upload, part string
	generation                                           int64
}

func (pc *ProvisionerController) WithSessionAssignments(store core.Store, templates repositories.SessionContextTemplateRepository) *ProvisionerController {
	pc.runners = store
	pc.templates = templates
	return pc
}
func (pc *ProvisionerController) stateGrant(c echo.Context, op stateOperation) (sessionStateGrant, bool) {
	r := c.Request()
	id := c.Param("sessionId")
	var none sessionStateGrant
	if id == "" || r.Context().Err() != nil || len(r.Header.Values("Authorization")) != 1 || len(c.QueryParams()["snapshot_id"]) > 1 || !pc.authorizedSession(c, id) {
		return none, false
	}
	g := sessionStateGrant{request: r, op: op, runtime: id, session: id, snapshot: strings.TrimSpace(c.QueryParam("snapshot_id")), upload: c.Param("uploadId"), part: c.Param("partNumber")}
	if reader, ok := pc.manager.(sessionSettingsReader); ok {
		settings, err := reader.CurrentSessionSettings(r.Context(), id)
		if err != nil || settings == nil {
			return none, false
		}
		if parent := settings.ParentRuntime; parent != nil && parent.Enabled {
			if parent.SessionID == "" {
				return none, false
			}
			g.session = parent.SessionID
			g.generation = parent.Generation
		}
		if g.snapshot != "" && validTemplateSnapshotID(g.snapshot) && op != stateSave && settings.Session.ResumeFrom != g.snapshot {
			return none, false
		}
	} else if g.snapshot != "" && op != stateSave {
		return none, false
	}
	if pc.sessionRouteRepo != nil {
		routes, err := pc.sessionRouteRepo.List(r.Context(), "")
		if err != nil {
			return none, false
		}
		matched := false
		for _, route := range routes {
			if route == nil || route.RemoteSessionID != id && route.SessionID != id {
				continue
			}
			if matched || route.SessionID == "" || route.RemoteSessionID != "" && route.RemoteSessionID != id || g.session != id && route.SessionID != g.session || g.generation != 0 && route.Generation != g.generation {
				return none, false
			}
			matched = true
			current, err := freshSessionRoute(r.Context(), pc.sessionRouteRepo, route.SessionID)
			if err != nil || current == nil || current.SessionID != route.SessionID || current.RemoteSessionID != route.RemoteSessionID || current.Generation != route.Generation {
				return none, false
			}
			assignment, ok := currentRuntimeAssignment(r.Context(), pc.runners, current, time.Now())
			if !ok {
				return none, false
			}
			g.session = route.SessionID
			g.generation = route.Generation
			g.allocation = assignment
		}
		if !matched && g.session != id {
			return none, false
		}
	}
	if g.snapshot != "" && validTemplateSnapshotID(g.snapshot) {
		switch op {
		case stateSave:
			if pc.templateSnapshots == nil && !pc.canSaveSnapshot(r.Context(), g) {
				return none, false
			}
		case stateLoad, stateDownload:
			if op == stateDownload && pc.templateSnapshots != nil {
				return none, false
			}
		default:
			return none, false
		}
	}
	return g, true
}
func (pc *ProvisionerController) canSaveSnapshot(ctx context.Context, g sessionStateGrant) bool {
	if pc.templates == nil {
		return false
	}
	t, err := pc.templates.Get(ctx, g.snapshot)
	return err == nil && t != nil && t.ID == g.snapshot && t.SnapshotID == g.snapshot && t.SourceSessionID == g.session && t.Status == entities.SessionContextTemplatePreparing
}
func (g sessionStateGrant) current(pc *ProvisionerController, c echo.Context, op stateOperation) bool {
	if g.request == nil || g.request != c.Request() || g.op != op {
		return false
	}
	fresh, ok := pc.stateGrant(c, op)
	return ok && fresh == g
}
