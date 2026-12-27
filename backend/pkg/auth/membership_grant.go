package auth

import (
	"context"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

type MembershipRead struct{}
type MembershipSync struct{}
type MembershipAdd struct{}
type MembershipRemove struct{}
type MembershipRole struct{}
type membershipOperation interface {
	MembershipRead | MembershipSync | MembershipAdd | MembershipRemove | MembershipRole
}

type MembershipGrant[Op membershipOperation] struct {
	op                        Op
	actor                     AuthenticatedPrincipal
	team, principal, revision string
	owners                    []string
	sources                   []entities.ExternalTeamBinding
}

func AuthorizeMembership[Op membershipOperation](ctx context.Context, t *entities.TeamConfig, s *entities.TeamMembershipSnapshot) (MembershipGrant[Op], bool) {
	var g MembershipGrant[Op]
	a, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || t == nil || t.PrincipalID() == "" || t.TeamID() == "" || s != nil && s.TeamPrincipalID != t.PrincipalID() {
		return g, false
	}
	p := a.snapshot.storage
	direct := authzscope.AllowsTeamMembership(t.TeamID(), p.TeamIDs) || authzscope.AllowsTeamMembership(t.PrincipalID(), p.TeamIDs)
	restricted := a.snapshot.teamOnly || a.snapshot.sessionTeamCapability
	if restricted && !direct {
		return g, false
	}
	manager := !restricted && (p.Admin || t.IsOwner(p.ActorID))
	member := manager || direct
	for _, b := range t.ExternalTeams() {
		for _, id := range p.TeamIDs {
			if !restricted && strings.EqualFold(strings.TrimSpace(id), b.GitHubTeam()) {
				member = true
			}
		}
	}
	var permission entities.Permission
	allowed := false
	switch any(g.op).(type) {
	case MembershipRead:
		permission = entities.PermissionMembershipRead
		allowed = member
	case MembershipSync:
		permission = entities.PermissionMembershipSync
		allowed = manager || len(t.OwnerIDs()) == 0 && member
	case MembershipAdd:
		permission = entities.PermissionMembershipGrant
		allowed = manager || !restricted && direct && s.DirectRole(p.ActorID) == "admin"
	case MembershipRemove:
		permission = entities.PermissionMembershipRevoke
		allowed = manager || !restricted && direct && s.DirectRole(p.ActorID) == "admin"
	case MembershipRole:
		permission = entities.PermissionMembershipRole
		allowed = manager
	}
	if !allowed || !a.HasPermission(permission) {
		return g, false
	}
	g.actor = a
	g.team = t.TeamID()
	g.principal = t.PrincipalID()
	g.revision = t.Revision()
	g.owners = t.OwnerIDs()
	g.sources = t.ExternalTeams()
	return g, true
}

func (g MembershipGrant[Op]) Matches(ctx context.Context, t *entities.TeamConfig, s *entities.TeamMembershipSnapshot) bool {
	now, ok := AuthorizeMembership[Op](ctx, t, s)
	return ok && now.actor == g.actor && now.team == g.team && now.principal == g.principal && now.revision == g.revision && slices.Equal(now.owners, g.owners) && slices.Equal(now.sources, g.sources)
}

type MembershipChange struct {
	actor                                           AuthenticatedPrincipal
	team, principal, revision, subject, role, prior string
	operation                                       entities.Permission
	generation                                      int64
	owners                                          []string
}

func BindMembershipChange[Op interface {
	MembershipAdd | MembershipRemove | MembershipRole
}](ctx context.Context, g MembershipGrant[Op], t *entities.TeamConfig, s *entities.TeamMembershipSnapshot, id, role string, generation int64) (MembershipChange, bool) {
	var m MembershipChange
	parsed, err := uuid.Parse(id)
	if err != nil || parsed == uuid.Nil || parsed.String() != id || s == nil || !g.Matches(ctx, t, s) || t.TeamID() != t.PrincipalID() || !strings.HasPrefix(t.TeamID(), "team-") || strings.Contains(t.TeamID(), "/") || len(t.OwnerIDs()) == 0 || t.IsOwner(id) || generation != s.Generation {
		return m, false
	}
	p := g.actor.snapshot.storage
	prior := s.DirectRole(id)
	if !p.Admin && !t.IsOwner(p.ActorID) && (prior == "admin" || role == "admin") {
		return m, false
	}
	switch any(g.op).(type) {
	case MembershipAdd:
		m.operation = entities.PermissionMembershipGrant
	case MembershipRemove:
		m.operation = entities.PermissionMembershipRevoke
	case MembershipRole:
		m.operation = entities.PermissionMembershipRole
	}
	m.actor = g.actor
	m.subject = id
	m.team = g.team
	m.principal = g.principal
	m.revision = g.revision
	m.owners = g.owners
	m.role = role
	m.prior = prior
	m.generation = generation
	return m, true
}

func (m MembershipChange) Apply(ctx context.Context, t *entities.TeamConfig, s *entities.TeamMembershipSnapshot) bool {
	a, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || a != m.actor || !a.HasPermission(m.operation) || t == nil || s == nil || t.TeamID() != m.team || t.PrincipalID() != m.principal || t.Revision() != m.revision || !slices.Equal(t.OwnerIDs(), m.owners) || s.TeamPrincipalID != m.principal || s.Generation != m.generation || s.DirectRole(m.subject) != m.prior {
		return false
	}
	p := a.snapshot.storage
	if !p.Admin && !t.IsOwner(p.ActorID) && s.DirectRole(p.ActorID) != "admin" {
		return false
	}
	index := slices.IndexFunc(s.Direct, func(member entities.DirectTeamMember) bool { return member.PrincipalID == m.subject })
	switch m.operation {
	case entities.PermissionMembershipGrant:
		if index >= 0 || m.role != "member" {
			return false
		}
		s.Direct = append(s.Direct, entities.DirectTeamMember{PrincipalID: m.subject, Role: m.role})
	case entities.PermissionMembershipRevoke:
		if index < 0 || m.role != "" {
			return false
		}
		s.Direct = slices.Delete(s.Direct, index, index+1)
	case entities.PermissionMembershipRole:
		if index < 0 || (m.role != "member" && m.role != "admin") || m.prior == m.role {
			return false
		}
		s.Direct[index].Role = m.role
	default:
		return false
	}
	s.Generation++
	return true
}
