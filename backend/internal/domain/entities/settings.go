package entities

import (
	"fmt"
	"slices"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/modelprovider"
)

const maxAutoSuspendMinutes = 7 * 24 * 60

// AutoSuspendSettings controls automatic suspension of idle persistent sessions.
type AutoSuspendSettings struct {
	Enabled            bool `json:"enabled"`
	IdleTimeoutMinutes int  `json:"idle_timeout_minutes"`
}

func (a *AutoSuspendSettings) Validate() error {
	if a == nil || !a.Enabled {
		return nil
	}
	if a.IdleTimeoutMinutes < 1 || a.IdleTimeoutMinutes > maxAutoSuspendMinutes {
		return fmt.Errorf("idle_timeout_minutes must be between 1 and %d", maxAutoSuspendMinutes)
	}
	return nil
}

// AuthMode represents the authentication mode for Claude Code
type AuthMode string

const (
	// AuthModeOAuth uses Claude Code OAuth token
	AuthModeOAuth AuthMode = "oauth"
	// AuthModeBedrock uses AWS Bedrock
	AuthModeBedrock             AuthMode = "bedrock"
	AuthModeAnthropicCompatible AuthMode = "anthropic_compatible"
)

// BedrockSettings represents AWS Bedrock configuration
type BedrockSettings struct {
	enabled         bool
	model           string
	accessKeyID     string
	secretAccessKey string
	roleARN         string
	profile         string
}

// NewBedrockSettings creates a new BedrockSettings
func NewBedrockSettings(enabled bool) *BedrockSettings {
	return &BedrockSettings{
		enabled: enabled,
	}
}

// Enabled returns whether Bedrock is enabled
func (b *BedrockSettings) Enabled() bool {
	return b.enabled
}

// Model returns the model ID
func (b *BedrockSettings) Model() string {
	return b.model
}

// AccessKeyID returns the AWS access key ID
func (b *BedrockSettings) AccessKeyID() string {
	return b.accessKeyID
}

// SecretAccessKey returns the AWS secret access key
func (b *BedrockSettings) SecretAccessKey() string {
	return b.secretAccessKey
}

// RoleARN returns the AWS role ARN for AssumeRole
func (b *BedrockSettings) RoleARN() string {
	return b.roleARN
}

// Profile returns the AWS profile name
func (b *BedrockSettings) Profile() string {
	return b.profile
}

// SetModel sets the model ID
func (b *BedrockSettings) SetModel(model string) {
	b.model = model
}

// SetAccessKeyID sets the AWS access key ID
func (b *BedrockSettings) SetAccessKeyID(accessKeyID string) {
	b.accessKeyID = accessKeyID
}

// SetSecretAccessKey sets the AWS secret access key
func (b *BedrockSettings) SetSecretAccessKey(secretAccessKey string) {
	b.secretAccessKey = secretAccessKey
}

// SetRoleARN sets the AWS role ARN
func (b *BedrockSettings) SetRoleARN(roleARN string) {
	b.roleARN = roleARN
}

// SetProfile sets the AWS profile name
func (b *BedrockSettings) SetProfile(profile string) {
	b.profile = profile
}

// Validate validates the BedrockSettings
func (b *BedrockSettings) Validate() error {
	return nil
}

// ExternalSessionManagerEntry represents a registered external session manager (External Session Manager)
type ExternalSessionManagerEntry struct {
	ID                  string            `json:"id"`
	InstanceID          string            `json:"instance_id,omitempty"`
	Name                string            `json:"name"`
	HMACSecret          string            `json:"hmac_secret,omitempty"`
	Labels              map[string]string `json:"labels,omitempty"`
	Version             string            `json:"version,omitempty"`
	ActiveSessions      int               `json:"active_sessions,omitempty"`
	LastHeartbeatAt     time.Time         `json:"last_heartbeat_at,omitempty"`
	EnrollmentTokenHash string            `json:"enrollment_token_hash,omitempty"`
	EnrollmentExpiresAt time.Time         `json:"enrollment_expires_at,omitempty"`
	Pool                string            `json:"pool,omitempty"`
	BindingSubjectType  string            `json:"binding_subject_type,omitempty"`
	BindingSubjectID    string            `json:"binding_subject_id,omitempty"`
	// PoolEnabled makes the manager's pool available for explicit selection.
	// A nil value preserves compatibility with settings saved before this field existed.
	PoolEnabled *bool `json:"pool_enabled,omitempty"`
	// AutomaticAssignmentEnabled also allows the resolver to select the pool implicitly.
	AutomaticAssignmentEnabled bool `json:"automatic_assignment_enabled,omitempty"`
	// LegacySchedulable preserves settings written by the prerelease schedulable API.
	LegacySchedulable bool `json:"schedulable,omitempty"`
	// LegacyDefault preserves backward compatibility with settings written before
	// automatic_assignment_enabled replaced default. It is never exposed by the public API.
	LegacyDefault bool `json:"default,omitempty"`
}

