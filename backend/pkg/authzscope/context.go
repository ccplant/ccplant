// Package authzscope carries the authenticated storage principal through a
// request context. It intentionally has no dependency on HTTP or persistence.
package authzscope

import "context"

type contextKey struct{}
type ownershipTransferKey struct{}
type sessionRouteReadKey struct{}

type sessionRouteRead struct {
	namespace string
	key       string
}

// Principal is the identity allowed to open user- or team-owned KV records.
// An absent Principal denotes an internal/system operation for backwards
// compatibility with workers and administrative migration commands.
type Principal struct {
	ActorID          string
	UserID           string
	TeamIDs          []string
	DelegatedUserIDs []string
	Admin            bool
}

func WithPrincipal(ctx context.Context, principal Principal) context.Context {
	principal.TeamIDs = append([]string(nil), principal.TeamIDs...)
	principal.DelegatedUserIDs = append([]string(nil), principal.DelegatedUserIDs...)
	return context.WithValue(ctx, contextKey{}, principal)
}

func FromContext(ctx context.Context) (Principal, bool) {
	principal, ok := ctx.Value(contextKey{}).(Principal)
	return principal, ok
}

// WithoutPrincipal marks an internal operation after its caller authorizes the action.
func WithoutPrincipal(ctx context.Context) context.Context {
	return context.WithValue(ctx, contextKey{}, nil)
}

// WithOwnershipTransfer marks the narrow persistence operation which changes a
// record's owner scope. The storage layer still authorizes both the stored and
// replacement records; the marker only distinguishes it from a normal update.
func WithOwnershipTransfer(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownershipTransferKey{}, true)
}

func IsOwnershipTransfer(ctx context.Context) bool {
	allowed, _ := ctx.Value(ownershipTransferKey{}).(bool)
	return allowed
}

// WithSessionRouteRead permits a point read of one route after a share grant is checked.
func WithSessionRouteRead(ctx context.Context, namespace, key string) context.Context {
	return context.WithValue(ctx, sessionRouteReadKey{}, sessionRouteRead{namespace: namespace, key: key})
}

func CanReadSessionRoute(ctx context.Context, namespace, key string) bool {
	route, ok := ctx.Value(sessionRouteReadKey{}).(sessionRouteRead)
	return ok && route.namespace == namespace && route.key == key
}
