package controllers

import (
	"context"
	"strings"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/core/configrender"
	corerepo "github.com/takutakahashi/agentapi-proxy/internal/core/repository"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"github.com/takutakahashi/agentapi-proxy/pkg/executiontoken"
)

func WithGitHubWebhookRepository(repo repositories.WebhookRepository) SessionControllerOption {
	return func(c *SessionController) { c.githubWebhookRepo = repo }
}

type githubAutomationKey struct{}
type githubAutomation struct {
	actor    auth.AuthenticatedPrincipal
	validate func(context.Context, githubUseTarget) bool
}

// Only StartSession binds this validator, after the execution token and
// assignment are checked. Re-read the source on use, never trust launch tags.
func (c *SessionController) bindGitHubAutomation(ctx context.Context, claims executiontoken.ExecutionClaims, req entities.StartRequest, repository, connection string, az *auth.AuthorizationContext) context.Context {
	actor, ok := auth.AuthenticatedPrincipalFromContext(ctx)
	if !ok {
		return ctx
	}
	check := func(ctx context.Context, target githubUseTarget) bool {
		if time.Now().Unix() >= claims.ExpiresAt || claims.ExecutionID == "" || claims.SessionID == "" || claims.UserID != actor.StorageIdentity().ActorID || req.SessionProfileVersion != 0 {
			return false
		}
		if target.session != "" && target.session != claims.SessionID || target.repository != "" && target.repository != repository || connection != "" && target.connection != connection {
			return false
		}
		saved, ok := c.githubAutomationSource(ctx, claims)
		if !ok {
			return false
		}
		if saved.SessionProfileID != req.SessionProfileID {
			if saved.SessionProfileID != "" || c.sessionProfileRepo == nil {
				return false
			}
			profile, _, err := c.resolveSessionProfile(ctx, "", 0, claims.UserID, claims.Scope, claims.TeamID, saved.Tags, az)
			if err != nil || profile == nil || profile.ID() != req.SessionProfileID {
				return false
			}
			saved.SessionProfileID = profile.ID()
		}
		repo, id, err := c.githubRoutingDefaults(ctx, saved, claims.UserID, az)
		if err != nil {
			return false
		}
		if name, e := corerepo.FullNameFromURL(strings.TrimSpace(repo)); e == nil {
			repo = name
		}
		// Only the signed GitHub receiver supplies this claim. A selector can
		// constrain its repository, but never override a configured destination.
		if repo == "" && repository != "" && claims.WebhookID != "" && claims.VerifiedGitHubRepository == repository && saved.SessionProfileID != "" && c.sessionProfileRepo != nil {
			profile, _, err := c.resolveSessionProfile(ctx, saved.SessionProfileID, 0, claims.UserID, claims.Scope, claims.TeamID, saved.Tags, az)
			if err != nil || profile == nil || len(profile.SelectorRepositories()) == 0 || req.Tags["repository"] != repository || !profile.MatchesSelectorTags(req.Tags) {
				return false
			}
			repo = repository
		}
		if id != connection || !strings.EqualFold(repo, repository) {
			return false
		}
		if id == "" && target.connection != "" && repo == "" {
			return false
		}
		if target.purpose == "broker" && target.repositories != "" {
			patterns, err := c.githubRepositoriesForSession(ctx, saved, claims.UserID, az)
			if err != nil {
				return false
			}
			expected := prefixedRepositoryPatterns(patterns)
			if repository != "" {
				primary, err := normalizeRepositoryList([]string{repository})
				if err != nil {
					return false
				}
				expected = append(primary, expected...)
			}
			if brokerTarget(githubBrokerLease{Repositories: expected}).repositories != target.repositories {
				return false
			}
		}
		if target.purpose == "linked" && claims.Scope == entities.ScopeTeam {
			return false
		}
		return true
	}
	return context.WithValue(ctx, githubAutomationKey{}, githubAutomation{actor, check})
}

func (c *SessionController) githubAutomationSource(ctx context.Context, claims executiontoken.ExecutionClaims) (entities.StartRequest, bool) {
	var none entities.StartRequest
	owner := authzscope.ResourceScope(string(claims.Scope), claims.UserID, claims.TeamID)
	matches := func(scope entities.ResourceScope, user, team string) bool {
		return (scope == entities.ScopeUser && team == "" && claims.TeamID == "" && user != "" || scope == entities.ScopeTeam && team != "") && scope == claims.Scope && authzscope.Allows(owner, authzscope.ResourceScope(string(scope), user, team))
	}
	var cfg *entities.WebhookSessionConfig
	switch {
	case claims.ScheduleID != "" && claims.WebhookID == "" && claims.SlackBotID == "" && c.scheduleManager != nil:
		s, err := c.scheduleManager.Get(ctx, claims.ScheduleID)
		if err != nil || s == nil || s.ID != claims.ScheduleID || s.Status != schedule.ScheduleStatusActive || !matches(s.GetScope(), s.UserID, s.TeamID) || s.PendingExecution == nil || s.PendingExecution.ExecutionID != claims.ExecutionID || s.PendingExecution.SessionID != claims.SessionID || !s.PendingExecution.ExpiresAt.After(time.Now()) {
			return none, false
		}
		return entities.StartRequest{Scope: s.GetScope(), TeamID: s.TeamID, SessionProfileID: s.SessionConfig.SessionProfileID, Tags: s.SessionConfig.Tags, Params: s.SessionConfig.Params}, true
	case claims.SlackBotID != "" && claims.ScheduleID == "" && claims.WebhookID == "" && c.slackBotRepo != nil:
		bot, err := c.slackBotRepo.Get(ctx, claims.SlackBotID)
		if err != nil || bot == nil || bot.ID() != claims.SlackBotID || bot.Status() != entities.SlackBotStatusActive || !matches(bot.Scope(), bot.UserID(), bot.TeamID()) {
			return none, false
		}
		cfg = bot.SessionConfig()
	case claims.WebhookID != "" && claims.ScheduleID == "" && claims.SlackBotID == "" && c.githubWebhookRepo != nil:
		hook, err := c.githubWebhookRepo.Get(ctx, claims.WebhookID)
		if err != nil || hook == nil || hook.ID() != claims.WebhookID || claims.WebhookRevision == "" || claims.WebhookRevision != hook.Revision() || hook.Status() != entities.WebhookStatusActive || !matches(hook.Scope(), hook.UserID(), hook.TeamID()) {
			return none, false
		}
		for _, trigger := range hook.Triggers() {
			if trigger.Enabled() && trigger.ID() == claims.WebhookTriggerID && claims.WebhookTriggerID != "" {
				cfg = configrender.MergeSessionConfigs(hook.SessionConfig(), trigger.SessionConfig())
				break
			}
		}
	default:
		return none, false
	}
	if cfg == nil {
		return none, false
	}
	return entities.StartRequest{Scope: claims.Scope, TeamID: claims.TeamID, SessionProfileID: cfg.SessionProfileID(), Tags: cfg.Tags(), Params: cfg.Params()}, true
}
