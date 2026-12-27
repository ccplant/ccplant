package controllers

import (
	"context"
	"errors"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/urlutil"
)

func (c *SettingsController) authorizedResponse(ctx context.Context, s *entities.Settings) *SettingsResponse {
	response := c.toResponse(s)
	actor, ok := auth.AuthenticatedPrincipalFromContext(ctx)
	if !ok || actor.StorageIdentity().UserID != s.Name() {
		response.SlackUserID = ""
		response.NotificationChannels = nil
	}
	if grant, ok := auth.AuthorizeSlackIdentity[auth.SlackRead](ctx, s); ok && grant.Matches(ctx, s) {
		response.SlackIdentity = s.SlackIdentity()
		response.SlackHomeChannelEnabled = s.SlackHomeChannelEnabled()
	}
	return response
}

func (c *SettingsController) GetSlackIdentity(ctx echo.Context) error {
	name := urlutil.DecodeSlashParam(ctx.Param("name"))
	request := ctx.Request().Context()
	if _, ok := auth.AuthorizeSlackIdentity[auth.SlackRead](request, entities.NewSettings(name)); !ok {
		return echo.ErrForbidden
	}
	settings, err := c.repo.FindByName(settingsaccess.Slack(request, name), name)
	if err != nil || settings.Name() != name {
		return echo.ErrNotFound
	}
	result := c.authorizedResponse(request, settings)
	return ctx.JSON(http.StatusOK, map[string]any{"slack_identity": result.SlackIdentity, "slack_home_channel_enabled": result.SlackHomeChannelEnabled})
}

// This route accepts identity changes only. It never updates notification
// preferences or sends a notification to Slack.
func (c *SettingsController) PutSlackIdentity(ctx echo.Context) error {
	request := ctx.Request().Context()
	name := urlutil.DecodeSlashParam(ctx.Param("name"))
	if _, ok := auth.AuthorizeSlackIdentity[auth.SlackLink](request, entities.NewSettings(name)); !ok {
		return echo.ErrForbidden
	}
	var req UpdateSettingsRequest
	if err := ctx.Bind(&req); err != nil || req.SlackIdentity == nil && req.SlackHomeChannelEnabled == nil {
		return echo.ErrBadRequest
	}
	settings, err := c.repo.FindByName(settingsaccess.Slack(request, name), name)
	if errors.Is(err, repositories.ErrSettingsNotFound) {
		settings = entities.NewSettings(name)
	} else if err != nil {
		return echo.ErrInternalServerError
	}
	grant, ok := auth.AuthorizeSlackIdentity[auth.SlackLink](request, settings)
	if !ok || settings.Name() != name {
		return echo.ErrForbidden
	}
	if err := c.applySlackIdentity(ctx, settings, req); err != nil {
		return err
	}
	if err := c.saveSlackLink(request, settings, grant); err != nil {
		return err
	}
	return ctx.NoContent(http.StatusNoContent)
}

func (c *SettingsController) saveSlackLink(ctx context.Context, s *entities.Settings, g auth.SlackIdentityGrant[auth.SlackLink]) error {
	change, ok := auth.BindSlackLink(ctx, g, s)
	if !ok {
		return echo.ErrForbidden
	}
	return c.commitSlack(ctx, s, change)
}
func (c *SettingsController) unlinkSlack(ctx context.Context, s *entities.Settings) error {
	grant, ok := auth.AuthorizeSlackIdentity[auth.SlackUnlink](ctx, s)
	if !ok {
		return echo.ErrForbidden
	}
	change, ok := auth.BindSlackUnlink(ctx, grant, s)
	if !ok {
		return echo.ErrForbidden
	}
	s.SetSlackIdentity(nil)
	s.SetSlackChallenge(nil)
	return c.commitSlack(ctx, s, change)
}
func (c *SettingsController) commitSlack(ctx context.Context, s *entities.Settings, change auth.SlackIdentityMutation) error {
	writer, ok := c.repo.(repositories.SlackIdentityWriter)
	if !ok {
		return echo.ErrServiceUnavailable
	}
	if err := writer.SaveSlackIdentity(ctx, s, change); err != nil {
		if errors.Is(err, repositories.ErrSlackIdentityConflict) {
			return echo.ErrConflict
		}
		return echo.ErrInternalServerError
	}
	return nil
}
