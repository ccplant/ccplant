package auth

import (
	"context"
	"slices"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

// AuthenticatedPrincipal is an immutable snapshot produced by authentication
// middleware. The zero value does not represent an authenticated request.
type AuthenticatedPrincipal struct {
	snapshot *authenticatedIdentity
}

type authenticatedIdentity struct {
	parent                serviceauth.Principal
	sessionAdmin          bool
	tokenDelegation       func(entities.Permission) bool
	tokenService          bool
	auditAdmin            bool
	managerAdmin          bool
	storage               authzscope.Principal
	permissions           []entities.Permission
	teamOnly              bool
	sessionTeamCapability bool
	sessionAPIRoles       bool
	githubTeams           []entities.GitHubTeamMembership
	githubConnectionAdmin bool
	systemSettingsAdmin   bool
	runnerAdmin           bool
	googleConnectionAdmin bool
	sandboxPolicyAdmin    bool
	sandboxPolicyTeamIDs  []string
}

type authenticatedPrincipalKey struct{}

func withAuthenticatedPrincipal(ctx context.Context, principal authzscope.Principal, permissions ...entities.Permission) context.Context {
	return withScopedAuthenticatedPrincipal(ctx, principal, false, permissions...)
}

func withScopedAuthenticatedPrincipal(ctx context.Context, principal authzscope.Principal, teamOnly bool, permissions ...entities.Permission) context.Context {
	principal.TeamIDs = append([]string(nil), principal.TeamIDs...)
	principal.DelegatedUserIDs = append([]string(nil), principal.DelegatedUserIDs...)
	snapshot := &authenticatedIdentity{storage: principal, permissions: slices.Clone(permissions), teamOnly: teamOnly, sandboxPolicyAdmin: principal.Admin, sandboxPolicyTeamIDs: principal.TeamIDs}
	return context.WithValue(ctx, authenticatedPrincipalKey{}, AuthenticatedPrincipal{snapshot: snapshot})
}

func AuthenticatedPrincipalFromContext(ctx context.Context) (AuthenticatedPrincipal, bool) {
	principal, ok := ctx.Value(authenticatedPrincipalKey{}).(AuthenticatedPrincipal)
	if !ok || principal.snapshot == nil || principal.snapshot.storage.ActorID == "" {
		return AuthenticatedPrincipal{}, false
	}
	if proxy := principal.snapshot.parent; proxy.Kind() == serviceauth.ParentProxy && !proxy.Matches(ctx) {
		return AuthenticatedPrincipal{}, false
	}
	return principal, true
}

// StorageIdentity returns a copy of the verified identity for a storage adapter.
func (p AuthenticatedPrincipal) StorageIdentity() authzscope.Principal {
	if p.snapshot == nil {
		return authzscope.Principal{}
	}
	identity := p.snapshot.storage
	identity.TeamIDs = append([]string(nil), identity.TeamIDs...)
	identity.DelegatedUserIDs = append([]string(nil), identity.DelegatedUserIDs...)
	return identity
}

// UsesSessionAPIRoles reports whether a session's reduced credential authority
// must be carried into any new workload or refreshed session settings.
func (p AuthenticatedPrincipal) UsesSessionAPIRoles() bool {
	return p.snapshot != nil && p.snapshot.sessionAPIRoles
}

func (p AuthenticatedPrincipal) HasPermission(permission entities.Permission) bool {
	return p.snapshot != nil && slices.Contains(p.snapshot.permissions, permission)
}

func (p AuthenticatedPrincipal) AuditAdmin() bool {
	return p.snapshot != nil && p.snapshot.auditAdmin && !p.snapshot.teamOnly && !p.snapshot.tokenService
}

// AuditTeam returns the sole owner of a team credential. Ordinary membership
// does not make a personal request a team operation.
func (p AuthenticatedPrincipal) AuditTeam() (string, bool) {
	if p.snapshot == nil || !p.snapshot.teamOnly {
		return "", false
	}
	if len(p.snapshot.storage.TeamIDs) != 1 {
		return "", true
	}
	return p.snapshot.storage.TeamIDs[0], true
}

func (p AuthenticatedPrincipal) ManagerAdmin() bool {
	return p.snapshot != nil && p.snapshot.managerAdmin && !p.snapshot.teamOnly && !p.snapshot.tokenService
}

func (p AuthenticatedPrincipal) ManagerSettingsTeams() []string {
	if !p.HasPermission(entities.PermissionSessionManagerAvailable) {
		return nil
	}
	var ids []string
	for _, t := range p.snapshot.githubTeams {
		ids = append(ids, t.Organization+"/"+t.TeamSlug)
	}
	return ids
}

// SessionAdministrator preserves the admin prerequisite independently of
// the per-operation permission on a named token.
func (p AuthenticatedPrincipal) SessionAdministrator() bool {
	return p.snapshot != nil && !p.snapshot.teamOnly && p.snapshot.sessionAdmin
}
