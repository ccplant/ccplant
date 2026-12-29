package controllers

import (
	"context"
	"errors"
	"fmt"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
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

// bindProfileInputs stages one scoped Secret per inline input before the
// versioned profile write. Existing mappings are retained only for unchanged
// values in the same scope.
func (c *SessionProfileController) bindProfileInputs(ctx context.Context, p *entities.SessionProfile, cfg *entities.SessionProfileConfig, requested []entities.SecretBinding, version int) error {
	previous := p.Config()
	owner := entities.SlackPostingSettingsOwner(p, *cfg)
	if len(previous.SecretBindings) > 0 && owner != entities.SlackPostingSettingsOwner(p, previous) {
		return echo.ErrConflict
	}
	appender, ok := c.settingsRepo.(repositories.SettingsSecretAppender)
	if !ok && len(requested) == 0 && len(previous.SecretBindings) == 0 {
		return nil
	}
	if !ok {
		return echo.ErrForbidden
	}
	values := map[entities.SecretTarget]string{}
	for name, connection := range map[string]*modelprovider.Connection{"codex_api_key": cfg.CodexConnection(), "claude_api_key": cfg.ClaudeConnection(), "pi_api_key": cfg.PiConnection()} {
		if connection != nil && connection.APIKey != "" {
			values[entities.SecretTarget{Kind: "credential", Name: name}] = connection.APIKey
		}
	}
	for k, v := range cfg.Environment() {
		values[entities.SecretTarget{Kind: "env", Name: k}] = v
	}
	for _, f := range cfg.ProfileFiles() {
		if f.Content != "" && (f.Permissions == "" || f.Permissions == "0600" || f.Permissions == "0400") {
			values[entities.SecretTarget{Kind: "file", Name: f.Path}] = f.Content
		}
	}
	if servers := cfg.MCPServers(); servers != nil {
		for name, m := range servers.Servers() {
			for k, v := range m.Env() {
				values[entities.SecretTarget{Kind: "mcp_env", Server: name, Name: k}] = v
			}
			for k, v := range m.Headers() {
				values[entities.SecretTarget{Kind: "mcp_header", Server: name, Name: k}] = v
			}
		}
	}
	if len(values) == 0 && len(requested) == 0 {
		return nil
	}
	stored, err := c.settingsRepo.FindByName(settingsaccess.Profile(ctx, owner), owner)
	if errors.Is(err, repositories.ErrSettingsNotFound) {
		stored = entities.NewSettings(owner)
	} else if err != nil || stored == nil {
		return echo.ErrConflict
	}
	cfg.SecretBindings = nil
	for _, b := range requested {
		if _, ok := auth.AuthorizeSettingsSecret(ctx, owner, b.SecretID, entities.PermissionSettingsSecretUse); !ok {
			return echo.ErrForbidden
		}
		if _, ok := stored.SecretValue(b.SecretKeyRef); !ok {
			return echo.ErrBadRequest
		}
		delete(values, b.SecretTarget)
		cfg.SecretBindings = append(cfg.SecretBindings, b)
	}
	if err := cfg.ResolveProfileBindings(stored); err != nil {
		return echo.ErrBadRequest
	}
	for _, b := range previous.SecretBindings {
		if value, exists := values[b.SecretTarget]; exists {
			if old, found := stored.SecretValue(b.SecretKeyRef); found && old == value {
				cfg.SecretBindings = append(cfg.SecretBindings, b)
				delete(values, b.SecretTarget)
			}
		}
	}
	// Never copy personal inline data into team settings when the profile
	// merely selects that team for its runtime settings.
	ownScope := p.UserID()
	if p.Scope() == entities.ScopeTeam {
		ownScope = p.TeamID()
	}
	if len(values) > 0 && owner != ownScope {
		return echo.NewHTTPError(http.StatusConflict, "select a Secret in the target scope before changing settings scope")
	}
	var additions []entities.SecretSetting
	var grants []auth.SettingsSecretGrant
	for target, value := range values {
		if value == "" {
			continue
		}
		seed := fmt.Sprintf("%q/%q/%d/%q/%q/%q", owner, p.ID(), version, target.Kind, target.Server, target.Name)
		id := "sec_" + strings.ReplaceAll(uuid.NewSHA1(uuid.NameSpaceOID, []byte(seed)).String(), "-", "")
		grant, allowed := auth.AuthorizeSettingsSecret(ctx, owner, id, entities.PermissionSettingsSecretCreate)
		if !allowed {
			return echo.ErrForbidden
		}
		if _, allowed = auth.AuthorizeSettingsSecret(ctx, owner, id, entities.PermissionSettingsSecretUse); !allowed {
			return echo.ErrForbidden
		}
		now := time.Now().UTC()
		additions = append(additions, entities.SecretSetting{ID: id, Name: p.Name() + " · " + target.Server + " " + target.Kind + " " + target.Name, Values: map[string]string{"value": value}, Version: 1, CreatedAt: now, UpdatedAt: now})
		grants = append(grants, grant)
		cfg.SecretBindings = append(cfg.SecretBindings, entities.SecretBinding{SecretTarget: target, SecretKeyRef: entities.SecretKeyRef{SecretID: id, Key: "value"}})
	}
	if len(additions) > 0 {
		if err := appender.AppendSettingsSecrets(ctx, owner, additions, grants); err != nil {
			return echo.ErrConflict
		}
	}
	return nil
}
