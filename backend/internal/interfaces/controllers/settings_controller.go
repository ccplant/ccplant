package controllers

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/labstack/echo/v4"
	sessionrunnercore "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/modelprovider"
	"github.com/takutakahashi/agentapi-proxy/pkg/notification"
	"github.com/takutakahashi/agentapi-proxy/pkg/urlutil"
)

// BaseSettingsName is the reserved name for global base settings (admin-only)
const BaseSettingsName = "base"

var slackIdentifierPattern = regexp.MustCompile(`^[A-Z0-9][A-Z0-9_-]{1,127}$`)

// SettingsController handles settings-related HTTP requests
type SettingsController struct {
	repo                          repositories.SettingsRepository
	notificationSvc               *notification.Service // Optional
	slackIdentitySvc              slackIdentityChallenger
	requireSlackIdentityChallenge bool
	esmMu                         sync.Mutex
	slackIdentityMu               sync.Mutex
	esmControlTunnel              ESMControlTunnel
	sessionRunnerStore            sessionrunnercore.Store
}

type slackIdentityChallenger interface {
	SendSlackIdentityChallenge(string, string) error
	ManagedSlackWorkspaceID() (string, error)
}

type slackChallengeCASRepository interface {
	CompareAndSetSlackChallenge(context.Context, string, string, *entities.SlackIdentityChallenge, *entities.SlackMemberIdentity) error
}

func (c *SettingsController) SetSlackIdentityChallenger(service slackIdentityChallenger) {
	c.slackIdentitySvc = service
}

func (c *SettingsController) SetSlackIdentityChallengeRequired(required bool) {
	c.requireSlackIdentityChallenge = required
}

func slackChallengeDigest(name, memberID, workspaceID, salt, code string) string {
	sum := sha256.Sum256([]byte(name + "\x00" + memberID + "\x00" + workspaceID + "\x00" + salt + "\x00" + code))
	return hex.EncodeToString(sum[:])
}

// BeginSlackIdentityChallenge sends a code over the managed Slack connection.
func (c *SettingsController) BeginSlackIdentityChallenge(ctx echo.Context) error {
	if !c.requireSlackIdentityChallenge {
		return echo.NewHTTPError(http.StatusConflict, "Slack identity challenge is disabled")
	}
	user := auth.GetUserFromContext(ctx)
	name := urlutil.DecodeSlashParam(ctx.Param("name"))
	if user == nil || name != string(user.ID()) {
		return echo.NewHTTPError(http.StatusForbidden, "personal settings are required")
	}
	if c.slackIdentitySvc == nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "managed Slack connection is unavailable")
	}
	var req struct {
		MemberID string `json:"member_id"`
	}
	if ctx.Bind(&req) != nil || !slackIdentifierPattern.MatchString(req.MemberID) {
		return echo.NewHTTPError(http.StatusBadRequest, "valid member_id is required")
	}
	workspaceID, err := c.slackIdentitySvc.ManagedSlackWorkspaceID()
	if err != nil || !slackIdentifierPattern.MatchString(workspaceID) {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "managed Slack connection is unavailable")
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to create challenge")
	}
	code := fmt.Sprintf("%06d", n.Int64())
	saltBytes := make([]byte, 16)
	if _, err := rand.Read(saltBytes); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to create challenge")
	}
	salt := hex.EncodeToString(saltBytes)

	c.slackIdentityMu.Lock()
	defer c.slackIdentityMu.Unlock()
	settings, err := c.repo.FindByName(ctx.Request().Context(), name)
	if err != nil {
		settings = entities.NewSettings(name)
	}
	settings.SetSlackChallenge(&entities.SlackIdentityChallenge{MemberID: req.MemberID, WorkspaceID: workspaceID, Salt: salt, Hash: slackChallengeDigest(name, req.MemberID, workspaceID, salt, code), ExpiresAt: time.Now().Add(10 * time.Minute).UTC(), AttemptsRemaining: 5})
	if err := c.repo.Save(ctx.Request().Context(), settings); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to save challenge")
	}
	if err := c.slackIdentitySvc.SendSlackIdentityChallenge(req.MemberID, code); err != nil {
		settings.SetSlackChallenge(nil)
		_ = c.repo.Save(ctx.Request().Context(), settings)
		return echo.NewHTTPError(http.StatusBadGateway, "failed to send Slack DM challenge")
	}
	return ctx.JSON(http.StatusAccepted, map[string]any{"expires_in_seconds": 600, "member_id": req.MemberID, "workspace_id": workspaceID})
}

