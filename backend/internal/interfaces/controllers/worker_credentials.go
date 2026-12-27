package controllers

import (
	"context"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/slackbot"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
)

// Only the Slack worker can resolve a persisted active bot's credential.
// Neither the HTTP request nor a job may supply the owner, key or secret name.
type workerCredentialGrant struct {
	principal                                             serviceauth.Principal
	controller                                            *WorkerControlController
	scope                                                 entities.ResourceScope
	owner, id, secret, settings, appKey, botKey, revision string
	created, updated                                      time.Time
}

func (wc *WorkerControlController) issueCredentialGrant(ctx context.Context, id string) (workerCredentialGrant, int) {
	var zero workerCredentialGrant
	p, ok := serviceauth.FromContext(ctx)
	if !ok || p.Kind() != serviceauth.SlackWorker || id == "" {
		return zero, http.StatusForbidden
	}
	if wc.slackBots == nil || wc.slackTokens == nil {
		return zero, http.StatusServiceUnavailable
	}
	bot, err := wc.slackBots.Get(ctx, id)
	if err != nil || bot == nil {
		return zero, http.StatusNotFound
	}
	if !bot.ValidOwner() || bot.ID() != id || bot.Status() != entities.SlackBotStatusActive || slackbot.IsWorkerSecret(bot.BotTokenSecretName()) || !p.Matches(ctx) {
		return zero, http.StatusForbidden
	}
	g := workerCredentialGrant{principal: p, revision: bot.Revision(), controller: wc, scope: bot.Scope(), id: id, secret: bot.BotTokenSecretName(), settings: bot.SettingsSecretID(), created: bot.CreatedAt(), updated: bot.UpdatedAt()}
	switch g.scope {
	case entities.ScopeUser:
		if bot.TeamID() != "" {
			return zero, http.StatusForbidden
		}
		g.owner = bot.UserID()
	case entities.ScopeTeam:
		g.owner = bot.TeamID()
	}
	if g.owner == "" {
		return zero, http.StatusForbidden
	}
	switch {
	case g.settings != "":
		g.appKey, g.botKey = bot.SettingsAppTokenKey(), bot.SettingsBotTokenKey()
	case g.secret != "":
		if !wc.slackConnection.Allows(bot) {
			return zero, http.StatusForbidden
		}
		g.appKey, g.botKey = bot.AppTokenSecretKey(), bot.BotTokenSecretKey()
	default:
		return zero, http.StatusNoContent
	}
	if g.appKey == g.botKey {
		return zero, http.StatusForbidden
	}
	return g, http.StatusOK
}

func (wc *WorkerControlController) GetSlackBotCredentials(c echo.Context) error {
	g, status := wc.issueCredentialGrant(c.Request().Context(), c.Param("id"))
	if status != http.StatusOK {
		return c.NoContent(status)
	}
	return wc.readWorkerCredentials(c, g)
}

func (wc *WorkerControlController) readWorkerCredentials(c echo.Context, g workerCredentialGrant) error {
	ctx := c.Request().Context()
	if g.controller != wc || !g.principal.Matches(ctx) || c.Param("id") != g.id {
		return c.NoContent(http.StatusForbidden)
	}
	resolve := func(key string) (string, error) {
		if g.settings != "" {
			return wc.slackTokens.GetSettingsSecretValue(ctx, g.owner, g.settings, key)
		}
		return wc.slackTokens.GetBotToken(ctx, g.secret, key)
	}
	app, err := resolve(g.appKey)
	if err != nil || !g.principal.Matches(ctx) {
		return c.NoContent(http.StatusBadGateway)
	}
	bot, err := resolve(g.botKey)
	if err != nil {
		return c.NoContent(http.StatusBadGateway)
	}
	// Re-read before disclosure. A pause, owner change, deletion, recreation or
	// reference change during resolution invalidates both values.
	current, status := wc.issueCredentialGrant(ctx, c.Param("id"))
	if status != http.StatusOK || current != g {
		return c.NoContent(http.StatusForbidden)
	}
	return c.JSON(http.StatusOK, map[string]string{"app_token": app, "bot_token": bot})
}

func (wc *WorkerControlController) WithSlackConnection(c slackbot.Connection) *WorkerControlController {
	wc.slackConnection = c
	return wc
}
