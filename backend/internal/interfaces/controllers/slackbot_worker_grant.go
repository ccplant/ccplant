package controllers

import (
	"context"
	"errors"
	"reflect"
	"strings"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/slackbot"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
)

type slackBotLookup struct {
	principal              serviceauth.Principal
	controller             *WorkerControlController
	bot, workspace, member string
}

func (wc *WorkerControlController) lookupSlackBot(ctx context.Context, g slackBotLookup) (*entities.SlackBot, error) {
	denied := errors.New("SlackBot assignment denied")
	if g.controller != wc || g.principal.Kind() != serviceauth.SlackWorker || !g.principal.Matches(ctx) || g.bot == "" || g.bot == "default" || ctx.Err() != nil {
		return nil, denied
	}
	var b *entities.SlackBot
	var err error
	if strings.HasPrefix(g.bot, slackHomeBotIDPrefix) {
		b, err = resolveSlackHomeBotForRequest(ctx, wc.settings, g.bot, g.workspace, g.member)
	} else if wc.slackBots != nil {
		b, err = wc.slackBots.Get(ctx, g.bot)
	}
	if err != nil || !b.ValidOwner() || b.ID() != g.bot || b.Status() != entities.SlackBotStatusActive || !g.principal.Matches(ctx) {
		return nil, denied
	}
	return b, nil
}

// The legacy worker launch API may supply a message, never alternative runtime credentials.
func (wc *WorkerControlController) checkBotLaunch(ctx context.Context, b *entities.SlackBot, r *entities.RunServerRequest) bool {
	if r.Tags["slackbot_revision"] != b.Revision() || r.GithubToken != "" || r.TriggeredUserID != "" || r.SlackParams != nil || r.Docker != nil || r.Sandbox != nil || len(r.Environment) != 0 || r.ResumeFrom != "" || len(r.UnsyncedFilePaths) > 0 || r.CodexAuthMode != "" || r.ClaudeAuthMode != "" {
		return false
	}
	cfg := slackbot.SessionReferences(b)
	p := cfg.Params
	if p == nil {
		p = &entities.SessionParams{}
	}
	if r.Pool != p.Pool || r.ManagerID != p.ManagerID || r.CredentialSource != p.CredentialSource || !reflect.DeepEqual(r.AuthProxy, p.AuthProxy) || r.AgentType != p.AgentType || r.Model != p.Model {
		return false
	}
	if r.RepoInfo != nil && (p.RepoFullName == "" || r.RepoInfo.FullName != p.RepoFullName) {
		return false
	}
	for k := range r.Tags {
		if strings.HasPrefix(k, "allocator.") || k == "repository" && r.Tags[k] != p.RepoFullName || k == "credential_source" || k == "username" || k == "webhook_id" || k == "schedule_id" {
			return false
		}
	}
	if len(b.AllowedChannelNames()) != 0 && !b.IsChannelNameAllowed(r.Tags["slack_channel"]) {
		return false
	}
	manager, _ := wc.scheduleManager.(*schedule.KubernetesManager)
	_, ok := manager.ValidateAutomation(ctx, b.ID(), b.UserID(), b.Scope(), b.TeamID(), schedule.SessionConfig{}, cfg, true)
	if !ok {
		return false
	}
	current, err := wc.slackBotForRequest(ctx, b.ID(), r.Tags["slack_workspace_id"], r.Tags["slack_member_id"])
	return err == nil && current.Revision() == b.Revision() && current.UserID() == b.UserID() && current.Scope() == b.Scope() && current.TeamID() == b.TeamID()
}