func (c *SettingsController) VerifySlackIdentityChallenge(ctx echo.Context) error {
	if !c.requireSlackIdentityChallenge {
		return echo.NewHTTPError(http.StatusConflict, "Slack identity challenge is disabled")
	}
	user := auth.GetUserFromContext(ctx)
	name := urlutil.DecodeSlashParam(ctx.Param("name"))
	if user == nil || name != string(user.ID()) {
		return echo.NewHTTPError(http.StatusForbidden, "personal settings are required")
	}
	var req struct {
		Code string `json:"code"`
	}
	if ctx.Bind(&req) != nil || len(req.Code) != 6 {
		return echo.NewHTTPError(http.StatusBadRequest, "six-digit code is required")
	}
	c.slackIdentityMu.Lock()
	defer c.slackIdentityMu.Unlock()
	settings, err := c.repo.FindByName(ctx.Request().Context(), name)
	if err != nil || settings.SlackChallenge() == nil {
		return echo.NewHTTPError(http.StatusConflict, "no active Slack challenge")
	}
	challenge := settings.SlackChallenge()
	if time.Now().After(challenge.ExpiresAt) || challenge.AttemptsRemaining <= 0 {
		settings.SetSlackChallenge(nil)
		_ = c.repo.Save(ctx.Request().Context(), settings)
		return echo.NewHTTPError(http.StatusGone, "Slack challenge expired")
	}
	provided := slackChallengeDigest(name, challenge.MemberID, challenge.WorkspaceID, challenge.Salt, req.Code)
	if subtle.ConstantTimeCompare([]byte(provided), []byte(challenge.Hash)) != 1 {
		challenge.AttemptsRemaining--
		next := challenge
		if challenge.AttemptsRemaining == 0 {
			next = nil
		}
		if cas, ok := c.repo.(slackChallengeCASRepository); ok {
			if err := cas.CompareAndSetSlackChallenge(ctx.Request().Context(), name, settings.SlackChallenge().Hash, next, nil); err != nil {
				return echo.NewHTTPError(http.StatusConflict, "Slack challenge changed; retry verification")
			}
		} else {
			settings.SetSlackChallenge(next)
			_ = c.repo.Save(ctx.Request().Context(), settings)
		}
		return echo.NewHTTPError(http.StatusUnauthorized, "invalid Slack challenge code")
	}
	identity := &entities.SlackMemberIdentity{ConnectionID: "managed", WorkspaceID: challenge.WorkspaceID, MemberID: challenge.MemberID, Assurance: "dm_verified", VerifiedAt: time.Now().UTC()}
	if cas, ok := c.repo.(slackChallengeCASRepository); ok {
		if err := cas.CompareAndSetSlackChallenge(ctx.Request().Context(), name, challenge.Hash, nil, identity); err != nil {
			return echo.NewHTTPError(http.StatusConflict, "Slack challenge was already consumed")
		}
		settings, err = c.repo.FindByName(ctx.Request().Context(), name)
	} else {
		settings.SetSlackIdentity(identity)
		settings.SetSlackChallenge(nil)
		err = c.repo.Save(ctx.Request().Context(), settings)
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to verify Slack identity")
	}
	if c.notificationSvc != nil {
		if _, err := c.notificationSvc.SubscribeSlack(user, challenge.MemberID); err != nil {
			log.Printf("[SETTINGS] Failed to create verified Slack subscription: %v", err)
		}
	}
	return ctx.JSON(http.StatusOK, c.toResponse(settings))
}

func (c *SettingsController) SetSessionRunnerStore(store sessionrunnercore.Store) {
	c.sessionRunnerStore = store
}

func (c *SettingsController) SetESMControlTunnel(tunnel ESMControlTunnel) {
	c.esmControlTunnel = tunnel
}

// NewSettingsController creates new settings controller
func NewSettingsController(repo repositories.SettingsRepository, notificationSvc *notification.Service) *SettingsController {
	return &SettingsController{
		repo:             repo,
		notificationSvc:  notificationSvc,
		slackIdentitySvc: notificationSvc,
	}
}

// GetName returns the name of this controller for logging
func (c *SettingsController) GetName() string {
	return "SettingsController"
}

// BedrockSettingsRequest is the request body for Bedrock settings
type BedrockSettingsRequest struct {
	Enabled         bool   `json:"enabled"`
	Model           string `json:"model,omitempty"`
	AccessKeyID     string `json:"access_key_id,omitempty"`
	SecretAccessKey string `json:"secret_access_key,omitempty"`
	RoleARN         string `json:"role_arn,omitempty"`
	Profile         string `json:"profile,omitempty"`
}

// MCPServerRequest is the request body for a single MCP server
type MCPServerRequest struct {
	Type    string            `json:"type"`              // "stdio", "http", "sse"
	URL     string            `json:"url,omitempty"`     // for http/sse
	Command string            `json:"command,omitempty"` // for stdio
	Args    []string          `json:"args,omitempty"`    // for stdio
	Env     map[string]string `json:"env,omitempty"`     // environment variables
	Headers map[string]string `json:"headers,omitempty"` // for http/sse
}

// MarketplaceRequest is the request body for a single marketplace
type MarketplaceRequest struct {
	URL string `json:"url"`
}

// UpdateSettingsRequest is the request body for updating settings
type UpdateSettingsRequest struct {
	CodexConnection         map[string]json.RawMessage       `json:"codex_connection,omitempty"`
	ClaudeConnection        map[string]json.RawMessage       `json:"claude_connection,omitempty"`
	Bedrock                 *BedrockSettingsRequest          `json:"bedrock"`
	MCPServers              map[string]*MCPServerRequest     `json:"mcp_servers,omitempty"`
	Marketplaces            map[string]*MarketplaceRequest   `json:"marketplaces,omitempty"`
	ClaudeCodeOAuthToken    *string                          `json:"claude_code_oauth_token,omitempty"`
	AuthMode                *string                          `json:"auth_mode,omitempty"`                  // "oauth" or "bedrock"
	EnabledPlugins          []string                         `json:"enabled_plugins,omitempty"`            // plugin@marketplace format
	Skills                  []string                         `json:"skills,omitempty"`                     // skills.sh package sources
	EnvVars                 map[string]string                `json:"env_vars,omitempty"`                   // Custom environment variables
	PreferredTeamID         *string                          `json:"preferred_team_id,omitempty"`          // "org/team-slug" format; "" to clear
	GitHubAppInstallationID *string                          `json:"github_app_installation_id,omitempty"` // Team GitHub App installation ID; "" to clear
	GitHubRepositories      *[]string                        `json:"github_repositories,omitempty"`
	SlackUserID             *string                          `json:"slack_user_id,omitempty"` // Slack DM notification user ID
	SlackIdentity           *SlackIdentityRequest            `json:"slack_identity,omitempty"`
	NotificationChannels    *[]string                        `json:"notification_channels,omitempty"`      // Active notification channels (e.g. ["web", "slack"])
	ExternalSessionManagers *[]ExternalSessionManagerRequest `json:"external_session_managers,omitempty"`  // External session managers (External Session Manager registrations)
	DefaultSessionProfileID *string                          `json:"default_session_profile_id,omitempty"` // Default session profile ID for this settings scope
	EnabledTeamProfileIDs   *[]string                        `json:"enabled_team_session_profile_ids,omitempty"`
	DefaultAgentType        *string                          `json:"default_agent_type,omitempty"` // Default agent type for sessions in this settings scope
	AutoSuspend             *entities.AutoSuspendSettings    `json:"auto_suspend,omitempty"`
}

