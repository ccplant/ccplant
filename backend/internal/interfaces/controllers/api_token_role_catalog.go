package controllers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	apitoken "github.com/takutakahashi/agentapi-proxy/internal/usecases/api_token"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func (c *APITokenController) GetRoleCatalog(ctx echo.Context) error {
	requestCtx := ctx.Request().Context()
	target := auth.SystemSettingsTarget{Scope: authzscope.SystemScope(), Namespace: c.roleCatalogNamespace}
	if _, ok := auth.AuthorizeAPITokenRoleCatalog(requestCtx, entities.PermissionSystemSettingsRead, target); !ok {
		return echo.ErrForbidden
	}
	doc, err := c.roleCatalog.Load(requestCtx)
	if err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to load API token role catalog").SetInternal(err)
	}
	permissions, err := apitoken.RoleCatalogPermissions()
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load API token permissions").SetInternal(err)
	}
	return ctx.JSON(http.StatusOK, struct {
		apitoken.RoleCatalogDocument
		BuiltInRoles []entities.APITokenRoleDefinition `json:"built_in_roles"`
		Permissions  []entities.Permission             `json:"permissions"`
	}{doc, entities.APITokenRoleDefinitions(), permissions})
}

func (c *APITokenController) PutRoleCatalog(ctx echo.Context) error {
	req := ctx.Request()
	requestCtx := req.Context()
	target := auth.SystemSettingsTarget{Scope: authzscope.SystemScope(), Namespace: c.roleCatalogNamespace}
	grant, ok := auth.AuthorizeAPITokenRoleCatalog(requestCtx, entities.PermissionSystemSettingsUpdate, target)
	if !ok {
		return echo.ErrForbidden
	}
	decoder := json.NewDecoder(http.MaxBytesReader(ctx.Response(), req.Body, apitoken.MaxRoleCatalogBytes))
	decoder.DisallowUnknownFields()
	var doc apitoken.RoleCatalogDocument
	if err := decoder.Decode(&doc); err != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid API token role catalog")
	}
	if !grant.Matches(requestCtx, entities.PermissionSystemSettingsUpdate, target) {
		return echo.ErrForbidden
	}
	saved, err := c.roleCatalog.Save(requestCtx, doc)
	switch {
	case errors.Is(err, apitoken.ErrRoleCatalogConflict):
		return echo.NewHTTPError(http.StatusConflict, "role catalog changed; reload before saving")
	case errors.Is(err, apitoken.ErrInvalidRoleCatalog):
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	case err != nil:
		return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to save API token role catalog").SetInternal(err)
	}
	return ctx.JSON(http.StatusOK, saved)
}
