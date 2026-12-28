package controllers

import (
	"context"
	"errors"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	apitoken "github.com/takutakahashi/agentapi-proxy/internal/usecases/api_token"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

func (c *SessionProfileController) WithRoleCatalog(catalog *apitoken.RoleCatalog) *SessionProfileController {
	c.roleCatalog = catalog
	return c
}

func (c *SessionProfileController) validateAPITokenRoles(ctx context.Context, config entities.SessionProfileConfig) error {
	_, err := c.roleCatalog.SessionPermissions(ctx, config.APITokenRoles())
	switch {
	case errors.Is(err, auth.ErrAPITokenDenied):
		return echo.NewHTTPError(http.StatusForbidden, "session API role delegation denied")
	case errors.Is(err, apitoken.ErrUnknownAPITokenRole), errors.Is(err, apitoken.ErrInvalidRoleCatalog):
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	case err != nil:
		return echo.NewHTTPError(http.StatusServiceUnavailable, "session API roles unavailable").SetInternal(err)
	default:
		return nil
	}
}