type SlackIdentityRequest struct {
	ConnectionID string `json:"connection_id"`
	WorkspaceID  string `json:"workspace_id"`
	MemberID     string `json:"member_id"`
}

// ExternalSessionManagerRequest represents updates to an already-enrolled manager.
type ExternalSessionManagerRequest struct {
	ID         string            `json:"id"`                    // Required; registration uses the enrollment-token API
	InstanceID string            `json:"instance_id,omitempty"` // Stable native host installation ID
	Name       string            `json:"name"`                  // Human-readable name
	Labels     map[string]string `json:"labels,omitempty"`      // Matches allocator.* session tags
}

// BedrockSettingsResponse is the response body for Bedrock settings
type BedrockSettingsResponse struct {
	Enabled         bool   `json:"enabled"`
	Model           string `json:"model,omitempty"`
	AccessKeyID     string `json:"access_key_id,omitempty"`
	SecretAccessKey string `json:"secret_access_key,omitempty"`
	RoleARN         string `json:"role_arn,omitempty"`
	Profile         string `json:"profile,omitempty"`
}

// MCPServerResponse is the response body for a single MCP server
type MCPServerResponse struct {
	Type       string   `json:"type"`
	URL        string   `json:"url,omitempty"`
	Command    string   `json:"command,omitempty"`
	Args       []string `json:"args,omitempty"`
	EnvKeys    []string `json:"env_keys,omitempty"`    // only keys, not values
	HeaderKeys []string `json:"header_keys,omitempty"` // only keys, not values
}

// MarketplaceResponse is the response body for a single marketplace
type MarketplaceResponse struct {
	URL string `json:"url"`
}

// SettingsResponse is the response body for settings
type SettingsResponse struct {
	CodexConnection                *modelprovider.Connection        `json:"codex_connection,omitempty"`
	ClaudeConnection               *modelprovider.Connection        `json:"claude_connection,omitempty"`
	DefaultOpenAIBaseURL           string                           `json:"default_openai_base_url,omitempty"`
	DefaultAnthropicBaseURL        string                           `json:"default_anthropic_base_url,omitempty"`
	Name                           string                           `json:"name"`
	Bedrock                        *BedrockSettingsResponse         `json:"bedrock,omitempty"`
	MCPServers                     map[string]*MCPServerResponse    `json:"mcp_servers,omitempty"`
	Marketplaces                   map[string]*MarketplaceResponse  `json:"marketplaces,omitempty"`
	HasClaudeCodeOAuthToken        bool                             `json:"has_claude_code_oauth_token"`
	AuthMode                       string                           `json:"auth_mode,omitempty"`
	EnabledPlugins                 []string                         `json:"enabled_plugins,omitempty"`   // plugin@marketplace format
	Skills                         []string                         `json:"skills,omitempty"`            // skills.sh package sources
	EnvVarKeys                     []string                         `json:"env_var_keys,omitempty"`      // only keys, not values
	PreferredTeamID                string                           `json:"preferred_team_id,omitempty"` // "org/team-slug" format
	GitHubAppInstallationID        string                           `json:"github_app_installation_id,omitempty"`
	GitHubRepositories             []string                         `json:"github_repositories,omitempty"`
	SlackUserID                    string                           `json:"slack_user_id,omitempty"` // Slack DM notification user ID
	SlackIdentity                  *entities.SlackMemberIdentity    `json:"slack_identity,omitempty"`
	SlackIdentityChallengeRequired bool                             `json:"slack_identity_challenge_required"`
	NotificationChannels           []string                         `json:"notification_channels,omitempty"`      // Active notification channels
	ExternalSessionManagers        []ExternalSessionManagerResponse `json:"external_session_managers,omitempty"`  // Registered external session managers
	DefaultSessionProfileID        string                           `json:"default_session_profile_id,omitempty"` // Default session profile ID for this settings scope
	EnabledTeamProfileIDs          []string                         `json:"enabled_team_session_profile_ids,omitempty"`
	DefaultAgentType               string                           `json:"default_agent_type,omitempty"` // Default agent type for sessions in this settings scope
	AutoSuspend                    *entities.AutoSuspendSettings    `json:"auto_suspend,omitempty"`
	CreatedAt                      string                           `json:"created_at"`
	UpdatedAt                      string                           `json:"updated_at"`
}

// ExternalSessionManagerResponse represents a single external session manager in responses
type ExternalSessionManagerResponse struct {
	ID                 string            `json:"id"`
	InstanceID         string            `json:"instance_id,omitempty"`
	Name               string            `json:"name"`
	HasConnectionToken bool              `json:"has_connection_token"`       // true if a connection token is configured
	ConnectionToken    string            `json:"connection_token,omitempty"` // returned only immediately after generation or rotation
	Labels             map[string]string `json:"labels,omitempty"`
	Version            string            `json:"version,omitempty"`
	ActiveSessions     int               `json:"active_sessions,omitempty"`
	LastHeartbeatAt    *time.Time        `json:"last_heartbeat_at,omitempty"`
}

// AvailableManagerEntry represents a single available ESM entry returned by GET /settings/managers
type AvailableManagerEntry struct {
	ID                         string `json:"id"`
	Name                       string `json:"name"`
	Pool                       string `json:"pool"`
	PoolEnabled                bool   `json:"pool_enabled,omitempty"`
	AutomaticAssignmentEnabled bool   `json:"automatic_assignment_enabled,omitempty"`
	Source                     string `json:"source"`      // "user" or "team"
	SourceName                 string `json:"source_name"` // user ID or team ID
}

