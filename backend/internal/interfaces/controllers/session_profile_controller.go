package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	apitoken "github.com/takutakahashi/agentapi-proxy/internal/usecases/api_token"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
	"github.com/takutakahashi/agentapi-proxy/pkg/agentpolicy"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"github.com/takutakahashi/agentapi-proxy/pkg/modelprovider"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"golang.org/x/sync/errgroup"
)

// SessionProfileController handles session profile CRUD endpoints
type SessionProfileController struct {
	postingBots     repositories.SlackBotRepository
	sandboxPolicies repositories.SandboxPolicyRepository
	repo            repositories.SessionProfileRepository
	settingsRepo    repositories.SettingsRepository
	roleCatalog     *apitoken.RoleCatalog
}

// NewSessionProfileController creates a new SessionProfileController
func NewSessionProfileController(repo repositories.SessionProfileRepository, settingsRepo repositories.SettingsRepository) *SessionProfileController {
	return &SessionProfileController{repo: repo, settingsRepo: settingsRepo}
}

// GetName returns the name of this controller for logging
func (c *SessionProfileController) GetName() string {
	return "SessionProfileController"
}

// --- Request / Response types ---

// SessionProfileConfigRequest represents session profile config in requests
type SessionProfileConfigRequest struct {
	SecretBindings         []entities.SecretBinding      `json:"secret_bindings,omitempty"`
	SettingsTeamID         string                        `json:"settings_team_id,omitempty"`
	CodexConnection        json.RawMessage               `json:"codex_connection,omitempty"`
	ClaudeConnection       json.RawMessage               `json:"claude_connection,omitempty"`
	PiConnection           json.RawMessage               `json:"pi_connection,omitempty"`
	RemoveEnvironmentKeys  []string                      `json:"remove_environment_keys,omitempty"`
	Environment            map[string]string             `json:"environment,omitempty"`
	Tags                   map[string]string             `json:"tags,omitempty"`
	Pool                   string                        `json:"pool,omitempty"`
	InitialMessageTemplate string                        `json:"initial_message_template,omitempty"`
	ReuseMessageTemplate   string                        `json:"reuse_message_template,omitempty"`
	CommandWrapperTemplate string                        `json:"command_wrapper_template,omitempty"`
	SystemPrompt           string                        `json:"system_prompt,omitempty"`
	SystemPromptMode       string                        `json:"system_prompt_mode,omitempty"`
	Params                 *entities.SessionParams       `json:"params,omitempty"`
	ReuseSession           bool                          `json:"reuse_session,omitempty"`
	SandboxPolicyID        string                        `json:"sandbox_policy_id,omitempty"`
	SessionTTL             string                        `json:"session_ttl,omitempty"`
	UnsyncedFilePaths      []string                      `json:"unsynced_file_paths,omitempty"`
	SourceSessionProfileID string                        `json:"source_session_profile_id,omitempty"`
	CompatibleAPISecretID  *string                       `json:"compatible_api_secret_id,omitempty"`
	CompatibleAPISecretIDs map[string]string             `json:"compatible_api_secret_ids,omitempty"`
	SecretKeys             map[string][]string           `json:"secret_keys,omitempty"`
	SecretIDs              []string                      `json:"secret_ids,omitempty"`
	AuthorizedTeamIDs      []string                      `json:"authorized_team_ids,omitempty"`
	APITokenRoles          []string                      `json:"api_token_roles,omitempty"`
	SlackPosting           *entities.SlackPostingPolicy  `json:"slack_posting,omitempty"`
	GitHubRepositories     []string                      `json:"github_repositories,omitempty"`
	Skills                 []string                      `json:"skills,omitempty"`
	PiPackages             []string                      `json:"pi_packages,omitempty"`
	Files                  []entities.ProfileFile        `json:"files,omitempty"`
	Repositories           []entities.ProfileRepository  `json:"repositories,omitempty"`
	MCPServers             map[string]*MCPServerRequest  `json:"mcp_servers,omitempty"`
	SessionState           *entities.SessionStateConfig  `json:"session_state,omitempty"`
	PolicyYAML             string                        `json:"policy_yaml,omitempty"`
	ACPCapabilities        *entities.ACPCapabilityConfig `json:"acp_capabilities,omitempty"`
}

// CreateSessionProfileRequest is the request body for creating a session profile
type CreateSessionProfileRequest struct {
	Name                 string                      `json:"name"`
	Description          string                      `json:"description,omitempty"`
	Scope                entities.ResourceScope      `json:"scope,omitempty"`
	TeamID               string                      `json:"team_id,omitempty"`
	IsDefault            bool                        `json:"is_default,omitempty"`
	SelectorTags         map[string]string           `json:"selector_tags,omitempty"`
	SelectorRepositories []string                    `json:"selector_repositories,omitempty"`
	Config               SessionProfileConfigRequest `json:"config"`
}

// UpdateSessionProfileRequest is the request body for updating a session profile
type UpdateSessionProfileRequest struct {
	Name                 *string                      `json:"name,omitempty"`
	Description          *string                      `json:"description,omitempty"`
	IsDefault            *bool                        `json:"is_default,omitempty"`
	SelectorTags         map[string]string            `json:"selector_tags,omitempty"`
	SelectorRepositories *[]string                    `json:"selector_repositories,omitempty"`
	Config               *SessionProfileConfigRequest `json:"config,omitempty"`
	MigrateCompatibleAPI []string                     `json:"migrate_compatible_api,omitempty"`
	MigrationBaseVersion int                          `json:"migration_base_version,omitempty"`
	MigrationSecretNames map[string]string            `json:"migration_secret_names,omitempty"`
}

// SessionProfileResponse is the response for a session profile
type SessionProfileResponse struct {
	ID                   string                       `json:"id"`
	Version              int                          `json:"version"`
	Name                 string                       `json:"name"`
	Description          string                       `json:"description,omitempty"`
	UserID               string                       `json:"user_id"`
	Scope                entities.ResourceScope       `json:"scope,omitempty"`
	TeamID               string                       `json:"team_id,omitempty"`
	IsDefault            bool                         `json:"is_default,omitempty"`
	SelectorTags         map[string]string            `json:"selector_tags,omitempty"`
	SelectorRepositories []string                     `json:"selector_repositories,omitempty"`
	Config               SessionProfileConfigResponse `json:"config"`
	CreatedAt            string                       `json:"created_at"`
	UpdatedAt            string                       `json:"updated_at"`
	PersonalEnabled      bool                         `json:"personal_enabled,omitempty"`
}

// RollbackSessionProfileRequest selects a retained revision to restore.
type RollbackSessionProfileRequest struct {
	Version int `json:"version"`
}

