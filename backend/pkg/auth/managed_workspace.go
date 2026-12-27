package auth

import (
	"context"
	"regexp"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

// The managed connection is a single System resource. Discovery for a personal
// link does not confer worker access or access to a credential.
type ManagedWorkspaceRead struct{}
type ManagedWorkspaceRegister struct{}
type ManagedWorkspaceComplete struct{}
type ManagedWorkspaceHome struct{}
type ManagedWorkspaceDispatch struct{}
type managedWorkspaceOperation interface {
	ManagedWorkspaceRead | ManagedWorkspaceRegister | ManagedWorkspaceComplete | ManagedWorkspaceHome | ManagedWorkspaceDispatch
}

type ManagedWorkspaceTarget struct{ Workspace, Member, Event, Bot string }
type ManagedWorkspaceGrant[Op managedWorkspaceOperation] struct {
	operation Op
	target    ManagedWorkspaceTarget
	user      AuthenticatedPrincipal
	worker    serviceauth.Principal
	scope     authzscope.ScopeID
}

var slackIdentifier = regexp.MustCompile("^[A-Z0-9][A-Z0-9_-]{1,127}$")

func ValidSlackIdentifier(id string) bool { return slackIdentifier.MatchString(id) }

func AuthorizeManagedWorkspace[Op managedWorkspaceOperation](ctx context.Context, target ManagedWorkspaceTarget) (ManagedWorkspaceGrant[Op], bool) {
	var zero ManagedWorkspaceGrant[Op]
	if ctx == nil || ctx.Err() != nil {
		return zero, false
	}
	user, personal := AuthenticatedPrincipalFromContext(ctx)
	worker, service := serviceauth.FromContext(ctx)
	if personal == service || service && worker.Kind() != serviceauth.SlackWorker {
		return zero, false
	}
	g := ManagedWorkspaceGrant[Op]{user: user, worker: worker, scope: authzscope.SystemScope(), target: target}
	switch any(g.operation).(type) {
	case ManagedWorkspaceRead:
		if target != (ManagedWorkspaceTarget{}) {
			return zero, false
		}
		if personal {
			owner := user.StorageIdentity().ActorID
			if _, ok := AuthorizeSlackIdentity[SlackLink](ctx, entities.NewSettings(owner)); !ok {
				return zero, false
			}
		}
		return g, true
	case ManagedWorkspaceRegister:
		if target.Member != "" || target.Bot != "" || target.Event != "" {
			return zero, false
		}
	case ManagedWorkspaceComplete:
		if !ValidSlackIdentifier(target.Member) || target.Event == "" || target.Bot != "" {
			return zero, false
		}
	case ManagedWorkspaceHome:
		if !ValidSlackIdentifier(target.Member) || target.Bot != "" || target.Event != "" {
			return zero, false
		}
	case ManagedWorkspaceDispatch:
		if target.Member == "" || target.Bot == "" || target.Event != "" {
			return zero, false
		}
	}
	if !service || !ValidSlackIdentifier(target.Workspace) {
		return zero, false
	}
	return g, true
}

func (g ManagedWorkspaceGrant[Op]) Matches(ctx context.Context, t ManagedWorkspaceTarget) bool {
	now, ok := AuthorizeManagedWorkspace[Op](ctx, t)
	return ok && g.user == now.user && g.worker == now.worker && g.target == t && authzscope.Allows(g.scope, authzscope.SystemScope())
}