// AvailableManagersResponse is the response body for GET /settings/managers
type AvailableManagersResponse struct {
	Managers []AvailableManagerEntry `json:"managers"`
}

// GetAvailableManagers handles GET /settings/managers
// Returns all external session managers available to the authenticated user:
// managers from their own settings plus managers from every team they belong to.
// HMAC secrets are NOT included in this response.
func (c *SettingsController) GetAvailableManagers(ctx echo.Context) error {
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}

	managers := make([]AvailableManagerEntry, 0)
	userID := string(user.ID())

	// Collect from user's own settings
	if userSettings, err := c.repo.FindByName(ctx.Request().Context(), userID); err == nil {
		for _, m := range userSettings.ExternalSessionManagers() {
			if m.HMACSecret == "" || !m.IsPoolEnabled() || m.Pool == "" {
				continue
			}
			managers = append(managers, AvailableManagerEntry{
				ID: m.ID, Name: m.Name, Pool: m.Pool,
				PoolEnabled:                m.IsPoolEnabled(),
				AutomaticAssignmentEnabled: m.IsAutomaticAssignmentEnabled(),
				Source:                     "user", SourceName: userID,
			})
		}
	}

	// Collect from each team the user belongs to
	if user.GitHubInfo() != nil {
		for _, team := range user.GitHubInfo().Teams() {
			teamID := team.Organization + "/" + team.TeamSlug
			if teamSettings, err := c.repo.FindByName(ctx.Request().Context(), teamID); err == nil {
				for _, m := range teamSettings.ExternalSessionManagers() {
					if m.HMACSecret == "" || !m.IsPoolEnabled() || m.Pool == "" {
						continue
					}
					managers = append(managers, AvailableManagerEntry{
						ID: m.ID, Name: m.Name, Pool: m.Pool,
						PoolEnabled:                m.IsPoolEnabled(),
						AutomaticAssignmentEnabled: m.IsAutomaticAssignmentEnabled(),
						Source:                     "team", SourceName: teamID,
					})
				}
			}
		}
	}

	return ctx.JSON(http.StatusOK, &AvailableManagersResponse{Managers: managers})
}

// GetSettings handles GET /settings/:name
func (c *SettingsController) GetSettings(ctx echo.Context) error {
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}

	name := urlutil.DecodeSlashParam(ctx.Param("name"))
	if name == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Name is required")
	}

	// Check access permission
	if !c.canAccess(user, name) {
		return echo.NewHTTPError(http.StatusForbidden, "Access denied")
	}

	settings, err := c.repo.FindByName(ctx.Request().Context(), name)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			return echo.NewHTTPError(http.StatusNotFound, "Settings not found")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to get settings")
	}

	return ctx.JSON(http.StatusOK, c.toResponse(settings))
}

