package controllers

import (
	"context"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/sessionttl"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

// Copy identity fields, never retain mutable route/session pointers as proof.
type ttlTarget struct {
	runtimeHash                                                                             string
	id, runtime, owner, scope, team, manager, allocation, pool, transport, status, deletion string
	generation                                                                              int64
	started, localStarted                                                                   time.Time
	routed, local                                                                           bool
}

func (t ttlTarget) valid() bool {
	validID := func(id string) bool { return id != "" && strings.TrimSpace(id) == id && id != "anonymous" }
	return validID(t.id) && validID(t.owner) && (t.scope == string(entities.ScopeUser) && t.team == "" || t.scope == string(entities.ScopeTeam) && validID(t.team))
}

func (wc *WorkerControlController) ttlTarget(ctx context.Context, id string) (ttlTarget, *repositories.SessionRoute, bool) {
	t := ttlTarget{id: id, runtime: id}
	var r *repositories.SessionRoute
	if wc.routes != nil {
		var err error
		r, err = freshSessionRoute(ctx, wc.routes, id)
		if err != nil {
			return t, nil, false
		}
		if r != nil {
			snapshot := *r
			if r.Revision != nil {
				rev := *r.Revision
				snapshot.Revision = &rev
			}
			r = &snapshot
			if r.SessionID != id {
				return t, nil, false
			}
			t.routed = true
			t.runtimeHash = r.RuntimeTokenHash
			t.owner, t.scope, t.team = r.UserID, r.Scope, r.TeamID
			t.manager, t.allocation, t.pool, t.transport = r.ManagerID, r.AllocationID, r.Pool, r.Transport
			t.generation, t.started, t.status, t.deletion = r.Generation, r.StartedAt, r.Status, r.DeletionRequestID
			if r.RemoteSessionID != "" || r.ManagerID != "" {
				t.runtime = r.RemoteSessionID
			}
			if t.manager != "" {
				return t, r, t.valid() && wc.manager.GetSession(id) == nil
			}
		}
	}
	s := wc.manager.GetSession(t.runtime)
	if s != nil {
		if s.ID() != t.runtime || t.routed && (t.owner != s.UserID() || t.scope != string(s.Scope()) || t.team != s.TeamID()) {
			return t, r, false
		}
		t.local = true
		t.localStarted = s.StartedAt()
		t.owner, t.scope, t.team = s.UserID(), string(s.Scope()), s.TeamID()
		if t.status == "" {
			t.status = s.Status()
		}
	}
	return t, r, !t.routed && !t.local || t.valid()
}

type ttlDeleteGrant struct {
	workerSessionGrant
	target      ttlTarget
	reservation sessionttl.Deletion
	controller  *WorkerControlController
}

func (g ttlDeleteGrant) current(c echo.Context) bool {
	ctx := c.Request().Context()
	if !g.matches(c, "DeleteSession") || g.id != g.target.id || g.id != g.reservation.SessionID || g.controller == nil {
		return false
	}
	t, _, ok := g.controller.ttlTarget(ctx, g.id)
	return ok && t == g.target && ctx.Err() == nil && g.controller.sessionTTLDeletes.Current(ctx, g.reservation, time.Now())
}

// A TTL request handed to the remote deletion path must still be targeting
// the same route at the actual side effect. Other callers use their own grants.
func ttlRouteCurrent(c echo.Context, r *repositories.SessionRoute) bool {
	g, ttl := c.Get(workerAuthorizedDeleteContextKey).(ttlDeleteGrant)
	if !ttl {
		return true
	}
	t := g.target
	return r != nil && t.routed && t.manager != "" && t.id == r.SessionID && t.owner == r.UserID && t.scope == r.Scope && t.team == r.TeamID && t.runtime == r.RemoteSessionID && t.manager == r.ManagerID && t.generation == r.Generation && t.allocation == r.AllocationID && t.runtimeHash == r.RuntimeTokenHash && t.transport == r.Transport && t.started.Equal(r.StartedAt) && g.current(c)
}
