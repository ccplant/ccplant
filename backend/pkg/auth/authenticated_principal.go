package auth

import (
	"context"

	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

// AuthenticatedPrincipal is an immutable snapshot produced by authentication
// middleware. The zero value does not represent an authenticated request.
type AuthenticatedPrincipal struct {
	identity *authzscope.Principal
}

type authenticatedPrincipalKey struct{}

func withAuthenticatedPrincipal(ctx context.Context, principal authzscope.Principal) context.Context {
	principal.TeamIDs = append([]string(nil), principal.TeamIDs...)
	principal.DelegatedUserIDs = append([]string(nil), principal.DelegatedUserIDs...)
	return context.WithValue(ctx, authenticatedPrincipalKey{}, AuthenticatedPrincipal{identity: &principal})
}

func AuthenticatedPrincipalFromContext(ctx context.Context) (AuthenticatedPrincipal, bool) {
	principal, ok := ctx.Value(authenticatedPrincipalKey{}).(AuthenticatedPrincipal)
	return principal, ok && principal.identity != nil && principal.identity.ActorID != ""
}

// StorageIdentity returns a copy of the verified identity for a storage adapter.
func (p AuthenticatedPrincipal) StorageIdentity() authzscope.Principal {
	if p.identity == nil {
		return authzscope.Principal{}
	}
	identity := *p.identity
	identity.TeamIDs = append([]string(nil), identity.TeamIDs...)
	identity.DelegatedUserIDs = append([]string(nil), identity.DelegatedUserIDs...)
	return identity
}