// UpdateSettings handles PUT /settings/:name
func (c *SettingsController) UpdateSettings(ctx echo.Context) error {
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}

	name := urlutil.DecodeSlashParam(ctx.Param("name"))
	if name == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Name is required")
	}

	// Check modify permission
	if !c.canModify(user, name) {
		return echo.NewHTTPError(http.StatusForbidden, "Access denied")
	}

	var req UpdateSettingsRequest
	if err := ctx.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid request body")
	}
	if req.EnabledTeamProfileIDs != nil {
		if name != string(user.ID()) {
			return echo.NewHTTPError(http.StatusBadRequest, "enabled_team_session_profile_ids is available only in personal settings")
		}
		if len(*req.EnabledTeamProfileIDs) > 100 {
			return echo.NewHTTPError(http.StatusBadRequest, "enabled_team_session_profile_ids must contain at most 100 items")
		}
		seen := make(map[string]struct{}, len(*req.EnabledTeamProfileIDs))
		for _, id := range *req.EnabledTeamProfileIDs {
			if strings.TrimSpace(id) == "" {
				return echo.NewHTTPError(http.StatusBadRequest, "enabled_team_session_profile_ids must not contain empty values")
			}
			if _, duplicate := seen[id]; duplicate {
				return echo.NewHTTPError(http.StatusBadRequest, "enabled_team_session_profile_ids must not contain duplicates")
			}
			seen[id] = struct{}{}
		}
	}

	// Get existing settings or create new one
	settings, err := c.repo.FindByName(ctx.Request().Context(), name)
	isNewSettings := err != nil
	if isNewSettings {
		exists, checkErr := c.repo.Exists(ctx.Request().Context(), name)
		if checkErr != nil || exists {
			return echo.NewHTTPError(http.StatusInternalServerError, "Failed to load settings")
		}
		// Create new settings if not exists
		settings = entities.NewSettings(name)
	}

	if err := updateModelConnections(settings, &req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}

	// Update Bedrock settings
	if req.Bedrock != nil {
		bedrock := entities.NewBedrockSettings(req.Bedrock.Enabled)
		bedrock.SetModel(req.Bedrock.Model)

		// Preserve existing credentials if new values are empty
		existingBedrock := settings.Bedrock()

		accessKeyID := req.Bedrock.AccessKeyID
		if accessKeyID == "" && existingBedrock != nil {
			accessKeyID = existingBedrock.AccessKeyID()
		}
		bedrock.SetAccessKeyID(accessKeyID)

		secretAccessKey := req.Bedrock.SecretAccessKey
		if secretAccessKey == "" && existingBedrock != nil {
			secretAccessKey = existingBedrock.SecretAccessKey()
		}
		bedrock.SetSecretAccessKey(secretAccessKey)

		roleARN := req.Bedrock.RoleARN
		if roleARN == "" && existingBedrock != nil {
			roleARN = existingBedrock.RoleARN()
		}
		bedrock.SetRoleARN(roleARN)

		profile := req.Bedrock.Profile
		if profile == "" && existingBedrock != nil {
			profile = existingBedrock.Profile()
		}
		bedrock.SetProfile(profile)

		settings.SetBedrock(bedrock)
	}

	// Update MCP servers settings
	if req.MCPServers != nil {
		// Get existing MCP servers for preserving secrets
		existingMCPServers := settings.MCPServers()

		mcpServers := entities.NewMCPServersSettings()
		for serverName, serverReq := range req.MCPServers {
			server := entities.NewMCPServer(serverName, serverReq.Type)
			server.SetURL(serverReq.URL)
			server.SetCommand(serverReq.Command)
			server.SetArgs(serverReq.Args)

			// Handle env: preserve existing values if new values are empty
			env := serverReq.Env
			if existingMCPServers != nil {
				if existingServer := existingMCPServers.GetServer(serverName); existingServer != nil {
					env = c.mergeSecrets(existingServer.Env(), serverReq.Env)
				}
			}
			server.SetEnv(env)

			// Handle headers: preserve existing values if new values are empty
			headers := serverReq.Headers
			if existingMCPServers != nil {
				if existingServer := existingMCPServers.GetServer(serverName); existingServer != nil {
					headers = c.mergeSecrets(existingServer.Headers(), serverReq.Headers)
				}
			}
			server.SetHeaders(headers)

			mcpServers.SetServer(serverName, server)
		}
		settings.SetMCPServers(mcpServers)
	}

	// Update Marketplaces settings
	if req.Marketplaces != nil {
		marketplaces := entities.NewMarketplacesSettings()
		for marketplaceName, marketplaceReq := range req.Marketplaces {
			marketplace := entities.NewMarketplace(marketplaceName)
			marketplace.SetURL(marketplaceReq.URL)
			marketplaces.SetMarketplace(marketplaceName, marketplace)
		}
		settings.SetMarketplaces(marketplaces)
	}

	// Update enabled plugins
	if req.EnabledPlugins != nil {
		settings.SetEnabledPlugins(req.EnabledPlugins)
	}
	if req.Skills != nil {
		settings.SetSkills(req.Skills)
	}

	// Update environment variables
	if req.EnvVars != nil {
		// Get existing env vars for preserving empty values
		existingEnvVars := settings.EnvVars()

		// Use mergeSecrets helper to preserve existing values when new value is empty
		envVars := c.mergeSecrets(existingEnvVars, req.EnvVars)
		settings.SetEnvVars(envVars)
	}

	// Update Claude Code OAuth Token
	if req.ClaudeCodeOAuthToken != nil {
		settings.SetClaudeCodeOAuthToken(*req.ClaudeCodeOAuthToken)
	}

	// Update preferred team ID
	if req.PreferredTeamID != nil {
		// Explicitly specified (empty string "" clears the setting)
		settings.SetPreferredTeamID(*req.PreferredTeamID)
	} else if isNewSettings {
		// Auto-select on first creation: if user belongs to exactly one team, set it
		if user.GitHubInfo() != nil {
			teams := user.GitHubInfo().Teams()
			if len(teams) == 1 {
				teamID := teams[0].Organization + "/" + teams[0].TeamSlug
				settings.SetPreferredTeamID(teamID)
			}
		}
	}

	if req.GitHubAppInstallationID != nil {
		installationID := strings.TrimSpace(*req.GitHubAppInstallationID)
		if installationID != "" {
			parsedID, err := strconv.ParseInt(installationID, 10, 64)
			if err != nil || parsedID <= 0 {
				return echo.NewHTTPError(http.StatusBadRequest, "github_app_installation_id must be a positive integer")
			}
		}
		settings.SetGitHubAppInstallationID(installationID)
	}

	// Update Slack User ID
	if req.SlackIdentity != nil {
		identity := req.SlackIdentity
		if name != string(user.ID()) {
			return echo.NewHTTPError(http.StatusBadRequest, "Slack identity is available only in personal settings")
		}
		if identity.ConnectionID == "" || identity.ConnectionID == "managed" || !slackIdentifierPattern.MatchString(identity.WorkspaceID) || !slackIdentifierPattern.MatchString(identity.MemberID) {
			return echo.NewHTTPError(http.StatusBadRequest, "custom Slack identity requires connection_id, workspace_id, and member_id")
		}
		if current := settings.SlackIdentity(); current != nil && (current.ConnectionID != identity.ConnectionID || current.WorkspaceID != identity.WorkspaceID || current.MemberID != identity.MemberID) {
			return echo.NewHTTPError(http.StatusConflict, "clear the existing Slack identity before registering another identity")
		}
		settings.SetSlackIdentity(&entities.SlackMemberIdentity{ConnectionID: identity.ConnectionID, WorkspaceID: identity.WorkspaceID, MemberID: identity.MemberID, Assurance: "manual_custom", VerifiedAt: time.Now().UTC()})
		settings.SetSlackChallenge(nil)
	}

	if req.SlackUserID != nil {
		if current := settings.SlackIdentity(); current != nil && current.MemberID != *req.SlackUserID {
			settings.SetSlackIdentity(nil)
			settings.SetSlackChallenge(nil)
		}
		settings.SetSlackUserID(*req.SlackUserID)

		if c.notificationSvc != nil {
			channels := settings.NotificationChannels()
			slackEnabled := len(channels) == 0 || containsString(channels, "slack")
			if *req.SlackUserID == "" {
				_ = c.notificationSvc.DeleteSlackSubscription(string(user.ID()))
			} else if slackEnabled {
				if _, err := c.notificationSvc.SubscribeSlack(user, *req.SlackUserID); err != nil {
					log.Printf("[SETTINGS] Failed to create Slack subscription: %v", err)
				}
			}
		}
	}

	// Update notification channels — toggle Active on existing subscriptions instead of deleting them
	if req.NotificationChannels != nil {
		settings.SetNotificationChannels(*req.NotificationChannels)

		if c.notificationSvc != nil {
			userID := string(user.ID())
			channels := *req.NotificationChannels
			// len == 0 means all channels enabled (backward compat)
			slackEnabled := len(channels) == 0 || containsString(channels, "slack")
			webEnabled := len(channels) == 0 || containsString(channels, "web")

			if err := c.notificationSvc.SetSubscriptionTypeActive(userID, notification.SubscriptionTypeSlack, slackEnabled); err != nil {
				log.Printf("[SETTINGS] Failed to update Slack subscription active state: %v", err)
			}
			if err := c.notificationSvc.SetSubscriptionTypeActive(userID, notification.SubscriptionTypeWebPush, webEnabled); err != nil {
				log.Printf("[SETTINGS] Failed to update WebPush subscription active state: %v", err)
			}
		}
	}

	var removedExternalManagers []entities.ExternalSessionManagerEntry
	type externalManagerUpdate struct {
		current entities.ExternalSessionManagerEntry
	}
	var updatedExternalManagers []externalManagerUpdate
	// Update already-enrolled external session managers. New registrations are
	// accepted only through the one-time enrollment-token API.
	if req.ExternalSessionManagers != nil {
		existing := make(map[string]entities.ExternalSessionManagerEntry)
		for _, e := range settings.ExternalSessionManagers() {
			existing[e.ID] = e
		}

		updated := make([]entities.ExternalSessionManagerEntry, 0, len(*req.ExternalSessionManagers))
		retained := make(map[string]bool, len(*req.ExternalSessionManagers))
		for _, m := range *req.ExternalSessionManagers {
			if m.ID == "" {
				return echo.NewHTTPError(http.StatusBadRequest, "external session managers must be enrolled with a registration token")
			}
			prev, ok := existing[m.ID]
			if !ok || prev.HMACSecret == "" {
				return echo.NewHTTPError(http.StatusBadRequest, "external session manager is not enrolled")
			}
			entry := entities.ExternalSessionManagerEntry{
				ID:                 m.ID,
				InstanceID:         m.InstanceID,
				Name:               m.Name,
				HMACSecret:         prev.HMACSecret,
				Labels:             m.Labels,
				BindingSubjectType: prev.BindingSubjectType, BindingSubjectID: prev.BindingSubjectID,
			}
			// Pool membership is owned exclusively by PoolSupplier resources.
			// Preserve deprecated stored fields only during rolling upgrades.
			entry.Pool, entry.PoolEnabled = prev.Pool, prev.PoolEnabled
			entry.AutomaticAssignmentEnabled = prev.AutomaticAssignmentEnabled
			entry.LegacySchedulable, entry.LegacyDefault = prev.LegacySchedulable, prev.LegacyDefault
			retained[m.ID] = true
			// These fields are owned by the daemon registration/heartbeat API and
			// must survive a legacy settings update.
			entry.Version = prev.Version
			entry.ActiveSessions = prev.ActiveSessions
			entry.LastHeartbeatAt = prev.LastHeartbeatAt
			updated = append(updated, entry)
			updatedExternalManagers = append(updatedExternalManagers, externalManagerUpdate{current: entry})
		}
		// Pending one-time enrollments are not returned by settings responses and
		// must survive unrelated settings saves.
		for _, prev := range existing {
			if prev.HMACSecret == "" && prev.EnrollmentTokenHash != "" {
				updated = append(updated, prev)
			}
			if prev.HMACSecret != "" && !retained[prev.ID] {
				removedExternalManagers = append(removedExternalManagers, prev)
			}
		}
		settings.SetExternalSessionManagers(updated)
	}

	if req.DefaultSessionProfileID != nil {
		settings.SetDefaultSessionProfileID(*req.DefaultSessionProfileID)
	}
	if req.EnabledTeamProfileIDs != nil {
		settings.SetEnabledTeamSessionProfileIDs(*req.EnabledTeamProfileIDs)
	}
	if req.GitHubRepositories != nil {
		repositories, err := normalizeRepositoryPatterns(*req.GitHubRepositories)
		if err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		settings.SetGitHubRepositories(repositories)
	}
	if req.DefaultAgentType != nil {
		if !isValidDefaultAgentType(*req.DefaultAgentType) {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid default_agent_type")
		}
		settings.SetDefaultAgentType(*req.DefaultAgentType)
	}
	if req.AutoSuspend != nil {
		if err := req.AutoSuspend.Validate(); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid_auto_suspend_settings: "+err.Error())
		}
		settings.SetAutoSuspend(req.AutoSuspend)
	}

	// Determine and set auth_mode
	authMode := c.determineAuthMode(settings, req.AuthMode)
	settings.SetAuthMode(authMode)

	// Validate
	if err := settings.Validate(); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}

	// Save
	if err := c.repo.Save(ctx.Request().Context(), settings); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to save settings")
	}
	for _, manager := range removedExternalManagers {
		if err := c.deleteExternalManagerRegistration(ctx.Request().Context(), manager); err != nil {
			return echo.NewHTTPError(http.StatusConflict, "settings saved but manager cleanup failed").SetInternal(err)
		}
	}
	for _, update := range updatedExternalManagers {
		if err := c.syncExternalManager(ctx.Request().Context(), update.current); err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "settings saved but manager sync failed").SetInternal(err)
		}
	}

	return ctx.JSON(http.StatusOK, c.toResponse(settings))
}

