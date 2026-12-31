package schedule

import (
	"context"
	"errors"
	"reflect"
	"slices"

	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	ports "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"github.com/takutakahashi/agentapi-proxy/pkg/executiontoken"
)

type ownerResolver interface {
	ScheduleTeams(context.Context, string) ([]string, error)
}
type references struct {
	owners   ownerResolver
	profiles ports.SessionProfileRepository
	policies ports.SandboxPolicyRepository
	storage  ports.StorageRepository
	pools    core.ResolverStore
}

func (m *KubernetesManager) WithReferences(owners any, profiles ports.SessionProfileRepository, policies ports.SandboxPolicyRepository, storage ports.StorageRepository, pools core.ResolverStore) *KubernetesManager {
	resolver, _ := owners.(ownerResolver)
	m.refs = references{resolver, profiles, policies, storage, pools}
	return m
}
func (h *Handlers) validReferences(ctx context.Context, s *Schedule, old SessionConfig) bool {
	a, ok := auth.AuthenticatedPrincipalFromContext(ctx)
	if !ok {
		return false
	}
	if m, ok := h.manager.(*KubernetesManager); ok {
		return m.refs.valid(ctx, s, old, a.StorageIdentity().TeamIDs)
	}
	return true
}
func (r references) teams(ctx context.Context, s *Schedule) ([]string, error) {
	if !validOwner(s) {
		return nil, ErrExecutionUnavailable
	}
	if s.GetScope() == entities.ScopeTeam {
		return []string{s.TeamID}, nil
	}
	if r.owners == nil {
		return nil, nil
	}
	return r.owners.ScheduleTeams(ctx, s.UserID)
}
func (r references) valid(ctx context.Context, s *Schedule, old SessionConfig, teams []string) bool {
	if !validOwner(s) {
		return false
	}
	owned := func(scope entities.ResourceScope, user, team string) bool {
		return authzscope.Allows(authzscope.ResourceScope(string(scope), user, team), authzscope.ResourceScope(string(s.GetScope()), s.UserID, s.TeamID))
	}
	config := s.SessionConfig
	if id := config.SessionProfileID; id != "" && id != old.SessionProfileID {
		if r.profiles == nil {
			return false
		}
		p, err := r.profiles.Get(ctx, id)
		if err != nil || p == nil || p.ID() != id {
			return false
		}
		teamProfile := s.GetScope() == entities.ScopeUser && p.Scope() == entities.ScopeTeam && slices.Contains(teams, p.TeamID())
		if !owned(p.Scope(), p.UserID(), p.TeamID()) && !teamProfile {
			return false
		}
	}
	p, before := config.Params, old.Params
	if p == nil {
		return true
	}
	// Raw cluster Secret names have no schedule ownership metadata.
	if p.Slack != nil && (p.Slack.BotTokenSecretName != "" || p.Slack.BotTokenSecretKey != "") {
		return false
	}
	if p.Docker != nil {
		for _, reg := range p.Docker.Registries {
			if reg.SecretName != "" {
				return false
			}
		}
	}
	if before == nil {
		before = &entities.SessionParams{}
	}
	if p.Sandbox != nil && p.Sandbox.PolicyID != "" && (before.Sandbox == nil || p.Sandbox.PolicyID != before.Sandbox.PolicyID) {
		if r.policies == nil {
			return false
		}
		policy, err := r.policies.GetByID(ctx, p.Sandbox.PolicyID)
		if err != nil || policy == nil || policy.ID() != p.Sandbox.PolicyID || !owned(policy.Scope(), policy.OwnerID(), policy.TeamID()) {
			return false
		}
	}
	for _, mount := range p.Storages {
		if slices.ContainsFunc(before.Storages, func(prev entities.StorageAttachment) bool { return reflect.DeepEqual(prev, mount) }) {
			continue
		}
		if r.storage == nil || mount.StorageID == "" {
			return false
		}
		storage, err := r.storage.GetByID(ctx, mount.StorageID)
		if err != nil || storage == nil || storage.ID() != mount.StorageID || !owned(storage.Scope(), storage.OwnerID(), storage.TeamID()) {
			return false
		}
	}
	if (p.Pool != "" && p.Pool != before.Pool) || (p.ManagerID != "" && p.ManagerID != before.ManagerID) {
		if r.pools == nil {
			return false
		}
		subject := core.Subject{Type: core.SubjectUser, ID: s.UserID}
		if s.GetScope() == entities.ScopeTeam {
			subject = core.Subject{Type: core.SubjectTeam, ID: s.TeamID}
		}
		_, err := core.NewResolver(r.pools, 0).ResolveRoute(ctx, subject, core.RouteRequest{RequestedPool: p.Pool, RequiredManagerID: p.ManagerID, Tags: config.Tags})
		if err != nil {
			return false
		}
	}
	return true
}

// Only delegate the team needed by a personal schedule's team profile.
// Other memberships cannot authorize additional runtime settings.
func (r references) delegatedTeams(ctx context.Context, s *Schedule, teams []string) ([]string, error) {
	if s.GetScope() == entities.ScopeTeam {
		return []string{s.TeamID}, nil
	}
	if id := s.SessionConfig.SessionProfileID; id != "" {
		if r.profiles == nil {
			return nil, ErrExecutionUnavailable
		}
		profile, err := r.profiles.Get(ctx, id)
		if err != nil || profile == nil || profile.ID() != id {
			return nil, ErrExecutionUnavailable
		}
		if profile.Scope() == entities.ScopeTeam {
			if !slices.Contains(teams, profile.TeamID()) {
				return nil, ErrExecutionUnavailable
			}
			return []string{profile.TeamID()}, nil
		}
	}
	return nil, nil
}

