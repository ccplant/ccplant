package entities

import (
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"github.com/takutakahashi/agentapi-proxy/pkg/modelprovider"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

// ResourceScope defines the scope of a resource (session, schedule, etc.)
type ResourceScope string

const (
	// ScopeUser indicates the resource is owned by a specific user
	ScopeUser ResourceScope = "user"
	// ScopeTeam indicates the resource is owned by a team
	ScopeTeam ResourceScope = "team"
	// ScopeSystem is explicit and never inferred from an absent owner.
	ScopeSystem ResourceScope = authzscope.ScopeSystem
)

// SlackParams represents Slack integration parameters
type SlackParams struct {
	// Channel is the Slack channel ID (e.g., "C1234567890")
	Channel string `json:"channel,omitempty"`
	// ThreadTS is the thread timestamp for threaded messages (e.g., "1234567890.123456")
	ThreadTS string `json:"thread_ts,omitempty"`
	// BotTokenSecretName is the K8s Secret name holding the custom bot token (xoxb-...).
	// When set, overrides the server-default SlackBotTokenSecretName for this session.
	BotTokenSecretName string `json:"bot_token_secret_name,omitempty"`
	// BotTokenSecretKey is the key within BotTokenSecretName holding the bot token.
	// Defaults to "bot-token" when empty.
	BotTokenSecretKey string `json:"bot_token_secret_key,omitempty"`
}

// SandboxParams holds network sandbox configuration requested at session creation.
type SandboxParams struct {
	// Enabled activates the network filter sidecar (iptables redirect + transparent proxy).
	Enabled bool `json:"enabled,omitempty"`
	// PolicyID references a SandboxPolicy resource whose domain lists are merged into the session.
	// Session-level AllowedDomains and DeniedDomains are appended on top of the policy.
	PolicyID      string `json:"policy_id,omitempty"`
	PolicyVersion string `json:"-"`
	// AllowedDomains is the list of hostnames, IPv4 addresses, and IPv4 CIDR ranges whose
	// traffic is permitted (allowlist mode). IP addresses and ranges bypass the proxy via
	// direct iptables rules. Takes precedence over DeniedDomains.
	AllowedDomains []string `json:"allowed_domains,omitempty"`
	// DeniedDomains is the list of hostnames whose traffic should be blocked (denylist mode).
	// Used only when AllowedDomains is empty.
	DeniedDomains []string `json:"denied_domains,omitempty"`
	// CountMode enables count mode: policy rules are evaluated and blocked domains are recorded,
	// but traffic is not actually blocked. Useful for auditing policies before enforcing them.
	// Requires nfa v0.6.0+.
	CountMode bool `json:"count_mode,omitempty"`
}

// DockerParams holds Docker-in-Docker (DinD) configuration for session creation.
type DockerParams struct {
	// Enabled activates the DinD sidecar for this session
	Enabled bool `json:"enabled,omitempty"`
	// Registries specifies authenticated container registries
	Registries []DockerRegistry `json:"registries,omitempty"`
}

// DockerRegistry holds authentication for a container registry.
type DockerRegistry struct {
	// Server is the registry server address (e.g., "ghcr.io", "registry.example.com")
	Server string `json:"server"`
	// Username is the registry username for inline credentials
	Username string `json:"username,omitempty"`
	// Password is the registry password or access token for inline credentials
	Password string `json:"password,omitempty"`
	// SecretName is the name of a K8s Secret containing a "config.json" key
	// with docker config JSON format for registry authentication.
	SecretName string `json:"secret_name,omitempty"`
	// Insecure allows the DinD daemon to communicate with this registry over plain HTTP.
	Insecure bool `json:"insecure,omitempty"`
}

// StorageNamespaceSelector partitions one Storage using effective session tags.
type StorageNamespaceSelector struct {
	Mode    string   `json:"mode"`
	TagKeys []string `json:"tag_keys"`
}

// StorageAttachment mounts one scope-owned persistent Storage into a session.
type StorageAttachment struct {
	StorageID   string                    `json:"storage_id"`
	StoragePath string                    `json:"storage_path,omitempty"`
	Namespace   *StorageNamespaceSelector `json:"namespace,omitempty"`
	MountPath   string                    `json:"mount_path"`
	ReadOnly    bool                      `json:"read_only,omitempty"`
	Managed     bool                      `json:"-"`
}

// ResolvedStorageAttachment is produced by the parent API after ownership and
// placement checks. Clients cannot provide these data-plane fields directly.
type ResolvedStorageAttachment struct {
	StorageAttachment
	NamespaceID string        `json:"namespace_id,omitempty"`
	Kind        StorageKind   `json:"kind"`
	Pool        string        `json:"pool,omitempty"`
	Provider    string        `json:"provider,omitempty"`
	Size        string        `json:"size,omitempty"`
	Revision    int64         `json:"revision,omitempty"`
	Files       []StorageFile `json:"files,omitempty"`
}

// ModelConnectionConfigurationError reports a missing connection setting safe to show to the caller.
type ModelConnectionConfigurationError struct {
	Cause error
}

func (e *ModelConnectionConfigurationError) Error() string { return e.Cause.Error() }
func (e *ModelConnectionConfigurationError) Unwrap() error { return e.Cause }

// SessionParams represents session parameters for agentapi server
type SessionParams struct {
	// Pool selects the logical session runner pool used to execute the session.
	Pool string `json:"pool,omitempty"`
	// ResumeFrom restores ACP conversation state saved by a previous session ID.
	ResumeFrom string `json:"resume_from,omitempty"`
	// Message is the initial message to send to the agent after session starts
	Message string `json:"message,omitempty"`
	// GithubToken is a GitHub token to use for authentication instead of GitHub App
	GithubToken string `json:"github_token,omitempty"`
	// ConnectionID selects a linked external account connection for this session.
	ConnectionID string `json:"connection_id,omitempty"`
	// AgentType specifies the type of agent to use for the session
	AgentType string `json:"agent_type,omitempty"`
	// Model overrides the model used by the selected agent.
	Model string `json:"model,omitempty"`
	// ModelOptions lists the model strings offered as switching candidates in the
	// ACP session info panel. Empty means only the agent-advertised options are shown.
	ModelOptions []string `json:"model_options,omitempty"`
	// Slack contains Slack integration parameters
	Slack *SlackParams `json:"slack,omitempty"`
	// Oneshot indicates whether the session should automatically delete itself after stopping
	Oneshot bool `json:"oneshot,omitempty"`
	// InitialMessageWaitSecond is the number of seconds to wait before sending the initial message.
	// Defaults to 2 seconds if not specified.
	InitialMessageWaitSecond *int `json:"initial_message_wait_second,omitempty"`
	// ManagerID is the ID of an external session manager (External Session Manager) to forward the session to.
	// When set, 親プロキシ will proxy this session creation to the specified External Session Manager instance.
	// The ID must match an ExternalSessionManagerEntry registered in the user's or team's settings.
	ManagerID string `json:"manager_id,omitempty"`
	// RepoFullName is the full name of the GitHub repository to clone (e.g. "org/repo").
	// When set, AGENTAPI_REPO_FULLNAME and AGENTAPI_CLONE_DIR are injected into the session
	// environment so the repository is cloned at session startup.
	// For SlackBot sessions, this takes priority over any repository auto-detected from the message text.
	RepoFullName string `json:"repo_full_name,omitempty"`
	// Sandbox configures network isolation for the session via a sidecar transparent proxy.
	Sandbox *SandboxParams `json:"sandbox,omitempty"`
	// Docker configures Docker-in-Docker (DinD) for the session.
	Docker *DockerParams `json:"docker,omitempty"`
	// AuthProxy controls whether the session auth proxy sidecar is injected.
	// nil means use the global server configuration.
	AuthProxy *bool `json:"auth_proxy,omitempty"`
	// SessionTTL is the idle grace period after this session becomes active before it is automatically deleted.
	// Accepted format: Go duration string (e.g. "48h", "168h").
	// Empty uses the global cleanup TTL for Slackbot sessions and disables
	// automatic deletion for other sessions. Oneshot is shorthand for "1m".
	SessionTTL string `json:"session_ttl,omitempty"`
	// UnsyncedFilePaths excludes managed file paths from syncing changes back to storage.
	UnsyncedFilePaths []string `json:"unsynced_file_paths,omitempty"`
	// CredentialSource selects which managed credentials are injected into the session.
	// Valid values are "session_user", "triggered_user", "github_sender", "team", and "none". Empty preserves the
	// legacy behavior (session user for user scope, none for team scope).
	CredentialSource string `json:"credential_source,omitempty"`
	// CodexAuthMode and ClaudeAuthMode override authentication settings for this session.
	// Empty values inherit the configured method.
	CodexAuthMode  string `json:"codex_auth_mode,omitempty"`
	ClaudeAuthMode string `json:"claude_auth_mode,omitempty"`
	// CodexDefaultModels and ClaudeDefaultModels override both connection defaults
	// and profile-wide model fallbacks by authentication mode.
	CodexDefaultModels  map[string]string `json:"codex_default_models,omitempty"`
	ClaudeDefaultModels map[string]string `json:"claude_default_models,omitempty"`
	// PiDefaultModel overrides the profile connection's Pi model.
	PiDefaultModel string `json:"pi_default_model,omitempty"`
	// Storages mounts scope-owned persistent Storage resources into the session.
	Storages []StorageAttachment `json:"storages,omitempty"`
}

// SessionAnnotations contains user-managed annotations attached to a session.
type SessionAnnotations struct {
	ACPArchived bool   `json:"acp_archived,omitempty"`
	PRURL       string `json:"pr_url,omitempty"`
	IssueURL    string `json:"issue_url,omitempty"`
	Description string `json:"description,omitempty"`
	RunningTask string `json:"running_task,omitempty"`
}

// UpdateSessionAnnotationsRequest partially updates user-managed session annotations.
// Nil fields are left unchanged; an explicit empty string clears that annotation.
type UpdateSessionAnnotationsRequest struct {
	ACPArchived *bool   `json:"acp_archived,omitempty"`
	PRURL       *string `json:"pr_url,omitempty"`
	IssueURL    *string `json:"issue_url,omitempty"`
	Description *string `json:"description,omitempty"`
	RunningTask *string `json:"running_task,omitempty"`
}

// StartRequest represents the request body for starting a new agentapi server
type StartRequest struct {
	// SrcSessionID snapshots a live session and restores that snapshot into the
	// new session. The source session remains active and is not retired.
	SrcSessionID string `json:"src_session_id,omitempty"`
	// WorkspaceID restores a saved workspace into the new session.
	WorkspaceID string `json:"workspace_id,omitempty"`
	// WorkspaceSelector resolves a workspace dynamically by exact ID/name and
	// exact tag matches. It is evaluated for every start, allowing replacement
	// workspaces with the same name/tags to be picked up automatically.
	WorkspaceSelector *WorkspaceSelector `json:"workspace_selector,omitempty"`
	// ContextTemplateID restores an immutable context template into the new session.
	// Deprecated: use WorkspaceID.
	ContextTemplateID string `json:"context_template_id,omitempty"`
	// WebhookPayload contains the original webhook body to mount in the session.
	WebhookPayload []byte `json:"webhook_payload,omitempty"`
	// TriggeredUserID is restored from a signed execution token, never from request JSON.
	TriggeredUserID string            `json:"-"`
	Environment     map[string]string `json:"environment,omitempty"`
	// ProfileEnvironment is resolved from SessionProfileID and is never accepted from the API.
	ProfileEnvironment map[string]string `json:"-"`
	// WorkloadIdentityTeamID is resolved from the authorized source of an inherited WIF tag.
	WorkloadIdentityTeamID string            `json:"-"`
	Tags                   map[string]string `json:"tags,omitempty"`
	// Params contains session parameters
	Params *SessionParams `json:"params,omitempty"`
	// Scope defines the ownership scope ("user" or "team"). Defaults to "user".
	Scope ResourceScope `json:"scope,omitempty"`
	// TeamID is the team identifier (e.g., "org/team-slug") when Scope is "team"
	TeamID string `json:"team_id,omitempty"`
	// SessionProfileID is an optional reference to a SessionProfile.
	// When set, the profile's config is used as a base; explicit fields override it.
	SessionProfileID string `json:"session_profile_id,omitempty"`
	// SessionProfileVersion pins an explicit SessionProfileID to a retained revision.
	// Zero selects the current revision and is the only valid value for automatic selection.
	SessionProfileVersion int `json:"session_profile_version,omitempty"`
	// ProfileMCPServers is resolved from SessionProfileID and is never accepted from the API.
	ProfileFiles                  []sessionsettings.ManagedFile      `json:"-"`
	ProfileRepositories           []sessionsettings.RepositoryConfig `json:"-"`
	ProfileMCPServers             *MCPServersSettings                `json:"-"`
	ProfileSkills                 []string                           `json:"-"`
	ProfileGitHubRepositories     []string                           `json:"-"`
	ProfileCommandWrapper         string                             `json:"-"`
	ProfileSystemPrompt           string                             `json:"-"`
	AutonomousLaunch              bool                               `json:"-"`
	ProfileACPCapabilities        *[]string                          `json:"-"`
	ProfilePolicyYAML             string                             `json:"-"`
	ProfileAPITokenRoles          []string                           `json:"-"`
	ProfileAPIRoleCapability      string                             `json:"-"`
	ProfileAuthorizedTeamIDs      []string                           `json:"-"`
	ResolvedSessionProfileID      string                             `json:"-"`
	ResolvedSessionProfileVersion int                                `json:"-"`
	ProfileCodexAuthMode          bool                               `json:"-"`
	ProfileClaudeAuthMode         bool                               `json:"-"`
	// ProfileSecretIDs and SettingsTeamID are authorized profile capabilities
	// resolved by the parent API. They must never be accepted from request JSON.
	ProfileSecretIDs        []string                 `json:"-"`
	ProfileSecretReferences []ProfileSecretReference `json:"-"`
	SettingsTeamID          string                   `json:"-"`
	// ResolvedStorages is populated by the parent API after authorization.
	ResolvedStorages []ResolvedStorageAttachment `json:"-"`
	// ReuseMatchTags asks /start to reuse a live session matching every tag.
	// ReuseMessage is queued to that session instead of creating a new one.
	ReuseMatchTags map[string]string `json:"reuse_match_tags,omitempty"`
	ReuseMessage   string            `json:"reuse_message,omitempty"`
	ReuseSession   bool              `json:"reuse_session,omitempty"`
	// StopBeforeReuse interrupts a running reusable session before delivering ReuseMessage.
	StopBeforeReuse bool              `json:"stop_before_reuse,omitempty"`
	LimitMatchTags  map[string]string `json:"limit_match_tags,omitempty"`
	MaxSessions     int               `json:"max_sessions,omitempty"`
}

// ProfileSecretReference is an immutable launch-time authorization binding.
// A Secret ID is meaningful only together with the Settings owner that stores
// it; keeping both prevents inherited team Secrets from being looked up in a
// child's personal Settings (or vice versa).
type ProfileSecretReference struct {
	// Empty Key selects the entire secret.
	Key          string `json:"key,omitempty"`
	SettingsName string `json:"settings_name"`
	SecretID     string `json:"secret_id"`
}

// RepositoryInfo contains repository information extracted from tags
type RepositoryInfo struct {
	FullName string
	CloneDir string
	Branch   string
	PR       string
}

// RunServerRequest contains parameters needed to run an agentapi server
type RunServerRequest struct {
	SlackSimulation bool `json:"-"`
	// TriggerExecutionID binds a signed remote /start request to its persisted
	// admission claim. It is internal and distinct from the requested session ID.
	TriggerExecutionID string `json:"-"`
	// TriggerExpiresAt carries the persisted admission lease deadline.
	// Schedule /start admission fences on this exact value as well as both IDs.
	TriggerExpiresAt             int64 `json:"-"`
	Pool                         string
	ManagerID                    string
	ModelConnectionsResolved     bool                      `json:"-"`
	CodexConnection              *modelprovider.Connection `json:"-"`
	ClaudeConnection             *modelprovider.Connection `json:"-"`
	PiConnection                 *modelprovider.Connection `json:"-"`
	CompatibleAPISecretProviders map[string]bool           `json:"-"`
	ResumeFrom                   string
	// ContextTemplateID is the authorized Workspace selected by the parent API.
	// It is persisted on the session route so internal snapshot restores can bind
	// the opaque snapshot ID to the session that was explicitly allowed to use it.
	ContextTemplateID string `json:"-"`
	WorkspaceSelector *WorkspaceSelector
	UserID            string
	// TriggeredUserID identifies the external actor that caused a trigger-backed session.
	// It is distinct from UserID, which remains the trigger configuration owner.
	TriggeredUserID string
	Environment     map[string]string
	// ProfileEnvironment is applied above team/user settings and below explicit Environment.
	ProfileEnvironment map[string]string
	// OmitUserFiles persists a denial across asynchronous allocation.
	OmitUserFiles bool
	// ProfileFiles are resolved from SessionProfileID and are never accepted from the API.
	ProfileFiles        []sessionsettings.ManagedFile
	ProfileRepositories []sessionsettings.RepositoryConfig
	Tags                map[string]string
	// InheritsWorkloadIdentity distinguishes a profile default from an explicit tag.
	InheritsWorkloadIdentity bool `json:"-"`
	RepoInfo                 *RepositoryInfo
	InitialMessage           string
	ReuseMatchTags           map[string]string
	ReuseMessage             string
	ReuseSession             bool
	StopBeforeReuse          bool
	LimitMatchTags           map[string]string
	MaxSessions              int
	Teams                    []string      // GitHub team slugs (e.g., ["org/team-a", "org/team-b"])
	GithubToken              string        // GitHub token passed via params.github_token
	Scope                    ResourceScope // Resource scope ("user" or "team")
	TeamID                   string        // Team identifier when Scope is "team"
	AgentType                string        // Agent type for the session
	Model                    string        // Model override interpreted for the selected agent
	ModelOptions             []string      // Model switching candidates exposed to the ACP chat UI
	SlackParams              *SlackParams  // Slack integration parameters
	InitialMessageWaitSecond *int          // Seconds to wait before sending initial message (default: 2)
	// Sandbox configures network isolation for the session.
	Sandbox *SandboxParams
	// Docker configures Docker-in-Docker (DinD) for the session.
	Docker *DockerParams
	// AuthProxy controls whether the auth proxy sidecar is injected.
	// nil means use the global server configuration.
	AuthProxy *bool
	// ProvisionSettings, when non-nil, is used directly as the provision payload
	// instead of building it from the other request fields.
	// Used by the session manager forwarding path (small-cluster mode).
	ProvisionSettings *sessionsettings.SessionSettings
	// ParentRuntime is internal bootstrap material for a Session Pod that
	// connects directly to the parent proxy. It is never accepted from user JSON.
	ParentRuntime *sessionsettings.ParentRuntimeConfig
	// SessionTTL is the idle grace period after this session becomes active before it is auto-deleted.
	// Stored as a Go duration string (e.g. "48h"). Empty uses the default for the session type.
	SessionTTL string
	// UnsyncedFilePaths excludes managed file paths from syncing changes back to storage.
	UnsyncedFilePaths []string
	// CredentialSource selects the owner of managed credential files.
	CredentialSource string
	CodexAuthMode    string
	ClaudeAuthMode   string
	// ProfileAuthMode flags distinguish profile defaults from explicit session
	// overrides after the profile and request parameters have been merged.
	ProfileCodexAuthMode  bool
	ProfileClaudeAuthMode bool
	// ProfileMCPServers is applied as a settings layer above user/team settings.
	ProfileMCPServers *MCPServersSettings
	// ProfileSkills is applied as a settings layer above user/team settings.
	ProfileSkills []string
	// ProfileCommandWrapper wraps the final agent command and is resolved from a session profile.
	ProfileCommandWrapper string
	// ProfileSystemPrompt is written to the instruction file for the resolved agent type.
	ProfileSystemPrompt      string
	AutonomousLaunch         bool
	ProfileACPCapabilities   *[]string
	ProfilePolicyYAML        string
	ProfileAuthorizedTeamIDs []string
	ProfileAPIRoleCapability string
	VerifiedGitHubRepository string `json:"-"`
	WebhookSecretRefsHash    string `json:"-"`
	ScheduleProfileHash      string `json:"-"`
	WebhookProfileRolesHash  string `json:"-"`
	// ProfileSecretIDs limits settings Secret access to the references stored on
	// the resolved session profile. Empty fails closed for get-secret requests.
	ProfileSecretIDs         []string
	ProfileSecretReferences  []ProfileSecretReference
	ResolvedSessionProfileID string
	// SettingsTeamID is authorized and resolved from the profile at launch.
	SettingsTeamID string `json:"-"`
	// Storages contains authorized and placement-checked persistent mounts.
	Storages []ResolvedStorageAttachment `json:"storages,omitempty"`
}

// SessionStartPlacement describes where a session would be started.
type SessionStartPlacement struct {
	Transport     string `json:"transport"`
	Pool          string `json:"pool,omitempty"`
	BindingID     string `json:"binding_id,omitempty"`
	ManagerID     string `json:"manager_id,omitempty"`
	LocalFallback bool   `json:"local_fallback,omitempty"`
}

// SessionStartPreview is the read-only result of resolving a session start.
type SessionStartPreview struct {
	Placement  SessionStartPlacement            `json:"placement"`
	Settings   *sessionsettings.SessionSettings `json:"settings"`
	Resolution interface{}                      `json:"resolution,omitempty"`
}

// Session represents a running agentapi session
type Session interface {
	// ID returns the unique session identifier
	ID() string

	// Addr returns the address (host:port) the session is running on
	// Returns "{service-dns}:{port}" for Kubernetes sessions
	Addr() string

	// UserID returns the user ID that owns this session
	UserID() string

	// Scope returns the resource scope ("user" or "team")
	Scope() ResourceScope

	// TeamID returns the team ID when Scope is "team"
	TeamID() string

	// Tags returns the session tags
	Tags() map[string]string

	// Status returns the current status of the session
	Status() string

	// StartedAt returns when the session was started
	StartedAt() time.Time

	// UpdatedAt returns when the session was last updated
	UpdatedAt() time.Time

	// LastMessageAt returns when the last message was sent to the session.
	// Set at session creation and updated on every SendMessage call.
	LastMessageAt() time.Time

	// Description returns the session description
	// Returns tags["description"] if exists, otherwise returns InitialMessage
	Description() string

	// Cancel cancels the session context to trigger shutdown
	Cancel()
}

// SessionFilter defines filter criteria for listing sessions
type SessionFilter struct {
	UserID             string
	Status             string
	Tags               map[string]string
	Scope              ResourceScope // Filter by scope ("user" or "team")
	TeamID             string        // Filter by specific team ID
	TeamIDs            []string      // Filter by multiple team IDs (user's teams)
	SlackReplyMemberID string        // Authenticated sender of a reply in a shared Slack thread
}

type SecretKeySet map[string]bool

func (keys SecretKeySet) Allows(key string) bool { return keys[""] || keys[key] }

// IndexProfileSecrets combines key selections per owner and secret for projections and runtime reads.
func IndexProfileSecrets(refs []ProfileSecretReference, legacySettingsName string, legacyIDs []string) map[string]map[string]SecretKeySet {
	result := make(map[string]map[string]SecretKeySet)
	if len(refs) == 0 && legacySettingsName != "" {
		refs = make([]ProfileSecretReference, 0, len(legacyIDs))
		for _, id := range legacyIDs {
			refs = append(refs, ProfileSecretReference{SettingsName: legacySettingsName, SecretID: id})
		}
	}
	for _, ref := range refs {
		if ref.SettingsName == "" || ref.SecretID == "" {
			continue
		}
		if result[ref.SettingsName] == nil {
			result[ref.SettingsName] = make(map[string]SecretKeySet)
		}
		if result[ref.SettingsName][ref.SecretID] == nil {
			result[ref.SettingsName][ref.SecretID] = SecretKeySet{}
		}
		result[ref.SettingsName][ref.SecretID][ref.Key] = true
	}
	return result
}