// SessionProfileConfigResponse represents session profile config in responses
type SessionProfileConfigResponse struct {
	SecretBindings         []entities.SecretBinding             `json:"secret_bindings,omitempty"`
	SettingsTeamID         string                               `json:"settings_team_id,omitempty"`
	CodexConnection        *modelprovider.Connection            `json:"codex_connection,omitempty"`
	ClaudeConnection       *modelprovider.Connection            `json:"claude_connection,omitempty"`
	PiConnection           *modelprovider.Connection            `json:"pi_connection,omitempty"`
	EnvironmentKeys        []string                             `json:"environment_keys,omitempty"`
	Tags                   map[string]string                    `json:"tags,omitempty"`
	Pool                   string                               `json:"pool,omitempty"`
	InitialMessageTemplate string                               `json:"initial_message_template,omitempty"`
	ReuseMessageTemplate   string                               `json:"reuse_message_template,omitempty"`
	CommandWrapperTemplate string                               `json:"command_wrapper_template,omitempty"`
	SystemPrompt           string                               `json:"system_prompt,omitempty"`
	SystemPromptMode       string                               `json:"system_prompt_mode,omitempty"`
	Params                 *entities.SessionParams              `json:"params,omitempty"`
	ReuseSession           bool                                 `json:"reuse_session,omitempty"`
	SandboxPolicyID        string                               `json:"sandbox_policy_id,omitempty"`
	SessionTTL             string                               `json:"session_ttl,omitempty"`
	UnsyncedFilePaths      []string                             `json:"unsynced_file_paths,omitempty"`
	SourceSessionProfileID string                               `json:"source_session_profile_id,omitempty"`
	CompatibleAPISecretID  string                               `json:"compatible_api_secret_id,omitempty"`
	CompatibleAPISecretIDs map[string]string                    `json:"compatible_api_secret_ids,omitempty"`
	SecretKeys             map[string][]string                  `json:"secret_keys,omitempty"`
	SecretIDs              []string                             `json:"secret_ids,omitempty"`
	AuthorizedTeamIDs      []string                             `json:"authorized_team_ids,omitempty"`
	APITokenRoles          []string                             `json:"api_token_roles,omitempty"`
	SlackPosting           *entities.SlackPostingPolicy         `json:"slack_posting,omitempty"`
	GitHubRepositories     []string                             `json:"github_repositories,omitempty"`
	Skills                 []string                             `json:"skills,omitempty"`
	PiPackages             []string                             `json:"pi_packages,omitempty"`
	Files                  []ProfileFileResponse                `json:"files,omitempty"`
	Repositories           []entities.ProfileRepository         `json:"repositories,omitempty"`
	MCPServers             map[string]*ProfileMCPServerResponse `json:"mcp_servers,omitempty"`
	SessionState           *entities.SessionStateConfig         `json:"session_state,omitempty"`
	PolicyYAML             string                               `json:"policy_yaml,omitempty"`
	ACPCapabilities        *entities.ACPCapabilityConfig        `json:"acp_capabilities,omitempty"`
}

type ProfileFileResponse struct {
	Name        string `json:"name,omitempty"`
	Path        string `json:"path"`
	Permissions string `json:"permissions,omitempty"`
	HasContent  bool   `json:"has_content"`
}

type ProfileMCPServerResponse struct {
	Type       string   `json:"type"`
	URL        string   `json:"url,omitempty"`
	Command    string   `json:"command,omitempty"`
	Args       []string `json:"args,omitempty"`
	EnvKeys    []string `json:"env_keys,omitempty"`
	HeaderKeys []string `json:"header_keys,omitempty"`
}

// PreviewSessionProfileRequest is the request body for POST /session-profiles/preview
type PreviewSessionProfileRequest struct {
	Tags   map[string]string      `json:"tags,omitempty"`
	Scope  entities.ResourceScope `json:"scope,omitempty"`
	TeamID string                 `json:"team_id,omitempty"`
}

// --- Handlers ---

// CreateSessionProfile handles POST /session-profiles
func (c *SessionProfileController) CreateSessionProfile(ctx echo.Context) error {
	var req CreateSessionProfileRequest
	if err := ctx.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	if req.Name == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "name is required")
	}

	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "authentication required")
	}
	userID := string(user.ID())

	// Resolve scope
	resolvedScope, resolvedTeamID := auth.ResolveUserScope(user, string(req.Scope), req.TeamID)
	req.Scope = entities.ResourceScope(resolvedScope)
	req.TeamID = resolvedTeamID

	if req.Scope == entities.ScopeTeam && req.TeamID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "team_id is required when scope is 'team'")
	}

	profile := entities.NewSessionProfile(uuid.New().String(), req.Name, userID)
	profile.SetDescription(req.Description)
	profile.SetScope(req.Scope)
	profile.SetTeamID(req.TeamID)
	grant, allowed := auth.AuthorizeProfileCreate(ctx.Request().Context(), profile)
	if !allowed {
		return echo.NewHTTPError(http.StatusForbidden, "access denied")
	}
	profile.SetIsDefault(req.IsDefault)
	profile.SetSelectorTags(req.SelectorTags)
	profile.SetSelectorRepositories(req.SelectorRepositories)
	config := c.requestToConfig(req.Config)
	if err := c.validateAPITokenRoles(ctx.Request().Context(), config); err != nil {
		return err
	}
	if err := c.validateSourceSessionProfile(ctx.Request().Context(), user, profile, config); err != nil {
		return err
	}
	if err := validateProfileSettingsTeam(user, profile, config); err != nil {
		return err
	}
	if err := validateProfileAuthorizedTeams(ctx, profile, config); err != nil {
		return err
	}
	if err := c.validateProfileSecrets(ctx.Request().Context(), profile, config); err != nil {
		return err
	}
	if err := applyProfileConnections(&config, entities.NewSessionProfileConfig(), req.Config); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if err := validateSessionProfileConfig(config); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if !auth.AllowsGitHubReference(ctx.Request().Context(), nil, config.Params()) {
		return echo.ErrForbidden
	}
	profile.SetConfig(config)

	if err := c.checkPolicyAssignment(ctx, profile); err != nil {
		return err
	}
	if err := c.authorizePostingChange(ctx, profile, entities.NewSessionProfileConfig(), config); err != nil {
		return err
	}
	if err := c.bindProfileInputs(ctx.Request().Context(), profile, &config, req.Config.SecretBindings, 1); err != nil {
		return err
	}
	profile.SetConfig(config)
	if err := c.repo.Create(ctx.Request().Context(), profile, grant); err != nil {
		log.Printf("Failed to create session profile: %v", err)
		if errors.Is(err, repositories.ErrSessionProfileGraphConflict) {
			return echo.NewHTTPError(http.StatusConflict, "session profile graph changed; retry the create")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to create session profile")
	}

	return ctx.JSON(http.StatusCreated, c.toResponse(profile))
}