func (c *SettingsController) ClearSlackIdentity(ctx echo.Context) error {
	user := auth.GetUserFromContext(ctx)
	name := urlutil.DecodeSlashParam(ctx.Param("name"))
	if user == nil || name != string(user.ID()) {
		return echo.NewHTTPError(http.StatusForbidden, "personal settings are required")
	}
	c.slackIdentityMu.Lock()
	defer c.slackIdentityMu.Unlock()
	settings, err := c.repo.FindByName(ctx.Request().Context(), name)
	if err != nil {
		return echo.NewHTTPError(http.StatusNotFound, "settings not found")
	}
	settings.SetSlackIdentity(nil)
	settings.SetSlackChallenge(nil)
	if err := c.repo.Save(ctx.Request().Context(), settings); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to clear Slack identity")
	}
	return ctx.NoContent(http.StatusNoContent)
}

// DeleteSettings handles DELETE /settings/:name
func (c *SettingsController) DeleteSettings(ctx echo.Context) error {
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}

	name := urlutil.DecodeSlashParam(ctx.Param("name"))
	if name == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "Name is required")
	}

	// Check modify permission
	if !c.canModify(user, name) {
		return echo.NewHTTPError(http.StatusForbidden, "Access denied")
	}

	settings, _ := c.repo.FindByName(ctx.Request().Context(), name)
	err := c.repo.Delete(ctx.Request().Context(), name)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			return echo.NewHTTPError(http.StatusNotFound, "Settings not found")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "Failed to delete settings")
	}
	if settings != nil {
		for _, manager := range settings.ExternalSessionManagers() {
			if manager.HMACSecret != "" {
				if cleanupErr := c.deleteExternalManagerRegistration(ctx.Request().Context(), manager); cleanupErr != nil {
					return echo.NewHTTPError(http.StatusConflict, "settings deleted but manager cleanup failed").SetInternal(cleanupErr)
				}
			}
		}
	}

	return ctx.JSON(http.StatusOK, map[string]bool{
		"success": true,
	})
}

