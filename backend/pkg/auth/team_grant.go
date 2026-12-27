package auth

import (
	"context"
	"slices"
	"strings"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

// TeamGrant is bound to one authenticated request and one route operation.
// List and create use the collection, all other operations require an exact ID.
type TeamGrant struct {
	actor     AuthenticatedPrincipal
	operation entities.Permission
	target    string
}

func IssueTeamGrant(ctx context.Context, op entities.Permission, target string) (TeamGrant, bool) {
	if ctx.Err() != nil {
		return TeamGrant{}, false
	}
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	collection := op == entities.PermissionTeamList || op == entities.PermissionTeamCreate
	if !ok || !slices.Contains(entities.TeamPermissions(), op) || !actor.HasPermission(op) || collection != (target == "") || (actor.snapshot.teamOnly || actor.snapshot.sessionTeamCapability) && op == entities.PermissionTeamCreate {
		return TeamGrant{}, false
	}
	return TeamGrant{actor, op, target}, true
}

func (g TeamGrant) Valid(ctx context.Context, op entities.Permission, target string) bool {
	current, ok := IssueTeamGrant(ctx, op, target)
	return ok && current == g
}

func (g TeamGrant) Allows(ctx context.Context, op entities.Permission, t *entities.TeamConfig) bool {
	if t == nil || t.TeamID() == "" {
		return false
	}
	target := t.TeamID()
	if op == entities.PermissionTeamList {
		target = ""
	}
	if !g.Valid(ctx, op, target) {
		return false
	}
	s := g.actor.snapshot
	p := s.storage
	direct := authzscope.AllowsTeamMembership(t.TeamID(), p.TeamIDs) || authzscope.AllowsTeamMembership(t.PrincipalID(), p.TeamIDs)
	if (s.teamOnly || s.sessionTeamCapability) && !direct {
		return false
	}
	read := op == entities.PermissionTeamRead || op == entities.PermissionTeamList
	if s.teamOnly {
		return read || len(t.OwnerIDs()) == 0
	}
	if p.Admin || t.IsOwner(p.ActorID) {
		return true
	}
	if !read && len(t.OwnerIDs()) != 0 {
		return false
	}
	if direct {
		return true
	}
	for _, id := range p.TeamIDs {
		if id == "" {
			continue
		}
		for _, b := range t.ExternalTeams() {
			if strings.EqualFold(strings.TrimSpace(id), b.GitHubTeam()) {
				return true
			}
		}
	}
	return false
}

func (g TeamGrant) CanBind(ctx context.Context, id string, b entities.ExternalTeamBinding) bool {
	if !g.Valid(ctx, entities.PermissionTeamBind, id) || g.actor.snapshot.teamOnly {
		return false
	}
	if g.actor.snapshot.storage.Admin {
		return true
	}
	for _, m := range g.actor.snapshot.githubTeams {
		if strings.EqualFold(m.Organization, b.Organization) && strings.EqualFold(m.TeamSlug, b.TeamSlug) {
			return true
		}
	}
	return false
}

// TeamMutation freezes the authorized identity, owner set and storage revision.
type TeamMutation struct {
	grant                   TeamGrant
	id, principal, revision string
	owners                  []string
}

func (g TeamGrant) Mutation(ctx context.Context, op entities.Permission, t *entities.TeamConfig) (TeamMutation, bool) {
	if t == nil || t.TeamID() == "" || t.PrincipalID() == "" {
		return TeamMutation{}, false
	}
	switch op {
	case entities.PermissionTeamCreate:
		if !g.Valid(ctx, op, "") || t.TeamID() != t.PrincipalID() || !slices.Equal(t.OwnerIDs(), []string{g.actor.snapshot.storage.ActorID}) || len(t.ExternalTeams()) != 0 {
			return TeamMutation{}, false
		}
	case entities.PermissionTeamRename, entities.PermissionTeamBind, entities.PermissionTeamDelete:
		if !g.Allows(ctx, op, t) {
			return TeamMutation{}, false
		}
	default:
		return TeamMutation{}, false
	}
	return TeamMutation{g, t.TeamID(), t.PrincipalID(), t.Revision(), t.OwnerIDs()}, true
}
func (m TeamMutation) Allows(ctx context.Context, op entities.Permission, t *entities.TeamConfig) bool {
	n, ok := m.grant.Mutation(ctx, op, t)
	return ok && m.id == n.id && m.principal == n.principal && m.revision == n.revision && slices.Equal(m.owners, n.owners)
}
func (m TeamMutation) Operation() entities.Permission { return m.grant.operation }
func (m TeamMutation) CanBind(ctx context.Context, b entities.ExternalTeamBinding) bool {
	return m.grant.CanBind(ctx, m.id, b)
}