// ListSessionProfiles handles GET /session-profiles
func (c *SessionProfileController) ListSessionProfiles(ctx echo.Context) error {
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "authentication required")
	}
	grant, ok := auth.AuthorizeProfileCollection[auth.ProfileList](ctx.Request().Context())
	if !ok {
		return echo.NewHTTPError(http.StatusForbidden, "access denied")
	}
	userID := string(user.ID())

	scopeFilter := ctx.QueryParam("scope")
	teamIDFilter := ctx.QueryParam("team_id")
	scopeFilter, teamIDFilter = auth.ResolveUserScope(user, scopeFilter, teamIDFilter)

	var userTeamIDs []string
	if authzCtx := auth.GetAuthorizationContext(ctx); authzCtx != nil {
		userTeamIDs = authzCtx.TeamScope.Teams
	}

	filter := repositories.SessionProfileFilter{
		Scope:   entities.ResourceScope(scopeFilter),
		TeamID:  teamIDFilter,
		TeamIDs: userTeamIDs,
	}
	if scopeFilter != "team" && teamIDFilter == "" {
		filter.UserID = userID
		filter.Scope = entities.ScopeUser
	}

	requestCtx := ctx.Request().Context()
	includeTeamProfiles := scopeFilter != "team" && teamIDFilter == "" && len(userTeamIDs) > 0
	var profiles, teamProfiles []*entities.SessionProfile
	var settings *entities.Settings
	group, groupCtx := errgroup.WithContext(requestCtx)
	group.Go(func() error {
		var listErr error
		profiles, listErr = c.repo.List(groupCtx, filter)
		return listErr
	})
	if includeTeamProfiles {
		group.Go(func() error {
			var listErr error
			teamProfiles, listErr = c.repo.List(groupCtx, repositories.SessionProfileFilter{Scope: entities.ScopeTeam, TeamIDs: userTeamIDs})
			return listErr
		})
		if c.settingsRepo != nil {
			group.Go(func() error {
				// Settings are optional here: preserve the existing behavior where a
				// missing/unavailable preference record simply enables no team profiles.
				settings, _ = c.settingsRepo.FindByName(settingsaccess.Profile(groupCtx, userID), userID)
				return nil
			})
		}
	}
	if err := group.Wait(); err != nil {
		log.Printf("Failed to list session profiles: %v", err)
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to list session profiles")
	}
	// Personal sessions may explicitly use profiles owned by any team the user
	// belongs to. Keep the personal query separate so repository filters remain
	// simple AND filters, then append the accessible team profiles.
	enabledTeamProfileIDs := map[string]struct{}{}
	includeAvailableTeamProfiles := ctx.QueryParam("include_available_team_profiles") == "true"
	if includeTeamProfiles {
		if settings != nil {
			for _, id := range settings.EnabledTeamSessionProfileIDs() {
				enabledTeamProfileIDs[id] = struct{}{}
			}
		}
		for _, profile := range teamProfiles {
			if profile == nil {
				continue
			}
			_, enabled := enabledTeamProfileIDs[profile.ID()]
			if includeAvailableTeamProfiles || enabled {
				profiles = append(profiles, profile)
			}
		}
	}

	responses := make([]SessionProfileResponse, 0, len(profiles))
	for _, p := range profiles {
		if !grant.Allows(requestCtx, p) {
			continue
		}
		response := c.toResponse(p)
		if p.Scope() == entities.ScopeTeam {
			_, response.PersonalEnabled = enabledTeamProfileIDs[p.ID()]
		}
		responses = append(responses, response)
	}

	return ctx.JSON(http.StatusOK, map[string]interface{}{
		"session_profiles": responses,
	})
}

func listEnabledTeamSessionProfiles(
	ctx context.Context,
	profileRepo repositories.SessionProfileRepository,
	settingsRepo repositories.SettingsRepository,
	userID string,
	teamIDs []string,
) ([]*entities.SessionProfile, error) {
	if profileRepo == nil || settingsRepo == nil || userID == "" || len(teamIDs) == 0 {
		return nil, nil
	}
	exists, err := settingsRepo.Exists(settingsaccess.Profile(ctx, userID), userID)
	if err != nil || !exists {
		return nil, err
	}
	settings, err := settingsRepo.FindByName(settingsaccess.Profile(ctx, userID), userID)
	if err != nil || settings == nil {
		return nil, err
	}
	enabled := make(map[string]struct{})
	for _, id := range settings.EnabledTeamSessionProfileIDs() {
		enabled[id] = struct{}{}
	}
	if len(enabled) == 0 {
		return nil, nil
	}
	profiles, err := profileRepo.List(ctx, repositories.SessionProfileFilter{Scope: entities.ScopeTeam, TeamIDs: teamIDs})
	if err != nil {
		return nil, err
	}
	result := make([]*entities.SessionProfile, 0, len(profiles))
	for _, profile := range profiles {
		if _, ok := enabled[profile.ID()]; ok {
			result = append(result, profile)
		}
	}
	return result, nil
}

// PreviewSessionProfile handles POST /session-profiles/preview.
// It resolves the profile that /start would apply for the given tags without
// creating a session: selector_tags match, then settings default, then the
// profile-level default flag.
func (c *SessionProfileController) PreviewSessionProfile(ctx echo.Context) error {
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "authentication required")
	}
	grant, ok := auth.AuthorizeProfileCollection[auth.ProfilePreview](ctx.Request().Context())
	if !ok {
		return echo.NewHTTPError(http.StatusForbidden, "access denied")
	}
	userID := string(user.ID())

	var req PreviewSessionProfileRequest
	if err := ctx.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}

	resolvedScope, resolvedTeamID := auth.ResolveUserScope(user, string(req.Scope), req.TeamID)
	scope := entities.ResourceScope(resolvedScope)
	if scope == entities.ScopeTeam {
		authzCtx := auth.GetAuthorizationContext(ctx)
		if resolvedTeamID == "" || authzCtx == nil || !authzCtx.CanAccessTeam(resolvedTeamID) {
			return echo.NewHTTPError(http.StatusForbidden, "team access denied")
		}
	}

	var userTeamIDs []string
	if authzCtx := auth.GetAuthorizationContext(ctx); authzCtx != nil {
		userTeamIDs = authzCtx.TeamScope.Teams
	}

	filter := repositories.SessionProfileFilter{
		Scope:   scope,
		TeamID:  resolvedTeamID,
		TeamIDs: userTeamIDs,
	}
	if scope != entities.ScopeTeam || resolvedTeamID == "" {
		filter.UserID = userID
	}

	profiles, err := c.repo.List(ctx.Request().Context(), filter)
	if err != nil {
		log.Printf("Failed to list session profiles for preview: %v", err)
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to list session profiles")
	}
	if scope == entities.ScopeUser {
		teamProfiles, teamErr := listEnabledTeamSessionProfiles(ctx.Request().Context(), c.repo, c.settingsRepo, userID, userTeamIDs)
		if teamErr != nil {
			log.Printf("Failed to list enabled team session profiles for preview: %v", teamErr)
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to list session profiles")
		}
		profiles = append(profiles, teamProfiles...)
	}

	visible := make([]*entities.SessionProfile, 0, len(profiles))
	for _, profile := range profiles {
		if grant.Allows(ctx.Request().Context(), profile) {
			visible = append(visible, profile)
		}
	}
	profiles = visible
	if profile := selectSessionProfileByTags(profiles, req.Tags); profile != nil {
		return ctx.JSON(http.StatusOK, map[string]interface{}{
			"source":  "selector_tags",
			"profile": c.toResponse(profile),
		})
	}

	if c.settingsRepo != nil {
		settingsName := userID
		if scope == entities.ScopeTeam && resolvedTeamID != "" {
			settingsName = resolvedTeamID
		}
		settings, err := c.settingsRepo.FindByName(settingsaccess.Profile(ctx.Request().Context(), settingsName), settingsName)
		if err == nil && settings != nil && settings.DefaultSessionProfileID() != "" {
			defaultID := settings.DefaultSessionProfileID()
			for _, p := range profiles {
				if p.ID() == defaultID {
					return ctx.JSON(http.StatusOK, map[string]interface{}{
						"source":  "settings_default",
						"profile": c.toResponse(p),
					})
				}
			}
		}
	}

	for _, p := range profiles {
		if p.IsDefault() {
			return ctx.JSON(http.StatusOK, map[string]interface{}{
				"source":  "profile_default",
				"profile": c.toResponse(p),
			})
		}
	}

	return ctx.JSON(http.StatusOK, map[string]interface{}{
		"source":  "none",
		"profile": nil,
	})
}