// IsAutomaticAssignmentEnabled accepts both former field names so existing
// installations keep routing sessions until their settings are saved again.
func (e ExternalSessionManagerEntry) IsAutomaticAssignmentEnabled() bool {
	return e.AutomaticAssignmentEnabled || e.LegacySchedulable || e.LegacyDefault
}

// IsPoolEnabled keeps previously auto-assignable managers available after the
// independent pool_enabled setting is introduced.
func (e ExternalSessionManagerEntry) IsPoolEnabled() bool {
	if e.PoolEnabled != nil {
		return *e.PoolEnabled
	}
	return e.IsAutomaticAssignmentEnabled()
}

// Settings represents user or team settings
type Settings struct {
	SecretBindings          []SecretBinding `json:"-"`
	codexConnection         *modelprovider.Connection
	claudeConnection        *modelprovider.Connection
	name                    string
	bedrock                 *BedrockSettings
	mcpServers              *MCPServersSettings
	marketplaces            *MarketplacesSettings
	claudeCodeOAuthToken    string            // Claude Code OAuth token
	authMode                AuthMode          // Authentication mode (oauth or bedrock)
	enabledPlugins          []string          // plugin@marketplace format (e.g., "commit@claude-plugins-official")
	skills                  []string          // skills.sh package sources (e.g., "owner/repository")
	envVars                 map[string]string // Custom environment variables
	preferredTeamID         string            // "org/team-slug" format; if set, only this team's settings are used
	githubAppInstallationID string            // GitHub App installation ID used for team sessions
	githubRepositories      []string          // Additional repositories available to scoped sessions through the GitHub App broker
	slackUserID             string            // Slack DM notification user ID
	slackIdentity           *SlackMemberIdentity
	settingsRevision        string
	slackChallenge          *SlackIdentityChallenge
	slackHomeChannelEnabled bool     // Allow the verified Slack identity to operate personal sessions from DM
	notificationChannels    []string // Active notification channels (e.g. "web", "slack")
	externalSessionManagers []ExternalSessionManagerEntry
	defaultSessionProfileID string            // ID of the default session profile for this tenant
	enabledTeamProfileIDs   []string          // Team profiles opted into personal-session selection
	teamProfileCredentials  map[string]string // Per-profile credential source for personal use; absent preserves legacy team credentials
	defaultAgentType        string            // Agent type used when a session does not specify one
	autoSuspend             *AutoSuspendSettings
	secretSettings          []SecretSetting
	pendingSecretDetaches   []string
	createdAt               time.Time
	updatedAt               time.Time
}

type SlackMemberIdentity struct {
	ConnectionID string    `json:"connection_id"`
	WorkspaceID  string    `json:"workspace_id"`
	MemberID     string    `json:"member_id"`
	Assurance    string    `json:"assurance"`
	VerifiedAt   time.Time `json:"verified_at"`
}

// SlackIdentityChallenge is persisted but never projected by settings APIs.
type SlackIdentityChallenge struct {
	Lookup, WorkspaceID, Salt, Hash string
	ExpiresAt                       time.Time
	AttemptsRemaining               int
}