// canAccess checks if the user can access settings for the given name
func (c *SettingsController) canAccess(user *entities.User, name string) bool {
	log.Printf("[SETTINGS_ACCESS] Checking access for user=%s, userType=%s, requestedName=%s", user.ID(), user.UserType(), name)

	// "base" is admin-only (global base settings)
	if name == BaseSettingsName {
		if user.IsAdmin() {
			log.Printf("[SETTINGS_ACCESS] GRANTED: user=%s is admin, accessing base settings", user.ID())
			return true
		}
		log.Printf("[SETTINGS_ACCESS] DENIED: user=%s is not admin, base settings are admin-only", user.ID())
		return false
	}

	// Check if it's the user's own settings
	if string(user.ID()) == name {
		log.Printf("[SETTINGS_ACCESS] GRANTED: user=%s owns settings (userID match)", user.ID())
		return true
	}
	// Administrators may manage shared team settings, but personal settings
	// remain private even from the administrator role.
	if user.IsAdmin() && strings.Contains(name, "/") {
		return true
	}

	// Check if user belongs to the team
	if user.GitHubInfo() != nil {
		teams := user.GitHubInfo().Teams()
		log.Printf("[SETTINGS_ACCESS] User has %d teams", len(teams))
		for _, team := range teams {
			teamName := team.Organization + "/" + team.TeamSlug
			log.Printf("[SETTINGS_ACCESS] Checking team: name=%q, role=%s", teamName, team.Role)
			if teamName == name {
				log.Printf("[SETTINGS_ACCESS] GRANTED: user=%s is member of team %s", user.ID(), teamName)
				return true
			}
		}
	} else {
		log.Printf("[SETTINGS_ACCESS] User has no GitHubInfo")
	}

	log.Printf("[SETTINGS_ACCESS] DENIED: user=%s has no access to settings %q", user.ID(), name)
	return false
}

// canModify checks if the user can modify settings for the given name
func (c *SettingsController) canModify(user *entities.User, name string) bool {
	log.Printf("[SETTINGS_MODIFY] Checking modify permission for user=%s, userType=%s, requestedName=%s", user.ID(), user.UserType(), name)

	// "base" is admin-only (global base settings)
	if name == BaseSettingsName {
		if user.IsAdmin() {
			log.Printf("[SETTINGS_MODIFY] GRANTED: user=%s is admin, modifying base settings", user.ID())
			return true
		}
		log.Printf("[SETTINGS_MODIFY] DENIED: user=%s is not admin, base settings are admin-only", user.ID())
		return false
	}

	// Check if it's the user's own settings
	if string(user.ID()) == name {
		log.Printf("[SETTINGS_MODIFY] GRANTED: user=%s owns settings (userID match)", user.ID())
		return true
	}
	if user.IsAdmin() && strings.Contains(name, "/") {
		return true
	}

	// Check if user belongs to the team (any team member can modify)
	if user.GitHubInfo() != nil {
		teams := user.GitHubInfo().Teams()
		log.Printf("[SETTINGS_MODIFY] User has %d teams", len(teams))
		for _, team := range teams {
			teamName := team.Organization + "/" + team.TeamSlug
			log.Printf("[SETTINGS_MODIFY] Checking team: name=%q, role=%s", teamName, team.Role)
			if teamName == name {
				log.Printf("[SETTINGS_MODIFY] GRANTED: user=%s is member of team %s", user.ID(), teamName)
				return true
			}
		}
	} else {
		log.Printf("[SETTINGS_MODIFY] User has no GitHubInfo")
	}

	log.Printf("[SETTINGS_MODIFY] DENIED: user=%s has no modify permission for settings %q", user.ID(), name)
	return false
}

// determineAuthMode determines the auth mode based on request and available credentials
func (c *SettingsController) determineAuthMode(settings *entities.Settings, requestedMode *string) entities.AuthMode {
	if connection := settings.ClaudeConnection(); connection != nil {
		return entities.AuthMode(connection.Mode)
	}
	// 1. If explicitly specified, use that mode (if credentials are available)
	if requestedMode != nil && *requestedMode != "" {
		mode := entities.AuthMode(*requestedMode)
		switch mode {
		case entities.AuthModeOAuth:
			if settings.HasClaudeCodeOAuthToken() {
				return entities.AuthModeOAuth
			}
		case entities.AuthModeBedrock:
			if bedrock := settings.Bedrock(); bedrock != nil && bedrock.Enabled() {
				return entities.AuthModeBedrock
			}
		}
		// Requested mode's credentials not available, fall through to auto-detection
	}

	// 2. Auto-detect: OAuth takes priority
	if settings.HasClaudeCodeOAuthToken() {
		return entities.AuthModeOAuth
	}
	if bedrock := settings.Bedrock(); bedrock != nil && bedrock.Enabled() {
		return entities.AuthModeBedrock
	}

	// 3. No credentials available
	return ""
}

