package slackbot

import (
	"context"
	"errors"
	"reflect"
	"strings"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

type automationReferences interface {
	ValidateAutomation(context.Context, string, string, entities.ResourceScope, string, schedule.SessionConfig, schedule.SessionConfig, bool) ([]string, bool)
}
type Connection struct{ Name, Key string }

func sameReference(bot *entities.SlackBot, ref *SlackBotSecretRef) bool {
	b, a := ref.BotTokenKey, ref.AppTokenKey
	if b == "" {
		b = "bot-token"
	}
	if a == "" {
		a = "app-token"
	}
	return ref.SecretID != "" && ref.SecretID == bot.SettingsSecretID() && b == bot.SettingsBotTokenKey() && a == bot.SettingsAppTokenKey()
}

func SessionReferences(bot *entities.SlackBot) schedule.SessionConfig {
	if bot == nil || bot.SessionConfig() == nil {
		return schedule.SessionConfig{}
	}
	c := bot.SessionConfig()
	return schedule.SessionConfig{Tags: c.Tags(), Params: c.Params(), SessionProfileID: c.SessionProfileID()}
}

func fixedReferences(c schedule.SessionConfig) bool {
	for k, v := range c.Tags {
		if strings.HasPrefix(k, "slack") || strings.HasPrefix(k, "allocator.") {
			return false
		}
		switch k {
		case "username", "webhook_id", "schedule_id", "trigger_id", "triggered_user_id", "github_sender", "github_sender_id", "credential_source", "repository", "branch":
			return false
		}
		if strings.Contains(v, "{{") && strings.HasPrefix(k, "github") {
			return false
		}
	}
	if strings.Contains(c.SessionProfileID, "{{") {
		return false
	}
	if p := c.Params; p != nil {
		for _, s := range []string{p.Pool, p.ManagerID, p.CredentialSource, p.RepoFullName} {
			if strings.Contains(s, "{{") {
				return false
			}
		}
	}
	return true
}

func (c *SlackBotController) editsAllowed(ctx context.Context, old, bot *entities.SlackBot) bool {
	if !auth.SlackBotFields(ctx, old, bot) {
		return false
	}
	changedSecret := old == nil || old.BotTokenSecretName() != bot.BotTokenSecretName() || old.BotTokenSecretKey() != bot.BotTokenSecretKey()
	if changedSecret && bot.BotTokenSecretName() == "" && bot.BotTokenSecretKey() != "bot-token" {
		return false
	}
	if changedSecret && bot.BotTokenSecretName() != "" {
		key := c.connection.Key
		if key == "" {
			key = "bot-token"
		}
		if bot.BotTokenSecretName() != c.connection.Name || bot.BotTokenSecretKey() != key {
			return false
		}
	}
	before, after := SessionReferences(old), SessionReferences(bot)
	if bot.SessionConfig() != nil && bot.SessionConfig().WorkspaceSelector() != nil && (old == nil || old.SessionConfig() == nil || !reflect.DeepEqual(old.SessionConfig().WorkspaceSelector(), bot.SessionConfig().WorkspaceSelector())) {
		if _, ok := auth.SlackBotActor(ctx, entities.PermissionWorkspaceUse); !ok {
			return false
		}
	}
	if reflect.DeepEqual(before, after) {
		return true
	}
	if !fixedReferences(after) {
		return false
	}
	_, ok := c.refs.ValidateAutomation(ctx, bot.ID(), bot.UserID(), bot.Scope(), bot.TeamID(), before, after, false)
	return ok
}

// A shared Slack connection must not let a simulation dispatch to another bot.
type simulationRepo struct {
	selected    []string
	routes      repositories.FilteredSessionRouteRepository
	home        bool
	scope       entities.ResourceScope
	team, owner string
	repositories.SlackBotRepository
	id    string
	valid func(*entities.SlackBot) bool
}

func (r *simulationRepo) Get(ctx context.Context, id string) (*entities.SlackBot, error) {
	if id != r.id {
		return nil, errors.New("simulation target mismatch")
	}
	b, err := r.SlackBotRepository.Get(ctx, id)
	if err != nil || !r.valid(b) {
		return nil, errors.New("simulation target changed")
	}
	if b.Scope() == entities.ScopeUser {
		copy := *b
		copy.SetTeams(r.selected)
		copy.SetUpdatedAt(b.UpdatedAt())
		return &copy, nil
	}
	return b, nil
}
func (r *simulationRepo) ListAll(ctx context.Context) ([]*entities.SlackBot, error) {
	b, err := r.Get(ctx, r.id)
	if err != nil {
		return nil, err
	}
	return []*entities.SlackBot{b}, nil
}
func (r *simulationRepo) List(ctx context.Context, _ repositories.SlackBotFilter) ([]*entities.SlackBot, error) {
	return r.ListAll(ctx)
}

func (c Connection) Allows(bot *entities.SlackBot) bool {
	if !bot.ValidOwner() || bot.AppTokenSecretKey() != "app-token" || IsWorkerSecret(bot.BotTokenSecretName()) {
		return false
	}
	if bot.BotTokenSecretName() == "agentapi-slackbot-"+bot.ID() {
		return bot.BotTokenSecretKey() == "bot-token"
	}
	if c.Key == "" {
		c.Key = "bot-token"
	}
	return c.Name != "" && bot.BotTokenSecretName() == c.Name && bot.BotTokenSecretKey() == c.Key
}

// MatchesLaunch checks caller-controlled destinations before /start resolves the
// profile. A simulation may already have resolved the owner's default profile.
func MatchesLaunch(bot *entities.SlackBot, req entities.StartRequest, simulation bool) bool {
	cfg := SessionReferences(bot)
	if !fixedReferences(cfg) {
		return false
	}
	var selector *entities.WorkspaceSelector
	if bot.SessionConfig() != nil {
		selector = bot.SessionConfig().WorkspaceSelector()
	}
	if !reflect.DeepEqual(selector, req.WorkspaceSelector) {
		return false
	}
	if cfg.SessionProfileID != req.SessionProfileID && (!simulation || cfg.SessionProfileID != "") {
		return false
	}
	configured := cfg.Params
	if configured == nil {
		configured = &entities.SessionParams{}
	}
	actual := req.Params
	if actual == nil {
		actual = &entities.SessionParams{}
	}
	if actual.GithubToken != "" || actual.Slack != nil || actual.RepoFullName != configured.RepoFullName || req.Tags["repository"] != configured.RepoFullName {
		return false
	}
	if actual.ManagerID != configured.ManagerID {
		return false
	}
	if !simulation || req.SessionProfileID == "" {
		return actual.Pool == configured.Pool && actual.CredentialSource == configured.CredentialSource
	}
	return configured.Pool == "" || actual.Pool == configured.Pool
}