// GetSessionProfile handles GET /session-profiles/:id
func (c *SessionProfileController) GetSessionProfile(ctx echo.Context) error {
	id := ctx.Param("id")
	if id == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "id is required")
	}

	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "authentication required")
	}

	grant, ok := auth.AuthorizeProfileRead[auth.ProfileDetail](ctx.Request().Context(), id)
	if !ok {
		return echo.NewHTTPError(http.StatusForbidden, "access denied")
	}
	profile, err := c.repo.Get(ctx.Request().Context(), id)
	if err != nil {
		if _, ok := err.(entities.ErrSessionProfileNotFound); ok {
			return echo.NewHTTPError(http.StatusNotFound, "session profile not found")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to get session profile")
	}

	if !grant.Allows(ctx.Request().Context(), profile) || !c.canAccess(ctx, user, profile) {
		return echo.NewHTTPError(http.StatusForbidden, "access denied")
	}

	return ctx.JSON(http.StatusOK, c.toResponse(profile))
}

// ListSessionProfileVersions handles GET /session-profiles/:id/versions.
func (c *SessionProfileController) ListSessionProfileVersions(ctx echo.Context) error {
	grant, ok := auth.AuthorizeProfileRead[auth.ProfileHistory](ctx.Request().Context(), ctx.Param("id"))
	if !ok {
		return echo.NewHTTPError(http.StatusForbidden, "access denied")
	}
	profile, user, err := c.authorizedProfile(ctx)
	if err != nil {
		return err
	}
	if !grant.Allows(ctx.Request().Context(), profile) || !c.canAccess(ctx, user, profile) {
		return echo.NewHTTPError(http.StatusForbidden, "access denied")
	}
	versionRepo, ok := c.repo.(repositories.SessionProfileVersionRepository)
	if !ok {
		return echo.NewHTTPError(http.StatusNotImplemented, "session profile versions are unavailable")
	}
	versions, err := versionRepo.ListVersions(ctx.Request().Context(), profile.ID())
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to list session profile versions")
	}
	if !auth.AllowsProfileHistory(ctx.Request().Context(), grant, profile, versions) {
		return echo.NewHTTPError(http.StatusForbidden, "access denied")
	}
	responses := make([]SessionProfileResponse, 0, len(versions))
	for _, version := range versions {
		responses = append(responses, c.toResponse(version))
	}
	return ctx.JSON(http.StatusOK, map[string]interface{}{"versions": responses})
}

// RollbackSessionProfile handles POST /session-profiles/:id/rollback.
func (c *SessionProfileController) RollbackSessionProfile(ctx echo.Context) error {
	profile, user, err := c.authorizedProfile(ctx)
	if err != nil {
		return err
	}
	var req RollbackSessionProfileRequest
	if err := ctx.Bind(&req); err != nil || req.Version < 1 {
		return echo.NewHTTPError(http.StatusBadRequest, "version must be a positive integer")
	}
	grant, allowed := auth.AuthorizeProfileRollback(ctx.Request().Context(), profile, req.Version)
	if !allowed {
		return echo.NewHTTPError(http.StatusForbidden, "access denied")
	}
	versionRepo, ok := c.repo.(repositories.SessionProfileVersionRepository)
	if !ok {
		return echo.NewHTTPError(http.StatusNotImplemented, "session profile versions are unavailable")
	}
	target, err := versionRepo.GetVersion(ctx.Request().Context(), profile.ID(), req.Version)
	if err != nil || target.Version() == profile.Version() {
		return echo.NewHTTPError(http.StatusNotFound, "session profile version not found")
	}
	target.SetOwnership(profile.Scope(), profile.UserID(), profile.TeamID())
	previousConfig, targetConfig := profile.Config(), target.Config()
	if err := c.validateAPITokenRoles(ctx.Request().Context(), targetConfig); err != nil {
		return err
	}
	if !auth.AllowsGitHubReference(ctx.Request().Context(), previousConfig.Params(), targetConfig.Params()) {
		return echo.ErrForbidden
	}
	if err := c.validateSourceSessionProfile(ctx.Request().Context(), user, target, targetConfig); err != nil {
		return err
	}
	if err := validateProfileSettingsTeam(user, target, targetConfig); err != nil {
		return err
	}
	if err := validateProfileAuthorizedTeams(ctx, target, targetConfig); err != nil {
		return err
	}
	if err := c.validateProfileSecrets(ctx.Request().Context(), target, targetConfig); err != nil {
		return err
	}
	if err := validateSessionProfileConfig(targetConfig); err != nil {
		return echo.NewHTTPError(http.StatusUnprocessableEntity, err.Error())
	}
	if err := c.checkPolicyAssignment(ctx, target); err != nil {
		return err
	}
	if err := c.authorizePostingChange(ctx, profile, previousConfig, targetConfig); err != nil {
		return err
	}
	rolled, err := versionRepo.Rollback(ctx.Request().Context(), profile.ID(), req.Version, grant)
	if err != nil {
		var notFound entities.ErrSessionProfileNotFound
		if errors.As(err, &notFound) {
			return echo.NewHTTPError(http.StatusNotFound, "session profile version not found")
		}
		if errors.Is(err, repositories.ErrSessionProfileGraphConflict) {
			return echo.NewHTTPError(http.StatusConflict, "session profile graph changed; retry the rollback")
		}
		log.Printf("Failed to roll back session profile %s to version %d: %v", profile.ID(), req.Version, err)
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to roll back session profile")
	}
	return ctx.JSON(http.StatusOK, c.toResponse(rolled))
}

func (c *SessionProfileController) authorizedProfile(ctx echo.Context) (*entities.SessionProfile, *entities.User, error) {
	id := ctx.Param("id")
	if id == "" {
		return nil, nil, echo.NewHTTPError(http.StatusBadRequest, "id is required")
	}
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return nil, nil, echo.NewHTTPError(http.StatusUnauthorized, "authentication required")
	}
	profile, err := c.repo.Get(ctx.Request().Context(), id)
	if err != nil {
		var notFound entities.ErrSessionProfileNotFound
		if errors.As(err, &notFound) {
			return nil, nil, echo.NewHTTPError(http.StatusNotFound, "session profile not found")
		}
		return nil, nil, echo.NewHTTPError(http.StatusInternalServerError, "failed to get session profile")
	}
	return profile, user, nil
}