// ExecutionTeams never uses the creator's saved membership snapshot.
func (m *KubernetesManager) ExecutionTeams(ctx context.Context, s *Schedule) ([]string, error) {
	teams, err := m.refs.teams(ctx, s)
	if err != nil {
		return nil, err
	}
	return m.refs.delegatedTeams(ctx, s, teams)
}

var (
	ErrDispatchIdentity   = errors.New("schedule execution owner mismatch")
	ErrDispatchMembership = errors.New("schedule team authorization unavailable")
	ErrDispatchReference  = errors.New("schedule reference unavailable")
)

// AdmitStart checks the stored configuration at the same revision consumed by
// BeginClaim. The transport cannot provide overrides, even for a valid lease.
func (m *KubernetesManager) AdmitStart(ctx context.Context, c executiontoken.ExecutionClaims, out *entities.StartRequest) error {
	if c.ScheduleID == "" || c.ExecutionID == "" || c.SessionID == "" || c.WebhookID != "" || c.WebhookTriggerID != "" || c.SlackBotID != "" || c.TriggeredUserID != "" {
		return ErrExecutionUnavailable
	}
	var denied error
	err := m.begin(ctx, c.ScheduleID, c.ExecutionID, c.SessionID, c.ExpiresAt, func(s *Schedule, p *PendingExecution) bool {
		if c.ScheduleProfileHash != "" && !p.Manual {
			return false
		}
		if s.UserID != c.UserID || s.TeamID != c.TeamID || s.GetScope() != c.Scope {
			denied = ErrDispatchIdentity
			return false
		}
		if s.GetScope() == entities.ScopeTeam || len(c.Teams) > 0 {
			teams, err := m.ExecutionTeams(ctx, s)
			if err != nil || !slices.Equal(teams, c.Teams) {
				denied = ErrDispatchMembership
				return false
			}
		}
		if !m.refs.valid(ctx, s, SessionConfig{}, c.Teams) {
			denied = ErrDispatchReference
			return false
		}
		cfg := s.SessionConfig
		tags := cfg.SessionTags(s.ID, s.Name, p.ClaimedAt)
		if p.Manual && !cfg.ReuseSession {
			tags["schedule_execution_id"] = p.ExecutionID
		}
		if cfg.Params != nil && c.Scope == entities.ScopeTeam {
			params := *cfg.Params
			params.GithubToken = ""
			cfg.Params = &params
		}
		*out = entities.StartRequest{Environment: cfg.Environment, Tags: tags, Params: cfg.Params, Scope: c.Scope, TeamID: c.TeamID, SessionProfileID: cfg.SessionProfileID, ReuseMatchTags: tags, ReuseMessage: cfg.EffectiveReuseMessage(), ReuseSession: cfg.ReuseSession}
		return true
	})
	if denied != nil {
		return denied
	}
	return err
}

// ValidateAutomation checks the same session references for Webhook and Schedule.
// Editing authorizes only changed fields. Dispatch resolves current memberships.
func (m *KubernetesManager) ValidateAutomation(ctx context.Context, id, user string, scope entities.ResourceScope, team string, before, after SessionConfig, dispatch bool) ([]string, bool) {
	s := &Schedule{ID: id, UserID: user, Scope: scope, TeamID: team, SessionConfig: after}
	var refs references
	if m != nil {
		refs = m.refs
	}
	if dispatch {
		if m == nil {
			return nil, false
		}
		teams, err := m.ExecutionTeams(ctx, s)
		return teams, err == nil && refs.valid(ctx, s, SessionConfig{}, teams)
	}
	a, ok := auth.AuthenticatedPrincipalFromContext(ctx)
	return nil, ok && referenceChanges(ctx, before, after) && refs.valid(ctx, s, before, a.StorageIdentity().TeamIDs)
}

// SlackBotTeams returns only the owner's current memberships selected in the
// stored configuration. A team-owned bot never inherits its creator's teams.
func (m *KubernetesManager) SlackBotTeams(ctx context.Context, b *entities.SlackBot) ([]string, bool) {
	if m == nil || !b.ValidOwner() || ctx.Err() != nil {
		return nil, false
	}
	if b.Scope() == entities.ScopeTeam {
		return []string{b.TeamID()}, true
	}
	if len(b.Teams()) == 0 {
		return nil, true
	}
	current, err := m.refs.teams(ctx, &Schedule{ID: b.ID(), UserID: b.UserID(), Scope: b.Scope()})
	if err != nil {
		return nil, false
	}
	var selected []string
	for _, team := range b.Teams() {
		if team != "" && slices.Contains(current, team) {
			selected = append(selected, team)
		}
	}
	return selected, true
}

// A team lost after signing invalidates the request. A referenced team profile
// must remain accessible through the selected teams, even for a personal bot.
func (m *KubernetesManager) ValidateSlackBotDispatch(ctx context.Context, b *entities.SlackBot, cfg SessionConfig, requested []string) bool {
	selected, ok := m.SlackBotTeams(ctx, b)
	if !ok {
		return false
	}
	for _, team := range requested {
		if !slices.Contains(selected, team) {
			return false
		}
	}
	s := &Schedule{ID: b.ID(), UserID: b.UserID(), Scope: b.Scope(), TeamID: b.TeamID(), SessionConfig: cfg}
	return m.refs.valid(ctx, s, SessionConfig{}, requested)
}
