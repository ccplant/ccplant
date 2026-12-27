package auth

import (
	"context"
	"strings"

	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

// PoolAdmin is an ownership exception only. An operation permission is still required.
func (p AuthenticatedPrincipal) PoolAdmin() bool {
	return p.snapshot != nil && p.snapshot.storage.Admin && !p.snapshot.teamOnly && !p.snapshot.tokenService && !p.snapshot.sessionTeamCapability
}

func (p AuthenticatedPrincipal) PoolSubjectAllowed(subject core.Subject) bool {
	if p.snapshot == nil || strings.TrimSpace(subject.ID) == "" {
		return false
	}
	switch subject.Type {
	case core.SubjectUser:
		return !p.snapshot.teamOnly && !p.snapshot.sessionTeamCapability && !p.snapshot.tokenService && p.snapshot.storage.UserID == subject.ID
	case core.SubjectTeam:
		return authzscope.AllowsTeamMembership(subject.ID, p.snapshot.storage.TeamIDs)
	}
	return false
}

func (p AuthenticatedPrincipal) CanSelectPoolSubject(subject core.Subject) bool {
	return p.PoolSubjectAllowed(subject) || (p.PoolAdmin() && subject.Type == core.SubjectTeam && strings.TrimSpace(subject.ID) != "")
}

func (p AuthenticatedPrincipal) CanManagePool(pool string, bindings []*core.Binding) bool {
	if p.snapshot == nil || pool == "" {
		return false
	}
	if p.PoolAdmin() {
		return true
	}
	for _, b := range bindings {
		if b == nil || b.Pool != pool || !b.Enabled || !p.PoolSubjectAllowed(core.Subject{Type: b.SubjectType, ID: b.SubjectID}) {
			continue
		}
		copy := *b
		if copy.GrantsManage() {
			return true
		}
	}
	return false
}

func (p AuthenticatedPrincipal) PoolBindingVisible(b *core.Binding) bool {
	if p.snapshot == nil || b == nil {
		return false
	}
	if b.SubjectType == core.SubjectAll {
		return b.SubjectID == "" && b.Enabled && b.Role == core.BindingRoleUse
	}
	// A disabled direct use binding remains visible so its owner can opt in again.
	return p.PoolSubjectAllowed(core.Subject{Type: b.SubjectType, ID: b.SubjectID})
}

func (p AuthenticatedPrincipal) OwnsPoolManager(m *core.Manager) bool {
	if m == nil || m.ID == "" || p.snapshot == nil {
		return false
	}
	switch m.Scope {
	case core.ManagerScopeSystem:
		return p.PoolAdmin()
	case core.ManagerScopeTeam:
		return m.OwnerID != "" && (p.PoolAdmin() || p.PoolSubjectAllowed(core.Subject{Type: core.SubjectTeam, ID: m.OwnerID}))
	case core.ManagerScopeUser:
		return p.PoolSubjectAllowed(core.Subject{Type: core.SubjectUser, ID: m.OwnerID})
	}
	return false
}

// SessionPoolUseGrant authorizes the subject of one request. The resolver
// additionally requires a current use binding and eligible supplier.
type SessionPoolUseGrant struct {
	done    <-chan struct{}
	actor   AuthenticatedPrincipal
	subject core.Subject
}

func AuthorizeSessionPoolUse(ctx context.Context, subject core.Subject) (SessionPoolUseGrant, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || !actor.HasPermission(entities.PermissionSessionPoolUse) || !actor.CanSelectPoolSubject(subject) {
		return SessionPoolUseGrant{}, false
	}
	return SessionPoolUseGrant{ctx.Done(), actor, subject}, true
}

func (g SessionPoolUseGrant) Matches(ctx context.Context, subject core.Subject) bool {
	select {
	case <-g.done:
		return false
	default:
	}
	p, ok := AuthenticatedPrincipalFromContext(ctx)
	return ok && ctx.Err() == nil && g.actor == p && g.subject == subject
}