// UpdateSessionProfile handles PUT /session-profiles/:id
func (c *SessionProfileController) UpdateSessionProfile(ctx echo.Context) error {
	id := ctx.Param("id")
	if id == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "id is required")
	}

	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "authentication required")
	}

	profile, err := c.repo.Get(ctx.Request().Context(), id)
	if err != nil {
		if _, ok := err.(entities.ErrSessionProfileNotFound); ok {
			return echo.NewHTTPError(http.StatusNotFound, "session profile not found")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to get session profile")
	}

	grant, allowed := auth.AuthorizeProfileUpdate(ctx.Request().Context(), profile)
	if !allowed {
		return echo.NewHTTPError(http.StatusForbidden, "access denied")
	}

	var req UpdateSessionProfileRequest
	if err := ctx.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	if len(req.MigrateCompatibleAPI) > 0 {
		if req.Config == nil {
			return echo.NewHTTPError(http.StatusBadRequest, "config is required for compatible API migration")
		}
		if req.MigrationBaseVersion != profile.Version() {
			return echo.NewHTTPError(http.StatusConflict, "session profile changed; reload before migrating")
		}
	}

	if req.Name != nil {
		profile.SetName(*req.Name)
	}
	if req.Description != nil {
		profile.SetDescription(*req.Description)
	}
	if req.IsDefault != nil {
		profile.SetIsDefault(*req.IsDefault)
	}
	if req.SelectorTags != nil {
		profile.SetSelectorTags(req.SelectorTags)
	}
	if req.SelectorRepositories != nil {
		profile.SetSelectorRepositories(*req.SelectorRepositories)
	}
	if req.Config != nil {
		config := c.requestToConfig(*req.Config)
		previous := profile.Config()
		if req.Config.APITokenRoles == nil {
			config.SetAPITokenRoles(previous.APITokenRoles())
		} else if err := c.validateAPITokenRoles(ctx.Request().Context(), config); err != nil {
			return err
		}
		if req.Config.ACPCapabilities == nil {
			config.SetACPCapabilities(previous.ACPCapabilities())
		}
		if req.Config.CompatibleAPISecretID == nil && req.Config.CompatibleAPISecretIDs == nil {
			config.SetCompatibleAPISecretID(previous.CompatibleAPISecretID())
			config.SetCompatibleAPISecretIDs(previous.CompatibleAPISecretIDs())
		}
		config.SetEnvironment(mergeProfileSecretMap(previous.Environment(), req.Config.Environment, req.Config.RemoveEnvironmentKeys))
		if req.Config.Files == nil {
			config.SetProfileFiles(previous.ProfileFiles())
		} else {
			previousFiles := make(map[string]entities.ProfileFile)
			for _, file := range previous.ProfileFiles() {
				previousFiles[file.Path] = file
			}
			files := config.ProfileFiles()
			for i := range files {
				if files[i].Content == "" {
					if old, ok := previousFiles[files[i].Path]; ok {
						files[i].Content = old.Content
					}
				}
			}
			config.SetProfileFiles(files)
		}
		if req.Config.MCPServers == nil {
			config.SetMCPServers(previous.MCPServers())
		} else if previous.MCPServers() != nil && config.MCPServers() != nil {
			for name, requested := range req.Config.MCPServers {
				if requested == nil {
					continue
				}
				old, ok := previous.MCPServers().Servers()[name]
				current, currentOK := config.MCPServers().Servers()[name]
				if !ok || !currentOK || !old.SameDestination(current) {
					continue
				}
				if requested.Env == nil {
					current.SetEnv(old.Env())
				}
				if requested.Headers == nil {
					current.SetHeaders(old.Headers())
				}
			}
		}
		if err := c.validateSourceSessionProfile(ctx.Request().Context(), user, profile, config); err != nil {
			return err
		}
		if err := validateProfileSettingsTeam(user, profile, config); err != nil {
			return err
		}
		if err := validateProfileAuthorizedTeams(ctx, profile, config); err != nil {
			return err
		}
		if err := c.validateProfileSecretReferences(ctx.Request().Context(), profile, &config, &previous); err != nil {
			return err
		}
		if !auth.AllowsGitHubReference(ctx.Request().Context(), previous.Params(), config.Params()) {
			return echo.ErrForbidden
		}
		if err := applyProfileConnections(&config, profile.Config(), *req.Config); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		if err := validateSessionProfileConfig(config); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		if err := c.authorizePostingChange(ctx, profile, previous, config); err != nil {
			return err
		}
		if len(req.MigrateCompatibleAPI) > 0 {
			if err := profile.Validate(); err != nil {
				return echo.NewHTTPError(http.StatusBadRequest, err.Error())
			}
			if err := c.migrateProfileCompatibleAPI(ctx.Request().Context(), user, profile, &config, req); err != nil {
				return err
			}
		}
		// A stale binding would resolve the deleted variable back into the profile.
		bindings := slices.DeleteFunc(req.Config.SecretBindings, func(b entities.SecretBinding) bool {
			return b.Kind == "env" && slices.Contains(req.Config.RemoveEnvironmentKeys, b.Name)
		})
		if err := c.bindProfileInputs(ctx.Request().Context(), profile, &config, bindings, profile.Version()+1); err != nil {
			return err
		}
		profile.SetConfig(config)
	}
	if err := c.checkPolicyAssignment(ctx, profile); err != nil {
		return err
	}
	if err := c.repo.Update(ctx.Request().Context(), profile, grant); err != nil {
		log.Printf("Failed to update session profile %s: %v", id, err)
		if errors.Is(err, repositories.ErrSessionProfileGraphConflict) {
			return echo.NewHTTPError(http.StatusConflict, "session profile graph changed; retry the update")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to update session profile")
	}

	return ctx.JSON(http.StatusOK, c.toResponse(profile))
}

func validateSessionProfileConfig(config entities.SessionProfileConfig) error {
	capabilities := config.ACPCapabilities()
	for _, selected := range []*[]string{capabilities.Interactive, capabilities.Autonomous} {
		if selected != nil {
			if err := acp.ValidateCapabilitySelection(*selected); err != nil {
				return err
			}
		}
	}
	if _, err := agentpolicy.Parse(config.PolicyYAML()); err != nil {
		return err
	}
	if err := sessionsettings.ValidateCommandWrapperTemplate(config.CommandWrapperTemplate()); err != nil {
		return err
	}
	if mode := config.SystemPromptMode(); mode != "" && mode != "override" && mode != "append" {
		return fmt.Errorf("system_prompt_mode must be override or append")
	}
	if params := config.Params(); params != nil {
		if err := modelprovider.ValidateAuthModes(params.CodexAuthMode, params.ClaudeAuthMode); err != nil {
			return err
		}
		if err := modelprovider.ValidateDefaultModels("codex", params.CodexDefaultModels); err != nil {
			return err
		}
		if err := modelprovider.ValidateDefaultModels("claude", params.ClaudeDefaultModels); err != nil {
			return err
		}
		if params.PiDefaultModel != "" {
			if err := modelprovider.ValidateModel(params.PiDefaultModel); err != nil {
				return fmt.Errorf("invalid Pi default model: %w", err)
			}
		}
		if params.Model != "" {
			if err := modelprovider.ValidateModel(params.Model); err != nil {
				return err
			}
		}
		for _, model := range params.ModelOptions {
			if err := modelprovider.ValidateModel(model); err != nil {
				return err
			}
		}
	}
	if config.MCPServers() != nil {
		if err := config.MCPServers().Validate(); err != nil {
			return err
		}
	}
	if err := config.SlackPosting().Validate(); err != nil {
		return err
	}
	if _, err := normalizeRepositoryPatterns(config.GitHubRepositories()); err != nil {
		return err
	}
	if err := validateSessionStateConfig(config.SessionState(), config.Params()); err != nil {
		return err
	}
	seenPaths := make(map[string]bool)
	for _, file := range config.ProfileFiles() {
		if file.Path == "" {
			return fmt.Errorf("profile file path is required")
		}
		if !filepath.IsAbs(file.Path) {
			return fmt.Errorf("profile file path must be absolute: %s", file.Path)
		}
		if seenPaths[file.Path] {
			return fmt.Errorf("duplicate profile file path: %s", file.Path)
		}
		seenPaths[file.Path] = true
	}
	seenRepositoryPaths := make(map[string]bool)
	for _, repository := range config.ProfileRepositories() {
		if repository.Repository == "" {
			return fmt.Errorf("profile repository is required")
		}
		parts := strings.Split(repository.Repository, "/")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return fmt.Errorf("profile repository must use owner/repository format: %s", repository.Repository)
		}
		if repository.Path == "" || !filepath.IsAbs(repository.Path) {
			return fmt.Errorf("profile repository path must be absolute: %s", repository.Path)
		}
		cleanPath := filepath.Clean(repository.Path)
		if cleanPath == "/" || cleanPath == "/home/agentapi/workdir/repo" {
			return fmt.Errorf("profile repository path is reserved: %s", repository.Path)
		}
		if seenRepositoryPaths[cleanPath] {
			return fmt.Errorf("duplicate profile repository path: %s", repository.Path)
		}
		seenRepositoryPaths[cleanPath] = true
	}
	return nil
}

