package schedule

import (
	"context"
	"net/http"
	"reflect"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

type createOp struct{}
type listOp struct{}
type readOp struct{}
type updateOp struct{}
type deleteOp struct{}
type triggerOp struct{}
type historyOp struct{}
type operation interface {
	createOp | listOp | readOp | updateOp | deleteOp | triggerOp | historyOp
}
type grant[Op operation] struct {
	op                        Op
	actor                     auth.AuthenticatedPrincipal
	request                   *http.Request
	id, owner, team, revision string
	scope                     entities.ResourceScope
	version                   uint64
}

func validOwner(s *Schedule) bool {
	if s == nil || s.ID == "" || s.UserID == "" || s.UserID == "anonymous" {
		return false
	}
	switch s.GetScope() {
	case entities.ScopeUser:
		return s.TeamID == ""
	case entities.ScopeTeam:
		return s.TeamID != ""
	}
	return false
}
func actorAllows(a auth.AuthenticatedPrincipal, s *Schedule) bool {
	if !validOwner(s) {
		return false
	}
	p := a.StorageIdentity()
	if team, only := a.AuditTeam(); only {
		return s.GetScope() == entities.ScopeTeam && team == s.TeamID
	}
	target := authzscope.ResourceScope(string(s.GetScope()), s.UserID, s.TeamID)
	if s.GetScope() == entities.ScopeTeam {
		return p.Admin || authzscope.AllowsTeamMembership(s.TeamID, p.TeamIDs)
	}
	return authzscope.Allows(target, authzscope.UserScope(p.UserID))
}
func permit[Op operation](c echo.Context, s *Schedule) (grant[Op], bool) {
	var g grant[Op]
	req := c.Request()
	ctx := req.Context()
	actor, ok := auth.AuthenticatedPrincipalFromContext(ctx)
	_, service := serviceauth.FromContext(ctx)
	if !ok || service || ctx.Err() != nil {
		return g, false
	}
	var permission entities.Permission
	switch any(g.op).(type) {
	case createOp:
		permission = entities.PermissionScheduleCreate
		if s != nil && s.GetScope() == entities.ScopeTeam {
			permission = entities.PermissionScheduleTeamCreate
		}
	case listOp:
		permission = entities.PermissionScheduleList
	case readOp:
		permission = entities.PermissionScheduleRead
	case updateOp:
		permission = entities.PermissionScheduleUpdate
	case deleteOp:
		permission = entities.PermissionScheduleDelete
	case triggerOp:
		permission = entities.PermissionScheduleTrigger
	case historyOp:
		permission = entities.PermissionScheduleHistory
	}
	if !actor.HasPermission(permission) {
		return g, false
	}
	g.actor, g.request = actor, req
	if permission == entities.PermissionScheduleList {
		return g, true
	}
	if !actorAllows(actor, s) {
		return g, false
	}
	if permission == entities.PermissionScheduleCreate || permission == entities.PermissionScheduleTeamCreate {
		if actor.StorageIdentity().ActorID != s.UserID {
			return g, false
		}
	} else if permission != entities.PermissionScheduleHistory && s.ID != c.Param("id") {
		return g, false
	}
	g.id, g.owner, g.team, g.scope, g.revision, g.version = s.ID, s.UserID, s.TeamID, s.GetScope(), s.resourceVersion, s.ConfigVersion
	return g, true
}
func (g grant[Op]) matches(c echo.Context, s *Schedule) bool {
	current, ok := permit[Op](c, s)
	return ok && current.request == g.request && current.actor == g.actor && current.id == g.id && current.owner == g.owner && current.team == g.team && current.scope == g.scope && current.revision == g.revision && current.version == g.version
}
func getGranted[Op interface {
	readOp | updateOp | deleteOp | triggerOp
}](h *Handlers, c echo.Context) (*Schedule, grant[Op], error) {
	id := c.Param("id")
	var zero grant[Op]
	if id == "" {
		return nil, zero, echo.ErrBadRequest
	}
	s, err := h.manager.Get(c.Request().Context(), id)
	if err != nil {
		if _, ok := err.(ErrScheduleNotFound); ok {
			return nil, zero, echo.ErrNotFound
		}
		return nil, zero, echo.ErrInternalServerError
	}
	g, ok := permit[Op](c, s)
	if !ok {
		return nil, zero, echo.ErrForbidden
	}
	return s, g, nil
}
func (h *Handlers) create(c echo.Context, g grant[createOp], s *Schedule) error {
	if !g.matches(c, s) {
		return echo.ErrForbidden
	}
	return h.manager.Create(c.Request().Context(), s)
}
func (h *Handlers) update(c echo.Context, g grant[updateOp], s *Schedule) error {
	if !g.matches(c, s) {
		return ErrExecutionUnavailable
	}
	return h.manager.Update(c.Request().Context(), s)
}
func (h *Handlers) remove(c echo.Context, g grant[deleteOp], s *Schedule) error {
	if !g.matches(c, s) {
		return ErrExecutionUnavailable
	}
	return h.manager.Delete(context.WithValue(c.Request().Context(), deleteKey{}, g), s.ID)
}

type deleteKey struct{}

func (h *Handlers) reserve(c echo.Context, g grant[triggerOp], s *Schedule) (*PendingExecution, error) {
	if !g.matches(c, s) {
		return nil, ErrExecutionUnavailable
	}
	return h.manager.BeginManualExecution(c.Request().Context(), s, h.clock.Now())
}

func referenceChanges(ctx context.Context, before, after SessionConfig) bool {
	a, ok := auth.AuthenticatedPrincipalFromContext(ctx)
	if !ok || !auth.AllowsGitHubReference(ctx, before.Params, after.Params) {
		return false
	}
	old, next := before.Params, after.Params
	if old == nil {
		old = &entities.SessionParams{}
	}
	if next == nil {
		next = &entities.SessionParams{}
	}
	changed := func(prev, value string, p entities.Permission) bool {
		return value != "" && value != prev && !a.HasPermission(p)
	}
	if changed(before.SessionProfileID, after.SessionProfileID, entities.PermissionProfileRead) ||
		changed(old.Pool, next.Pool, entities.PermissionSessionPoolUse) ||
		changed(old.ManagerID, next.ManagerID, entities.PermissionSessionManagerAvailable) ||
		(next.CredentialSource != "none" && changed(old.CredentialSource, next.CredentialSource, entities.PermissionCredentialsUse)) ||
		changed(old.ResumeFrom, next.ResumeFrom, entities.PermissionWorkspaceUse) ||
		changed(before.Tags["repository"], after.Tags["repository"], entities.PermissionGitHubUse) {
		return false
	}
	if next.Sandbox != nil && next.Sandbox.PolicyID != "" && (old.Sandbox == nil || old.Sandbox.PolicyID != next.Sandbox.PolicyID) && !a.HasPermission(entities.PermissionSandboxPolicyAssign) {
		return false
	}
	for _, n := range next.Storages {
		found := false
		for _, o := range old.Storages {
			if reflect.DeepEqual(o, n) {
				found = true
				break
			}
		}
		if !found && !a.HasPermission(entities.PermissionStorageAttach) {
			return false
		}
	}
	return true
}
