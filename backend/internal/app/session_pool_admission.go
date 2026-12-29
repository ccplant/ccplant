package app

import (
	"context"
	"time"

	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

func placementSubject(req entities.StartRequest, user string) core.Subject {
	switch req.Scope {
	case entities.ScopeTeam:
		return core.Subject{Type: core.SubjectTeam, ID: req.TeamID}
	case entities.ScopeUser, "":
		return core.Subject{Type: core.SubjectUser, ID: user}
	}
	return core.Subject{}
}

// Check routing and quota again together, after building provision settings.
// A concurrent policy change or another admission can invalidate preflight.
func (s *Server) enqueuePoolAllocation(ctx context.Context, g auth.SessionPoolUseGrant, subject core.Subject, route core.AuthorizedRoute, a *core.Allocation) error {
	locker, ok := s.sessionRunnerStore.(core.SessionPoolLocker)
	if !ok || !g.Matches(ctx, subject) || a == nil || route == nil || route.SelectedManager() == nil || a.Pool != route.PoolName() || a.BindingID != route.BindingID() || len(a.AuthorizedManagerIDs) != 1 || a.AuthorizedManagerIDs[0] != route.SelectedManager().ID {
		return core.ErrUnauthorized
	}
	return locker.WithPoolLock(ctx, a.Pool, func(locked context.Context) error {
		if !g.Matches(locked, subject) {
			return core.ErrUnauthorized
		}
		resolver := core.NewResolver(s.sessionRunnerStore, 90*time.Second)
		if s.esmControlStore != nil {
			resolver.WithManagerLiveness(s.esmControlStore)
		}
		if err := resolver.RevalidateRoute(locked, subject, route); err != nil {
			return err
		}
		if err := s.checkSessionPoolQuota(locked, route); err != nil {
			return err
		}
		core.PinNativeIsolation(route, a)
		return s.sessionRunnerStore.Enqueue(locked, a)
	})
}

// A session without a pool grant may only take an already configured local
// fallback. Never force fallback by hiding an eligible remote pool.
func (s *Server) mayCheckLocalFallback(ctx context.Context, req entities.StartRequest, subject core.Subject) bool {
	actor, ok := auth.AuthenticatedPrincipalFromContext(ctx)
	return ok && actor.PoolSubjectAllowed(subject) && ctx.Err() == nil && actor.HasPermission(entities.PermissionSessionStart) && s.localSessionFallbackEnabled && requestedSessionPool(req) == "" && (req.Params == nil || req.Params.ManagerID == "") && !hasAllocatorSelector(req.Tags)
}
