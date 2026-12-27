package controllers

import (
	"context"
	"errors"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/personal_api_key"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

type GetOrCreatePersonalAPIKeyUseCase interface {
	Read(context.Context, auth.PersonalAPIKeyReadGrant) (personal_api_key.Metadata, error)
	Issue(context.Context, auth.PersonalAPIKeyIssueGrant) (*entities.PersonalAPIKey, error)
	Revoke(context.Context, auth.PersonalAPIKeyRevokeGrant) error
}

type PersonalAPIKeyController struct {
	keys GetOrCreatePersonalAPIKeyUseCase
}

func NewPersonalAPIKeyController(keys GetOrCreatePersonalAPIKeyUseCase) *PersonalAPIKeyController {
	return &PersonalAPIKeyController{keys: keys}
}

func (c *PersonalAPIKeyController) GetOrCreatePersonalAPIKey(ctx echo.Context) error {
	grant, err := authorizePersonalAPIKey(ctx, auth.AuthorizePersonalAPIKeyIssue)
	if err != nil {
		return err
	}
	key, err := c.keys.Issue(ctx.Request().Context(), grant)
	if err != nil {
		return personalAPIKeyHTTPError(err)
	}
	return ctx.JSON(http.StatusOK, map[string]any{
		"user_id":    key.UserID(),
		"api_key":    key.APIKey(),
		"created_at": key.CreatedAt(),
		"updated_at": key.UpdatedAt(),
	})
}

func (c *PersonalAPIKeyController) GetPersonalAPIKeyMetadata(ctx echo.Context) error {
	grant, err := authorizePersonalAPIKey(ctx, auth.AuthorizePersonalAPIKeyRead)
	if err != nil {
		return err
	}
	metadata, err := c.keys.Read(ctx.Request().Context(), grant)
	if err != nil {
		return personalAPIKeyHTTPError(err)
	}
	return ctx.JSON(http.StatusOK, metadata)
}

func (c *PersonalAPIKeyController) RevokePersonalAPIKey(ctx echo.Context) error {
	grant, err := authorizePersonalAPIKey(ctx, auth.AuthorizePersonalAPIKeyRevoke)
	if err != nil {
		return err
	}
	if err := c.keys.Revoke(ctx.Request().Context(), grant); err != nil {
		return personalAPIKeyHTTPError(err)
	}
	return ctx.NoContent(http.StatusNoContent)
}

func authorizePersonalAPIKey[T any](ctx echo.Context, authorize func(context.Context) (T, bool)) (T, error) {
	var empty T
	setSensitiveResponseHeaders(ctx)
	request := ctx.Request().Context()
	if _, ok := auth.AuthenticatedPrincipalFromContext(request); !ok {
		return empty, echo.NewHTTPError(http.StatusUnauthorized, "authentication required")
	}
	grant, ok := authorize(request)
	if !ok {
		return empty, echo.NewHTTPError(http.StatusForbidden, "insufficient permissions")
	}
	return grant, nil
}

func personalAPIKeyHTTPError(err error) error {
	switch {
	case errors.Is(err, personal_api_key.ErrInvalidGrant):
		return echo.NewHTTPError(http.StatusForbidden, "insufficient permissions")
	case errors.Is(err, entities.ErrPersonalAPIKeyConflict):
		return echo.NewHTTPError(http.StatusConflict, "personal API key changed concurrently")
	case errors.Is(err, entities.ErrPersonalAPIKeyNotFound):
		return echo.NewHTTPError(http.StatusNotFound, "personal API key not found")
	default:
		return echo.NewHTTPError(http.StatusInternalServerError, "personal API key operation failed")
	}
}

func setSensitiveResponseHeaders(ctx echo.Context) {
	ctx.Response().Header().Set("Cache-Control", "no-store, private")
	ctx.Response().Header().Set("Pragma", "no-cache")
}