// toResponse converts Settings entity to response
func (c *SettingsController) toResponse(settings *entities.Settings) *SettingsResponse {
	resp := &SettingsResponse{
		CodexConnection:                settings.CodexConnection(),
		ClaudeConnection:               settings.ClaudeConnection(),
		DefaultOpenAIBaseURL:           strings.TrimSpace(os.Getenv("OPENAI_BASE_URL")),
		DefaultAnthropicBaseURL:        strings.TrimSpace(os.Getenv("ANTHROPIC_BASE_URL")),
		Name:                           settings.Name(),
		HasClaudeCodeOAuthToken:        settings.HasClaudeCodeOAuthToken(),
		AuthMode:                       string(settings.AuthMode()),
		SlackIdentityChallengeRequired: c.requireSlackIdentityChallenge,
		CreatedAt:                      settings.CreatedAt().Format("2006-01-02T15:04:05Z07:00"),
		UpdatedAt:                      settings.UpdatedAt().Format("2006-01-02T15:04:05Z07:00"),
	}

	if bedrock := settings.Bedrock(); bedrock != nil {
		resp.Bedrock = &BedrockSettingsResponse{
			Enabled: bedrock.Enabled(),
			Model:   bedrock.Model(),
			// AccessKeyID and SecretAccessKey are not returned for security reasons
			RoleARN: bedrock.RoleARN(),
			Profile: bedrock.Profile(),
		}
	}

	if mcpServers := settings.MCPServers(); mcpServers != nil && !mcpServers.IsEmpty() {
		resp.MCPServers = make(map[string]*MCPServerResponse)
		for name, server := range mcpServers.Servers() {
			resp.MCPServers[name] = &MCPServerResponse{
				Type:       server.Type(),
				URL:        server.URL(),
				Command:    server.Command(),
				Args:       server.Args(),
				EnvKeys:    server.EnvKeys(),
				HeaderKeys: server.HeaderKeys(),
			}
		}
	}

	if marketplaces := settings.Marketplaces(); marketplaces != nil && !marketplaces.IsEmpty() {
		resp.Marketplaces = make(map[string]*MarketplaceResponse)
		for name, marketplace := range marketplaces.Marketplaces() {
			resp.Marketplaces[name] = &MarketplaceResponse{
				URL: marketplace.URL(),
			}
		}
	}

	if plugins := settings.EnabledPlugins(); len(plugins) > 0 {
		resp.EnabledPlugins = plugins
	}
	if skills := settings.Skills(); len(skills) > 0 {
		resp.Skills = skills
	}

	if envVarKeys := settings.EnvVarKeys(); len(envVarKeys) > 0 {
		resp.EnvVarKeys = envVarKeys
	}

	resp.PreferredTeamID = settings.PreferredTeamID()
	resp.GitHubAppInstallationID = settings.GitHubAppInstallationID()
	resp.GitHubRepositories = settings.GitHubRepositories()
	resp.SlackUserID = settings.SlackUserID()
	resp.SlackIdentity = settings.SlackIdentity()
	resp.NotificationChannels = settings.NotificationChannels()
	resp.DefaultSessionProfileID = settings.DefaultSessionProfileID()
	resp.EnabledTeamProfileIDs = settings.EnabledTeamSessionProfileIDs()
	resp.DefaultAgentType = settings.DefaultAgentType()
	resp.AutoSuspend = settings.AutoSuspend()

	// External session managers: never return the HMAC secret — indicate only whether one is set.
	if managers := settings.ExternalSessionManagers(); len(managers) > 0 {
		resp.ExternalSessionManagers = make([]ExternalSessionManagerResponse, 0, len(managers))
		for _, m := range managers {
			if m.HMACSecret == "" {
				continue
			}
			resp.ExternalSessionManagers = append(resp.ExternalSessionManagers, ExternalSessionManagerResponse{
				ID:                 m.ID,
				InstanceID:         m.InstanceID,
				Name:               m.Name,
				HasConnectionToken: m.HMACSecret != "",
				Labels:             m.Labels,
				Version:            m.Version,
				ActiveSessions:     m.ActiveSessions,
				LastHeartbeatAt:    timePtrUnlessZero(m.LastHeartbeatAt),
			})
		}
	}

	return resp
}

func isValidDefaultAgentType(agentType string) bool {
	switch agentType {
	case "", "auto", "claude-acp", "codex-acp", "pi", "cursor", "antigravity":
		return true
	default:
		return false
	}
}

// mergeSecrets merges existing and new secret maps.
// Keys in new with non-empty values are added or updated.
// Keys in new with empty string values are deleted from the result.
// Keys in existing that are not present in new are preserved.
func (c *SettingsController) mergeSecrets(existing, new map[string]string) map[string]string {
	if new == nil {
		return existing
	}
	if existing == nil {
		// Filter out empty strings (nothing to delete when existing is nil)
		result := make(map[string]string)
		for k, v := range new {
			if v != "" {
				result[k] = v
			}
		}
		return result
	}

	// Start with all existing keys preserved
	result := make(map[string]string)
	for k, v := range existing {
		result[k] = v
	}

	// Apply changes from new (empty strings delete the key)
	for k, v := range new {
		if v != "" {
			// Non-empty value adds or updates the key
			result[k] = v
		} else {
			// Empty string deletes the key
			delete(result, k)
		}
	}
	return result
}

// generateSettingsESMSecret generates a random hex HMAC secret of the given byte length
func generateSettingsESMSecret(length int) (string, error) {
	b := make([]byte, length)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