// SecretProjection controls whether one key from a SecretSetting is exposed to
// agent sessions. An empty Type keeps the value server-side only.
type SecretProjection struct {
	Key         string `json:"key"`
	Type        string `json:"type"` // "", "env", or "file"
	EnvName     string `json:"env_name,omitempty"`
	Path        string `json:"path,omitempty"`
	Permissions string `json:"permissions,omitempty"`
}

// SecretSetting is a named, settings-scoped collection of encrypted values.
// Values are never serialized directly by API response DTOs.
type SecretSetting struct {
	ID          string
	Name        string
	Tags        []string
	Values      map[string]string
	Projections []SecretProjection
	Version     int64
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// SecretSettings returns a deep copy of the configured secrets.
func (s *Settings) SecretSettings() []SecretSetting {
	result := make([]SecretSetting, len(s.secretSettings))
	for i := range s.secretSettings {
		result[i] = cloneSecretSetting(s.secretSettings[i])
	}
	return result
}

// SetSecretSettings replaces all settings-scoped secrets.
func (s *Settings) SetSecretSettings(values []SecretSetting) {
	s.secretSettings = make([]SecretSetting, len(values))
	for i := range values {
		s.secretSettings[i] = cloneSecretSetting(values[i])
	}
	s.updatedAt = time.Now()
}

func cloneSecretSetting(value SecretSetting) SecretSetting {
	result := value
	result.Values = make(map[string]string, len(value.Values))
	for key, item := range value.Values {
		result.Values[key] = item
	}
	result.Tags = slices.Clone(value.Tags)
	result.Projections = append([]SecretProjection(nil), value.Projections...)
	return result
}

// NewSettings creates a new Settings
func NewSettings(name string) *Settings {
	now := time.Now()
	return &Settings{
		name:      name,
		createdAt: now,
		updatedAt: now,
	}
}

// Name returns the settings name (user or team name)
func (s *Settings) Name() string {
	return s.name
}

// SetName sets the settings name.
// This is used to populate the name from the URL parameter or storage metadata
// when it is missing from the stored JSON (e.g. for legacy entries).
func (s *Settings) SetName(name string) {
	s.name = name
}

// Bedrock returns the Bedrock settings
func (s *Settings) Bedrock() *BedrockSettings {
	return s.bedrock
}

// CreatedAt returns the creation time
func (s *Settings) CreatedAt() time.Time {
	return s.createdAt
}

// UpdatedAt returns the last update time
func (s *Settings) UpdatedAt() time.Time {
	return s.updatedAt
}

// SetBedrock sets the Bedrock settings
func (s *Settings) SetBedrock(bedrock *BedrockSettings) {
	s.bedrock = bedrock
	s.updatedAt = time.Now()
}

// MCPServers returns the MCP servers settings
func (s *Settings) MCPServers() *MCPServersSettings {
	return s.mcpServers
}

// SetMCPServers sets the MCP servers settings
func (s *Settings) SetMCPServers(mcpServers *MCPServersSettings) {
	s.mcpServers = mcpServers
	s.updatedAt = time.Now()
}

// Marketplaces returns the marketplaces settings
func (s *Settings) Marketplaces() *MarketplacesSettings {
	return s.marketplaces
}

// SetMarketplaces sets the marketplaces settings
func (s *Settings) SetMarketplaces(marketplaces *MarketplacesSettings) {
	s.marketplaces = marketplaces
	s.updatedAt = time.Now()
}

// EnabledPlugins returns the list of enabled plugins in "plugin@marketplace" format
func (s *Settings) EnabledPlugins() []string {
	return s.enabledPlugins
}

// SetEnabledPlugins sets the list of enabled plugins in "plugin@marketplace" format
func (s *Settings) SetEnabledPlugins(plugins []string) {
	s.enabledPlugins = append([]string(nil), plugins...)
	s.updatedAt = time.Now()
}

// Skills returns the configured skills.sh package sources.
func (s *Settings) Skills() []string { return append([]string(nil), s.skills...) }

// SetSkills replaces the configured skills.sh package sources.
func (s *Settings) SetSkills(skills []string) {
	s.skills = append([]string(nil), skills...)
	s.updatedAt = time.Now()
}

// SetCreatedAt sets the creation time (for loading from storage)
func (s *Settings) SetCreatedAt(t time.Time) {
	s.createdAt = t
}

// SetUpdatedAt sets the update time (for loading from storage)
func (s *Settings) SetUpdatedAt(t time.Time) {
	s.updatedAt = t
}

// ClaudeCodeOAuthToken returns the Claude Code OAuth token
func (s *Settings) ClaudeCodeOAuthToken() string {
	return s.claudeCodeOAuthToken
}

// SetClaudeCodeOAuthToken sets the Claude Code OAuth token
func (s *Settings) SetClaudeCodeOAuthToken(token string) {
	s.claudeCodeOAuthToken = token
	s.updatedAt = time.Now()
}

// HasClaudeCodeOAuthToken returns true if a Claude Code OAuth token is set
func (s *Settings) HasClaudeCodeOAuthToken() bool {
	return s.claudeCodeOAuthToken != ""
}

// AuthMode returns the authentication mode
func (s *Settings) AuthMode() AuthMode {
	return s.authMode
}

// SetAuthMode sets the authentication mode
func (s *Settings) SetAuthMode(mode AuthMode) {
	s.authMode = mode
	s.updatedAt = time.Now()
}

// EnvVars returns the custom environment variables
func (s *Settings) EnvVars() map[string]string {
	return s.envVars
}

// SetEnvVars sets the custom environment variables
func (s *Settings) SetEnvVars(envVars map[string]string) {
	if envVars == nil {
		s.envVars = make(map[string]string)
	} else {
		s.envVars = envVars
	}
	s.updatedAt = time.Now()
}

// EnvVarKeys returns a sorted list of environment variable keys (values are not included)
func (s *Settings) EnvVarKeys() []string {
	if len(s.envVars) == 0 {
		return nil
	}
	keys := make([]string, 0, len(s.envVars))
	for k := range s.envVars {
		keys = append(keys, k)
	}
	// Sort keys for consistent output
	for i := 0; i < len(keys)-1; i++ {
		for j := i + 1; j < len(keys); j++ {
			if keys[i] > keys[j] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	return keys
}

// PreferredTeamID returns the preferred team ID
func (s *Settings) PreferredTeamID() string {
	return s.preferredTeamID
}

// SetPreferredTeamID sets the preferred team ID
func (s *Settings) SetPreferredTeamID(id string) {
	s.preferredTeamID = id
	s.updatedAt = time.Now()
}

// GitHubAppInstallationID returns the GitHub App installation ID for this settings scope.
func (s *Settings) GitHubAppInstallationID() string {
	return s.githubAppInstallationID
}

// SetGitHubAppInstallationID sets the GitHub App installation ID for this settings scope.
func (s *Settings) SetGitHubAppInstallationID(id string) {
	s.githubAppInstallationID = id
	s.updatedAt = time.Now()
}

// SlackUserID returns the Slack user ID for DM notifications
func (s *Settings) SlackUserID() string {
	return s.slackUserID
}

// SetSlackUserID sets the Slack user ID for DM notifications
func (s *Settings) SetSlackUserID(id string) {
	s.slackUserID = id
	s.updatedAt = time.Now()
}

func (s *Settings) SlackIdentity() *SlackMemberIdentity { return s.slackIdentity }
func (s *Settings) SetSlackIdentity(identity *SlackMemberIdentity) {
	s.slackIdentity = identity
	// Completing the managed Slack DM challenge is the opt-in for personal
	// session control. This also migrates existing verified identities when
	// their persisted settings are read. Unlinking remains the way to revoke it.
	s.slackHomeChannelEnabled = identity != nil && identity.ConnectionID == "managed" && identity.Assurance == "dm_verified"
	s.updatedAt = time.Now()
}
func (s *Settings) SlackChallenge() *SlackIdentityChallenge { return s.slackChallenge }
func (s *Settings) SetSlackChallenge(challenge *SlackIdentityChallenge) {
	s.slackChallenge = challenge
	s.updatedAt = time.Now()
}

// SlackHomeChannelEnabled reports whether the DM-verified Slack identity may
// create and operate sessions in this user's personal scope.
func (s *Settings) SlackHomeChannelEnabled() bool { return s.slackHomeChannelEnabled }

// SetSlackHomeChannelEnabled changes only the home-channel grant. Identity
// verification remains a separate concern and is validated by Settings.Validate.
func (s *Settings) SetSlackHomeChannelEnabled(enabled bool) {
	s.slackHomeChannelEnabled = enabled
	s.updatedAt = time.Now()
}

// NotificationChannels returns the list of active notification channels
func (s *Settings) NotificationChannels() []string {
	return s.notificationChannels
}

// SetNotificationChannels sets the list of active notification channels
func (s *Settings) SetNotificationChannels(channels []string) {
	s.notificationChannels = channels
	s.updatedAt = time.Now()
}

// ExternalSessionManagers returns the list of registered external session managers
func (s *Settings) ExternalSessionManagers() []ExternalSessionManagerEntry {
	return s.externalSessionManagers
}

// SetExternalSessionManagers sets the list of external session managers
func (s *Settings) SetExternalSessionManagers(managers []ExternalSessionManagerEntry) {
	s.externalSessionManagers = managers
	s.updatedAt = time.Now()
}

// Validate validates the Settings
func (s *Settings) Validate() error {
	// Note: name is not validated here because it is always set from the URL parameter
	// or derived from Kubernetes Secret metadata, not from the stored JSON.

	if s.bedrock != nil {
		if err := s.bedrock.Validate(); err != nil {
			return err
		}
	}

	if s.mcpServers != nil {
		if err := s.mcpServers.Validate(); err != nil {
			return err
		}
	}

	if s.marketplaces != nil {
		if err := s.marketplaces.Validate(); err != nil {
			return err
		}
	}
	if err := s.autoSuspend.Validate(); err != nil {
		return fmt.Errorf("invalid auto_suspend settings: %w", err)
	}
	if identity := s.slackIdentity; identity != nil {
		if identity.ConnectionID == "" || identity.WorkspaceID == "" || identity.MemberID == "" || identity.VerifiedAt.IsZero() {
			return fmt.Errorf("invalid Slack identity binding")
		}
		switch identity.Assurance {
		case "dm_verified":
			if identity.ConnectionID != "managed" {
				return fmt.Errorf("dm_verified Slack identity must use managed connection")
			}
		case "manual_custom":
			if identity.ConnectionID == "managed" {
				return fmt.Errorf("manual_custom Slack identity must use a custom connection")
			}
		default:
			return fmt.Errorf("invalid Slack identity assurance")
		}
	}
	if s.slackHomeChannelEnabled {
		identity := s.slackIdentity
		if identity == nil || identity.Assurance != "dm_verified" || identity.ConnectionID != "managed" {
			return fmt.Errorf("Slack home channel requires a DM-verified managed Slack identity")
		}
	}
	if challenge := s.slackChallenge; challenge != nil {
		if challenge.Lookup == "" || challenge.WorkspaceID == "" || challenge.Salt == "" || challenge.Hash == "" || challenge.ExpiresAt.IsZero() || challenge.AttemptsRemaining < 1 || challenge.AttemptsRemaining > 5 {
			return fmt.Errorf("invalid Slack identity challenge")
		}
	}

	return nil
}

// DefaultSessionProfileID returns the default session profile ID for this tenant
func (s *Settings) DefaultSessionProfileID() string {
	return s.defaultSessionProfileID
}

// SetDefaultSessionProfileID sets the default session profile ID for this tenant
func (s *Settings) SetDefaultSessionProfileID(id string) {
	s.defaultSessionProfileID = id
	s.updatedAt = time.Now()
}

// EnabledTeamSessionProfileIDs returns team profiles opted into personal use.
func (s *Settings) EnabledTeamSessionProfileIDs() []string {
	return append([]string(nil), s.enabledTeamProfileIDs...)
}

// SetEnabledTeamSessionProfileIDs replaces the team profiles opted into personal use.
func (s *Settings) SetEnabledTeamSessionProfileIDs(ids []string) {
	s.enabledTeamProfileIDs = append([]string(nil), ids...)
	if len(s.teamProfileCredentials) > 0 {
		enabled := make(map[string]struct{}, len(ids))
		for _, id := range ids {
			enabled[id] = struct{}{}
		}
		for id := range s.teamProfileCredentials {
			if _, ok := enabled[id]; !ok {
				delete(s.teamProfileCredentials, id)
			}
		}
	}
	s.updatedAt = time.Now()
}

// TeamProfileCredentialSources returns explicit credential choices for team
// profiles used by personal sessions. Missing entries retain the legacy team
// credential behavior so existing opt-ins do not change silently.
func (s *Settings) TeamProfileCredentialSources() map[string]string {
	result := make(map[string]string, len(s.teamProfileCredentials))
	for id, source := range s.teamProfileCredentials {
		result[id] = source
	}
	return result
}

func (s *Settings) SetTeamProfileCredentialSources(sources map[string]string) {
	s.teamProfileCredentials = make(map[string]string, len(sources))
	for id, source := range sources {
		s.teamProfileCredentials[id] = source
	}
	s.updatedAt = time.Now()
}

// TeamProfileCredentialSource returns the explicit choice and whether one was
// stored. Callers must treat a missing choice as the legacy team source.
func (s *Settings) TeamProfileCredentialSource(profileID string) (string, bool) {
	source, ok := s.teamProfileCredentials[profileID]
	return source, ok
}

// GitHubRepositories returns repositories that sessions in this settings scope may access through the GitHub App broker.
func (s *Settings) GitHubRepositories() []string {
	return append([]string(nil), s.githubRepositories...)
}

// SetGitHubRepositories replaces the repositories available to team sessions.
func (s *Settings) SetGitHubRepositories(repositories []string) {
	s.githubRepositories = append([]string(nil), repositories...)
	s.updatedAt = time.Now()
}

// DefaultAgentType returns the agent type used for sessions that do not specify one.
func (s *Settings) DefaultAgentType() string { return s.defaultAgentType }

// SetDefaultAgentType sets the agent type used for sessions that do not specify one.
func (s *Settings) SetDefaultAgentType(agentType string) {
	s.defaultAgentType = agentType
	s.updatedAt = time.Now()
}

// AutoSuspend returns a copy of the automatic suspension policy.
func (s *Settings) AutoSuspend() *AutoSuspendSettings {
	if s.autoSuspend == nil {
		return nil
	}
	copy := *s.autoSuspend
	return &copy
}

// SetAutoSuspend sets the automatic suspension policy.
func (s *Settings) SetAutoSuspend(value *AutoSuspendSettings) {
	if value == nil {
		s.autoSuspend = nil
	} else {
		copy := *value
		s.autoSuspend = &copy
	}
	s.updatedAt = time.Now()
}

func (s *Settings) CodexConnection() *modelprovider.Connection  { return s.codexConnection.Clone() }
func (s *Settings) ClaudeConnection() *modelprovider.Connection { return s.claudeConnection.Clone() }
func (s *Settings) SetCodexConnection(c *modelprovider.Connection) {
	s.codexConnection = c.Clone()
	s.updatedAt = time.Now()
}
func (s *Settings) SetClaudeConnection(c *modelprovider.Connection) {
	s.claudeConnection = c.Clone()
	if c != nil {
		s.authMode = AuthMode(c.Mode)
	}
	s.updatedAt = time.Now()
}

// CompatibleAPISecret resolves a mount only within this Settings scope.
func (s *Settings) CompatibleAPISecret(id string) (map[string]string, error) {
	for _, secret := range s.secretSettings {
		if secret.ID == id && slices.Contains(secret.Tags, modelprovider.CompatibleAPISecretTag) {
			return cloneSecretSetting(secret).Values, nil
		}
	}
	return nil, fmt.Errorf("compatible API settings secret was not found")
}

func (s *Settings) PendingSecretDetaches() []string { return slices.Clone(s.pendingSecretDetaches) }
func (s *Settings) SetPendingSecretDetaches(ids []string) {
	s.pendingSecretDetaches = slices.Clone(ids)
}

// SettingsRevision is the persistence fence, never accepted from an API request.
func (s *Settings) SettingsRevision() string            { return s.settingsRevision }
func (s *Settings) SetSettingsRevision(revision string) { s.settingsRevision = revision }
