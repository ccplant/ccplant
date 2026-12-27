package auditlog

import (
	"context"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

type page struct {
	cursor string
	limit  int
}
type apiDetail struct{ id string }
type sessionList struct{ session string }
type executorDetail struct{ session, id string }
type retentionRead struct{}
type retentionUpdate struct{ Retention }
type target interface {
	page | apiDetail | sessionList | executorDetail | retentionRead | retentionUpdate
}
type grant[T target] struct {
	principal auth.AuthenticatedPrincipal
	store     *Store
	target    T
}

func permission[T target](t T) entities.Permission {
	switch any(t).(type) {
	case page:
		return entities.PermissionAuditList
	case apiDetail:
		return entities.PermissionAuditRead
	case sessionList:
		return entities.PermissionAuditExecutorList
	case executorDetail:
		return entities.PermissionAuditExecutorRead
	case retentionRead:
		return entities.PermissionAuditRetentionRead
	case retentionUpdate:
		return entities.PermissionAuditRetentionUpdate
	}
	return ""
}
func authorize[T target](ctx context.Context, s *Store, t T) (grant[T], error) {
	p, ok := auth.AuthenticatedPrincipalFromContext(ctx)
	if !ok {
		return grant[T]{}, echo.ErrUnauthorized
	}
	g := grant[T]{p, s, t}
	if !g.valid(ctx, s) {
		return grant[T]{}, echo.ErrForbidden
	}
	return g, nil
}
func (g grant[T]) valid(ctx context.Context, s *Store) bool {
	p, ok := auth.AuthenticatedPrincipalFromContext(ctx)
	_, worker := serviceauth.FromContext(ctx)
	return !worker && ok && ctx.Err() == nil && s != nil && s.namespace != "" && g.store == s && p == g.principal && p.AuditAdmin() && p.HasPermission(permission(g.target))
}
func (g grant[T]) disclose(e Event) Event {
	_, summary := any(g.target).(page)
	if e.Executor != nil && summary {
		e.Executor.Args = nil
	}
	if !g.principal.HasPermission(entities.PermissionAuditSensitive) {
		e.ActorID = ""
		e.Owner = ""
		if e.API != nil {
			e.API.IP = ""
		}
		if e.Executor != nil {
			e.Executor.Args = nil
			e.Executor.Directory = ""
		}
	}
	return e
}

type appendGrant struct {
	request *http.Request
	store   *Store
	event   Event
	verify  func() bool
}
