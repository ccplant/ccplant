package app

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/controllers"
	apitoken "github.com/takutakahashi/agentapi-proxy/internal/usecases/api_token"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func (s *Server) prepareProfileAPIRoles(ctx context.Context, id, userID string, teams []string, req *entities.StartRequest) error {
	if auth.IsSessionRoleCapability(req.ProfileAPIRoleCapability) {
		return nil
	}
	actor, _ := auth.AuthenticatedPrincipalFromContext(ctx)
	if len(req.ProfileAPITokenRoles) == 0 {
		if actor.UsesSessionAPIRoles() {
			return echo.NewHTTPError(http.StatusForbidden, "choose API roles when launching or reloading from a restricted session")
		}
		return nil
	}
	resolve := s.apiTokenRoleCatalog.SessionPermissions
	if controllers.WebhookProfileRolesAuthorized(ctx, id, userID, req) {
		resolve = s.apiTokenRoleCatalog.WebhookSessionPermissions
	}
	permissions, err := resolve(ctx, req.ProfileAPITokenRoles)
	switch {
	case errors.Is(err, auth.ErrAPITokenDenied):
		return echo.NewHTTPError(http.StatusForbidden, "session API role delegation denied")
	case errors.Is(err, apitoken.ErrUnknownAPITokenRole), errors.Is(err, apitoken.ErrInvalidRoleCatalog):
		return echo.NewHTTPError(http.StatusUnprocessableEntity, err.Error())
	case err != nil:
		return echo.NewHTTPError(http.StatusServiceUnavailable, "session API roles unavailable").SetInternal(err)
	}
	claims := auth.SessionRoleCapability{
		SessionID: id, Permissions: permissions,
	}
	if req.Scope == entities.ScopeTeam {
		claims.TeamID = req.TeamID
	} else {
		if actor.StorageIdentity().UserID != userID {
			return echo.NewHTTPError(http.StatusForbidden, "session API roles require the personal session owner")
		}
		for _, team := range req.ProfileAuthorizedTeamIDs {
			if !slices.Contains(teams, team) {
				return echo.NewHTTPError(http.StatusForbidden, "session API role team scope denied")
			}
		}
		claims.UserID = userID
		claims.Teams = req.ProfileAuthorizedTeamIDs
	}
	signed, err := auth.SignSessionRoleCapability(s.GetConfig().KubernetesSession.ProvisionerToken, claims)
	if err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "session API roles are unavailable").SetInternal(err)
	}
	req.ProfileAPIRoleCapability = signed
	return nil
}

func requireProfileRoleSettings(expected string, settings *sessionsettings.SessionSettings) error {
	if expected != "" && (settings == nil || settings.AuthorizedTeamCapabilityToken != expected) {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "session manager does not support profile API roles")
	}
	return nil
}