func validateProfileAuthorizedTeams(ctx echo.Context, profile *entities.SessionProfile, config entities.SessionProfileConfig) error {
	teams := config.AuthorizedTeamIDs()
	if len(teams) == 0 {
		return nil
	}
	if profile.Scope() != entities.ScopeUser {
		return echo.NewHTTPError(http.StatusBadRequest, "authorized_team_ids is only supported by personal profiles")
	}
	authzCtx := auth.GetAuthorizationContext(ctx)
	seen := make(map[string]struct{}, len(teams))
	for _, rawTeamID := range teams {
		teamID := strings.TrimSpace(rawTeamID)
		if teamID == "" {
			return echo.NewHTTPError(http.StatusBadRequest, "authorized_team_ids must not contain empty team IDs")
		}
		if teamID != rawTeamID || strings.Contains(teamID, ",") {
			return echo.NewHTTPError(http.StatusBadRequest, "authorized_team_ids must contain canonical team IDs")
		}
		if _, ok := seen[teamID]; ok {
			return echo.NewHTTPError(http.StatusBadRequest, "authorized_team_ids must not contain duplicates")
		}
		seen[teamID] = struct{}{}
		if authzCtx == nil || !authzCtx.CanReadInTeam(teamID) {
			return echo.NewHTTPError(http.StatusForbidden, "cannot authorize a team the profile owner cannot read")
		}
	}
	return nil
}

func validateSessionStateConfig(value *entities.SessionStateConfig, params *entities.SessionParams) error {
	if value == nil || !value.Enabled {
		return nil
	}
	if value.StorageID == "" {
		return fmt.Errorf("session state storage_id is required")
	}
	components := make(map[string]struct{}, len(value.Components))
	for _, component := range value.Components {
		if component != "agent_state" && component != "workspace" {
			return fmt.Errorf("unsupported session state component: %s", component)
		}
		if _, exists := components[component]; exists {
			return fmt.Errorf("duplicate session state component: %s", component)
		}
		components[component] = struct{}{}
	}
	if len(components) == 0 {
		return fmt.Errorf("at least one session state component is required")
	}
	agents := make(map[string]struct{}, len(value.Agents))
	for _, agent := range value.Agents {
		if agent != "codex" && agent != "claude" {
			return fmt.Errorf("unsupported session state agent: %s", agent)
		}
		if _, exists := agents[agent]; exists {
			return fmt.Errorf("duplicate session state agent: %s", agent)
		}
		agents[agent] = struct{}{}
	}
	if _, enabled := components["agent_state"]; enabled && len(agents) == 0 {
		return fmt.Errorf("at least one session state agent is required")
	}
	if _, enabled := components["agent_state"]; enabled {
		if _, selected := agents["codex"]; selected {
			return fmt.Errorf("storage-backed session state is not supported for codex")
		}
	}
	if params != nil {
		fixedAgent := sessionStateAgent(params.AgentType)
		if _, enabled := components["agent_state"]; enabled && fixedAgent != "" {
			if _, selected := agents[fixedAgent]; !selected {
				return fmt.Errorf("session state agent %s must be selected for agent_type %s", fixedAgent, params.AgentType)
			}
		}
	}
	return nil
}

func sessionStateAgent(agentType string) string {
	switch agentType {
	case "codex", "codex-acp":
		return "codex"
	case "claude", "claude-acp", "claude-legacy":
		return "claude"
	default:
		return ""
	}
}

