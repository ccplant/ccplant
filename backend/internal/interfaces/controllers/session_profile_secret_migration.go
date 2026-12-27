package controllers

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/modelprovider"
)

func (c *SessionProfileController) migrateProfileCompatibleAPI(ctx context.Context, user *entities.User, profile *entities.SessionProfile, config *entities.SessionProfileConfig, req UpdateSessionProfileRequest) error {
	owner := profile.UserID()
	if profile.Scope() == entities.ScopeTeam {
		owner = profile.TeamID()
	}
	if team := config.SettingsTeamID(); team != "" && team != owner {
		return echo.NewHTTPError(http.StatusBadRequest, "compatible API migration requires the profile's own settings scope")
	}
	if !(&SettingsController{}).canModify(user, owner) {
		return echo.NewHTTPError(http.StatusForbidden, "access denied to destination settings")
	}
	appender, ok := c.settingsRepo.(repositories.SettingsSecretAppender)
	if !ok {
		return echo.NewHTTPError(http.StatusInternalServerError, "settings secret storage unavailable")
	}

	previous := profile.Config()
	references := config.EffectiveCompatibleAPISecretIDs()
	if references == nil {
		references = make(map[string]string)
	}
	priorReferences := previous.EffectiveCompatibleAPISecretIDs()
	params := config.Params()
	additions := make([]entities.SecretSetting, 0, len(req.MigrateCompatibleAPI))
	for _, agent := range req.MigrateCompatibleAPI {
		var connection *modelprovider.Connection
		var setConnection func(*modelprovider.Connection)
		switch agent {
		case "codex":
			if params != nil && params.CodexAuthMode == "openai_compatible" && len(req.Config.CodexConnection) == 0 {
				connection, setConnection = previous.CodexConnection(), config.SetCodexConnection
			}
		case "claude":
			if params != nil && params.ClaudeAuthMode == "anthropic_compatible" && len(req.Config.ClaudeConnection) == 0 {
				connection, setConnection = previous.ClaudeConnection(), config.SetClaudeConnection
			}
		case "pi":
			if len(req.Config.PiConnection) == 0 {
				connection, setConnection = previous.PiConnection(), config.SetPiConnection
			}
		default:
			return echo.NewHTTPError(http.StatusBadRequest, "invalid compatible API migration provider")
		}
		if connection == nil || !connection.Compatible() || connection.Authentication != "api_key" ||
			strings.TrimSpace(connection.APIKey) == "" || priorReferences[agent] != "" || references[agent] != "" {
			return echo.NewHTTPError(http.StatusBadRequest, fmt.Sprintf("no saved %s API key connection is available for migration", agent))
		}
		values := map[string]string{"base_url": connection.BaseURL, "api_key": connection.APIKey}
		if connection.EndpointPath != "" {
			values[agent+"_endpoint_path"] = connection.EndpointPath
		}
		if _, err := modelprovider.ApplyCompatibleAPISecret(values, agent, connection); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		if err := validateSecretSetting(values, nil); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		// A retry after the settings write reuses the same secret for this profile revision.
		id := uuid.NewSHA1(uuid.NameSpaceURL, []byte(fmt.Sprintf("ccplant:profile:%s:%d:%s", profile.ID(), profile.Version(), agent)))
		now := time.Now().UTC()
		secretID := "sec_" + strings.ReplaceAll(id.String(), "-", "")
		secretName := strings.TrimSpace(req.MigrationSecretNames[agent])
		if secretName == "" {
			secretName = profile.Name() + " · " + agent + " 互換 API"
		}
		additions = append(additions, entities.SecretSetting{
			ID: secretID, Name: secretName,
			Tags: []string{modelprovider.CompatibleAPISecretTag}, Values: values, Version: 1, CreatedAt: now, UpdatedAt: now,
		})
		references[agent] = secretID
		// Routing and credentials now come from the secret; keep model options.
		connection.BaseURL, connection.APIKey, connection.EndpointPath = "", "", ""
		connection.HasAPIKey = false
		setConnection(connection)
	}
	grants := make([]auth.SettingsSecretGrant, len(additions))
	for i, item := range additions {
		grant, allowed := auth.AuthorizeSettingsSecret(ctx, owner, item.ID, entities.PermissionSettingsSecretCreate)
		if !allowed || !auth.AuthorizeProfileSettingsSecrets(ctx, profile, *config) {
			return echo.NewHTTPError(http.StatusForbidden, "settings secret creation denied")
		}
		if _, allowed = auth.AuthorizeSettingsSecret(ctx, owner, item.ID, entities.PermissionSettingsSecretUse); !allowed {
			return echo.NewHTTPError(http.StatusForbidden, "settings secret use denied")
		}
		grants[i] = grant
	}
	if err := appender.AppendSettingsSecrets(ctx, owner, additions, grants); err != nil {
		return echo.NewHTTPError(http.StatusConflict, "could not save migrated settings secrets; reload and try again")
	}
	config.SetCompatibleAPISecretIDs(references)
	return nil
}