// DeleteSessionProfile handles DELETE /session-profiles/:id
func (c *SessionProfileController) DeleteSessionProfile(ctx echo.Context) error {
	id := ctx.Param("id")
	if id == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "id is required")
	}

	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "authentication required")
	}

	profile, err := c.repo.Get(ctx.Request().Context(), id)
	if err != nil {
		if _, ok := err.(entities.ErrSessionProfileNotFound); ok {
			return echo.NewHTTPError(http.StatusNotFound, "session profile not found")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to get session profile")
	}

	grant, allowed := auth.AuthorizeProfileDelete(ctx.Request().Context(), profile)
	if !allowed {
		return echo.NewHTTPError(http.StatusForbidden, "access denied")
	}

	if err := c.repo.Delete(ctx.Request().Context(), id, grant); err != nil {
		log.Printf("Failed to delete session profile %s: %v", id, err)
		if errors.Is(err, repositories.ErrSessionProfileGraphConflict) {
			return echo.NewHTTPError(http.StatusConflict, "session profile is referenced or the graph changed")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to delete session profile")
	}

	return ctx.NoContent(http.StatusNoContent)
}

// --- Helpers ---

func (c *SessionProfileController) canAccess(ctx echo.Context, user *entities.User, profile *entities.SessionProfile) bool {
	if user.IsAdmin() {
		return true
	}
	if profile.Scope() == entities.ScopeTeam {
		return user.IsMemberOfTeam(profile.TeamID())
	}
	return user.OwnsResource(entities.UserID(profile.UserID()))
}

func (c *SessionProfileController) requestToConfig(req SessionProfileConfigRequest) entities.SessionProfileConfig {
	cfg := entities.NewSessionProfileConfig()
	if req.Environment != nil {
		cfg.SetEnvironment(req.Environment)
	}
	if req.Tags != nil {
		cfg.SetTags(req.Tags)
	}
	cfg.SetPool(req.Pool)
	cfg.SetSettingsTeamID(req.SettingsTeamID)
	cfg.SetInitialMessageTemplate(req.InitialMessageTemplate)
	cfg.SetReuseMessageTemplate(req.ReuseMessageTemplate)
	cfg.SetCommandWrapperTemplate(req.CommandWrapperTemplate)
	cfg.SetSystemPrompt(req.SystemPrompt)
	cfg.SetSystemPromptMode(req.SystemPromptMode)
	cfg.SetReuseSession(req.ReuseSession)
	if req.Params != nil {
		cfg.SetParams(req.Params)
	}
	cfg.SetSandboxPolicyID(req.SandboxPolicyID)
	cfg.SetSessionTTL(req.SessionTTL)
	cfg.SetUnsyncedFilePaths(req.UnsyncedFilePaths)
	cfg.SetSourceSessionProfileID(req.SourceSessionProfileID)
	cfg.SetSecretIDs(req.SecretIDs)
	cfg.SecretKeys = req.SecretKeys
	if req.CompatibleAPISecretID != nil {
		cfg.SetCompatibleAPISecretID(*req.CompatibleAPISecretID)
	}
	cfg.SetCompatibleAPISecretIDs(req.CompatibleAPISecretIDs)
	cfg.SetSlackPosting(req.SlackPosting)
	if repositories, err := normalizeRepositoryPatterns(req.GitHubRepositories); err == nil {
		cfg.SetGitHubRepositories(repositories)
	} else {
		cfg.SetGitHubRepositories(req.GitHubRepositories)
	}
	cfg.SetSkills(req.Skills)
	cfg.SetPiPackages(req.PiPackages)
	cfg.SetSessionState(req.SessionState)
	cfg.SetPolicyYAML(req.PolicyYAML)
	if req.ACPCapabilities != nil {
		cfg.SetACPCapabilities(*req.ACPCapabilities)
	}
	cfg.SetAuthorizedTeamIDs(req.AuthorizedTeamIDs)
	cfg.SetAPITokenRoles(req.APITokenRoles)
	if req.Files != nil {
		cfg.SetProfileFiles(req.Files)
	}
	if req.Repositories != nil {
		cfg.SetProfileRepositories(req.Repositories)
	}
	if req.MCPServers != nil {
		servers := entities.NewMCPServersSettings()
		for name, item := range req.MCPServers {
			if item == nil {
				continue
			}
			server := entities.NewMCPServer(name, item.Type)
			server.SetURL(item.URL)
			server.SetCommand(item.Command)
			server.SetArgs(item.Args)
			server.SetEnv(item.Env)
			server.SetHeaders(item.Headers)
			servers.SetServer(name, server)
		}
		cfg.SetMCPServers(servers)
	}
	return cfg
}

func (c *SessionProfileController) toResponse(p *entities.SessionProfile) SessionProfileResponse {
	cfg := p.Config()
	mcpServers := make(map[string]*ProfileMCPServerResponse)
	if cfg.MCPServers() != nil {
		for name, server := range cfg.MCPServers().Servers() {
			mcpServers[name] = &ProfileMCPServerResponse{Type: server.Type(), URL: server.URL(), Command: server.Command(), Args: server.Args(), EnvKeys: profileSortedMapKeys(server.Env()), HeaderKeys: profileSortedMapKeys(server.Headers())}
		}
	}
	files := make([]ProfileFileResponse, 0, len(cfg.ProfileFiles()))
	for _, file := range cfg.ProfileFiles() {
		files = append(files, ProfileFileResponse{Name: file.Name, Path: file.Path, Permissions: file.Permissions, HasContent: file.Content != ""})
	}
	return SessionProfileResponse{
		ID:                   p.ID(),
		Version:              p.Version(),
		Name:                 p.Name(),
		Description:          p.Description(),
		UserID:               p.UserID(),
		Scope:                p.Scope(),
		TeamID:               p.TeamID(),
		IsDefault:            p.IsDefault(),
		SelectorTags:         p.SelectorTags(),
		SelectorRepositories: p.SelectorRepositories(),
		Config: SessionProfileConfigResponse{SecretBindings: cfg.SecretBindings,
			CodexConnection:        cfg.CodexConnection(),
			ClaudeConnection:       cfg.ClaudeConnection(),
			PiConnection:           cfg.PiConnection(),
			EnvironmentKeys:        profileSortedMapKeys(cfg.Environment()),
			Tags:                   cfg.Tags(),
			Pool:                   cfg.Pool(),
			SettingsTeamID:         cfg.SettingsTeamID(),
			InitialMessageTemplate: cfg.InitialMessageTemplate(),
			ReuseMessageTemplate:   cfg.ReuseMessageTemplate(),
			CommandWrapperTemplate: cfg.CommandWrapperTemplate(),
			SystemPrompt:           cfg.SystemPrompt(),
			SystemPromptMode:       cfg.SystemPromptMode(),
			Params:                 cfg.Params(),
			ReuseSession:           cfg.ReuseSession(),
			SandboxPolicyID:        cfg.SandboxPolicyID(),
			SessionTTL:             cfg.SessionTTL(),
			UnsyncedFilePaths:      cfg.UnsyncedFilePaths(),
			SourceSessionProfileID: cfg.SourceSessionProfileID(),
			SecretIDs:              cfg.SecretIDs(),
			SecretKeys:             cfg.SecretKeys,
			CompatibleAPISecretID:  cfg.CompatibleAPISecretID(),
			CompatibleAPISecretIDs: cfg.CompatibleAPISecretIDs(),
			SlackPosting:           cfg.SlackPosting(),
			GitHubRepositories:     cfg.GitHubRepositories(),
			Skills:                 cfg.Skills(),
			PiPackages:             cfg.PiPackages(),
			Files:                  files,
			Repositories:           cfg.ProfileRepositories(),
			MCPServers:             mcpServers,
			SessionState:           cfg.SessionState(),
			PolicyYAML:             cfg.PolicyYAML(),
			ACPCapabilities:        cfg.ACPCapabilitiesOrNil(),
			AuthorizedTeamIDs:      cfg.AuthorizedTeamIDs(),
			APITokenRoles:          cfg.APITokenRoles(),
		},
		CreatedAt: p.CreatedAt().Format(time.RFC3339),
		UpdatedAt: p.UpdatedAt().Format(time.RFC3339),
	}
}

func profileSortedMapKeys(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func mergeProfileSecretMap(existing, provided map[string]string, removed []string) map[string]string {
	merged := make(map[string]string, len(existing)+len(provided))
	for key, value := range existing {
		merged[key] = value
	}
	for key, value := range provided {
		merged[key] = value
	}
	for _, key := range removed {
		delete(merged, key)
	}
	return merged
}

func validateProfileSettingsTeam(user *entities.User, profile *entities.SessionProfile, cfg entities.SessionProfileConfig) error {
	team := cfg.SettingsTeamID()
	if team == "" {
		return nil
	}
	if profile.Scope() == entities.ScopeTeam && profile.TeamID() != team {
		return echo.NewHTTPError(http.StatusBadRequest, "team profiles can inherit settings only from their own team")
	}
	if !user.CanAccessTeam(team) {
		return echo.NewHTTPError(http.StatusForbidden, "team membership is required to inherit settings")
	}
	return nil
}

func (c *SessionProfileController) validateProfileSecrets(ctx context.Context, profile *entities.SessionProfile, cfg entities.SessionProfileConfig) error {
	return c.validateProfileSecretReferences(ctx, profile, &cfg, nil)
}

func (c *SessionProfileController) validateProfileSecretReferences(ctx context.Context, profile *entities.SessionProfile, cfg, previous *entities.SessionProfileConfig) error {
	ids := cfg.SecretIDs()
	if err := cfg.ValidateSecretKeys(); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	compatibleIDs := cfg.EffectiveCompatibleAPISecretIDs()
	posting := cfg.SlackPosting()
	if len(ids) == 0 && len(compatibleIDs) == 0 && (posting == nil || posting.SecretID == "") {
		return nil
	}
	owner := entities.SlackPostingSettingsOwner(profile, *cfg)
	if !auth.AuthorizeProfileSettingsSecrets(ctx, profile, *cfg) {
		return echo.NewHTTPError(http.StatusForbidden, "settings secret use denied")
	}
	canDetach := previous != nil && entities.SlackPostingSettingsOwner(profile, *previous) == owner
	settings, err := c.settingsRepo.FindByName(settingsaccess.Profile(ctx, owner), owner)
	if err != nil {
		if !canDetach || !errors.Is(err, repositories.ErrSettingsNotFound) {
			return echo.NewHTTPError(http.StatusBadRequest, "referenced settings secrets were not found")
		}
		settings = entities.NewSettings(owner)
	}
	available := make(map[string]struct{})
	for _, secret := range settings.SecretSettings() {
		available[secret.ID] = struct{}{}
		for _, key := range cfg.SecretKeys[secret.ID] {
			if _, ok := secret.Values[key]; !ok {
				return echo.NewHTTPError(http.StatusBadRequest, "referenced settings secret key was not found")
			}
		}
	}
	if canDetach {
		// Older deletes could leave references in the saved profile.
		oldIDs := previous.SecretIDs()
		for _, id := range previous.EffectiveCompatibleAPISecretIDs() {
			oldIDs = append(oldIDs, id)
		}
		if oldPosting := previous.SlackPosting(); oldPosting != nil && oldPosting.SecretID != "" {
			oldIDs = append(oldIDs, oldPosting.SecretID)
		}
		for _, id := range oldIDs {
			if _, exists := available[id]; !exists && id != "" {
				cfg.DetachSecret(id)
			}
		}
		ids, compatibleIDs, posting = cfg.SecretIDs(), cfg.EffectiveCompatibleAPISecretIDs(), cfg.SlackPosting()
	}
	if posting != nil && posting.SecretID != "" {
		if _, err := settings.SlackPostingToken(posting.SecretID); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
	}
	for agent, compatibleID := range compatibleIDs {
		if (agent != "codex" && agent != "claude" && agent != "pi") || compatibleID == "" {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid compatible API secret reference")
		}
		values, err := settings.CompatibleAPISecret(compatibleID)
		if err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		if _, err := modelprovider.ApplyCompatibleAPISecret(values, agent, nil); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
	}
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id == "" {
			return echo.NewHTTPError(http.StatusBadRequest, "secret_ids must not contain empty values")
		}
		if _, duplicate := seen[id]; duplicate {
			return echo.NewHTTPError(http.StatusBadRequest, "secret_ids must not contain duplicates")
		}
		seen[id] = struct{}{}
		if _, ok := available[id]; !ok {
			return echo.NewHTTPError(http.StatusBadRequest, "referenced settings secret was not found")
		}
	}
	return nil
}

func (c *SessionProfileController) validateSourceSessionProfile(
	ctx context.Context,
	user *entities.User,
	profile *entities.SessionProfile,
	cfg entities.SessionProfileConfig,
) error {
	sourceID := cfg.SourceSessionProfileID()
	if sourceID == "" {
		return nil
	}
	if sourceID == profile.ID() {
		return echo.NewHTTPError(http.StatusBadRequest, "a session profile cannot reference itself")
	}

	visited := map[string]struct{}{profile.ID(): {}}
	child := profile
	for sourceID != "" {
		if _, cyclic := visited[sourceID]; cyclic {
			return echo.NewHTTPError(http.StatusBadRequest, "session profile source contains a cyclic reference")
		}
		visited[sourceID] = struct{}{}

		source, err := c.repo.Get(ctx, sourceID)
		if err != nil {
			if _, ok := err.(entities.ErrSessionProfileNotFound); ok {
				return echo.NewHTTPError(http.StatusBadRequest, err.Error())
			}
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to validate session profile source")
		}
		if !sessionProfileSourceAllowed(source, child, user) {
			return echo.NewHTTPError(http.StatusForbidden, "session profile source belongs to another tenant")
		}
		sourceCfg := source.Config()
		sourceID = sourceCfg.SourceSessionProfileID()
		child = source
	}
	return nil
}

func sessionProfileSourceAllowed(source, child *entities.SessionProfile, user *entities.User) bool {
	switch child.Scope() {
	case entities.ScopeUser:
		if source.Scope() == entities.ScopeUser {
			return source.UserID() == child.UserID()
		}
		return source.Scope() == entities.ScopeTeam && source.TeamID() != "" && user != nil && user.CanAccessTeam(source.TeamID())
	case entities.ScopeTeam:
		return source.Scope() == entities.ScopeTeam && source.TeamID() == child.TeamID()
	default:
		return false
	}
}

func (c *SessionProfileController) WithPostingBots(bots repositories.SlackBotRepository) *SessionProfileController {
	c.postingBots = bots
	return c
}

func (c *SessionProfileController) authorizePostingChange(ec echo.Context, profile *entities.SessionProfile, old, next entities.SessionProfileConfig) error {
	if !auth.PostingChanged(old.SlackPosting(), old.SettingsTeamID(), next) {
		return nil
	}
	ctx := ec.Request().Context()
	policy := next.SlackPosting()
	current := func(context.Context) bool { return true }
	if policy.SecretID != "" {
		current = func(check context.Context) bool { return auth.AuthorizeProfileSettingsSecrets(check, profile, next) }
	} else if policy.EffectiveBotID() != entities.DefaultSlackPostingBotID {
		if c.postingBots == nil {
			return echo.ErrForbidden
		}
		principal, ok := auth.AuthenticatedPrincipalFromContext(ctx)
		if !ok {
			return echo.ErrForbidden
		}
		identity := principal.StorageIdentity()
		bot, err := c.postingBots.Get(ctx, policy.SlackBotID)
		if err != nil || bot == nil || bot.ID() != policy.SlackBotID || bot.Status() != entities.SlackBotStatusActive {
			return echo.ErrForbidden
		}
		switch bot.Scope() {
		case entities.ScopeTeam:
			if !authzscope.AllowsTeamMembership(bot.TeamID(), identity.TeamIDs) || profile.Scope() == entities.ScopeTeam && profile.TeamID() != bot.TeamID() {
				return echo.ErrForbidden
			}
		case entities.ScopeUser:
			if profile.Scope() == entities.ScopeTeam || bot.UserID() != identity.UserID || bot.TeamID() != "" {
				return echo.ErrForbidden
			}
		default:
			return echo.ErrForbidden
		}
		revision := bot.Revision()
		created, updated, owner, team, scope := bot.CreatedAt(), bot.UpdatedAt(), bot.UserID(), bot.TeamID(), bot.Scope()
		current = func(check context.Context) bool {
			live, err := c.postingBots.Get(check, policy.SlackBotID)
			return err == nil && live != nil && live.ID() == policy.SlackBotID && live.Revision() == revision && live.Status() == entities.SlackBotStatusActive && live.CreatedAt().Equal(created) && live.UpdatedAt().Equal(updated) && live.UserID() == owner && live.TeamID() == team && live.Scope() == scope
		}
	}
	bound, ok := auth.AuthorizePostingConfiguration(ctx, profile, next, current)
	if !ok {
		return echo.ErrForbidden
	}
	ec.SetRequest(ec.Request().WithContext(bound))
	return nil
}
