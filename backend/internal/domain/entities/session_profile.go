package entities

import (
	"maps"
	"slices"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/modelprovider"
)

// SessionProfile represents a named, reusable session configuration for a tenant
type SessionProfile struct {
	id                   string
	version              int
	name                 string
	description          string
	userID               string
	scope                ResourceScope
	teamID               string
	isDefault            bool
	selectorTags         map[string]string
	selectorRepositories []string
	config               SessionProfileConfig
	createdAt            time.Time
	updatedAt            time.Time
}

// SessionProfileConfig contains the reusable session configuration fields
type SessionProfileConfig struct {
	SecretBindings         []SecretBinding `json:"-"`
	settingsTeamID         string
	codexConnection        *modelprovider.Connection
	claudeConnection       *modelprovider.Connection
	piConnection           *modelprovider.Connection
	environment            map[string]string
	tags                   map[string]string
	pool                   string
	initialMessageTemplate string
	reuseMessageTemplate   string
	commandWrapperTemplate string
	systemPrompt           string
	systemPromptMode       string
	params                 *SessionParams
	reuseSession           bool
	// sandboxPolicyID is a reference to a SandboxPolicy resource.
	// When set, the sandbox sidecar is enabled automatically with this policy applied.
	sandboxPolicyID string
	// sessionTTL overrides the default TTL for sessions created with this profile.
	// Accepted format: Go duration string (e.g. "48h", "168h").
	// Empty string means the global cleanup worker TTL is used.
	sessionTTL        string
	unsyncedFilePaths []string
	// sourceProfileID references another profile whose environment and MCP
	// servers are inherited before this profile's local overrides.
	sourceProfileID string
	// secretIDs selects settings-scoped secrets that sessions created with this
	// profile may retrieve through the session-control secret API.
	secretIDs              []string
	SecretKeys             map[string][]string `json:"secret_keys,omitempty"`
	compatibleAPISecretID  string
	compatibleAPISecretIDs map[string]string
	// resolvedSecretReferences binds every inherited Secret ID to the Settings
	// owner from which it was selected. It is populated only while resolving a
	// profile graph and is never persisted as caller-controlled profile data.
	resolvedSecretReferences []ProfileSecretReference
	authorizedTeamIDs        []string
	apiTokenRoles            []string
	githubRepositories       []string
	slackPosting             *SlackPostingPolicy
	skills                   []string
	piPackages               []string
	files                    []ProfileFile
	repositories             []ProfileRepository
	mcpServers               *MCPServersSettings
	sessionState             *SessionStateConfig
	policyYAML               string
	acpCapabilities          ACPCapabilityConfig
}

// ACPCapabilityConfig selects ACP v1 client capabilities by launch mode.
// Nil uses the inherited or adapter defaults. An empty list advertises no optional capabilities.
type ACPCapabilityConfig struct {
	Interactive *[]string `json:"interactive,omitempty"`
	Autonomous  *[]string `json:"autonomous,omitempty"`
}

func (c *SessionProfileConfig) ACPCapabilities() ACPCapabilityConfig {
	return c.acpCapabilities.clone()
}

func (c *SessionProfileConfig) ACPCapabilitiesOrNil() *ACPCapabilityConfig {
	value := c.ACPCapabilities()
	if value.Interactive == nil && value.Autonomous == nil {
		return nil
	}
	return &value
}

func (c *SessionProfileConfig) SetACPCapabilities(value ACPCapabilityConfig) {
	c.acpCapabilities = value.clone()
}

func (c ACPCapabilityConfig) clone() ACPCapabilityConfig {
	if c.Interactive != nil {
		v := slices.Clone(*c.Interactive)
		if v == nil {
			v = []string{}
		}
		c.Interactive = &v
	}
	if c.Autonomous != nil {
		v := slices.Clone(*c.Autonomous)
		if v == nil {
			v = []string{}
		}
		c.Autonomous = &v
	}
	return c
}

// ForLaunch returns nil for adapter defaults, or the explicit allowlist.
func (c ACPCapabilityConfig) ForLaunch(autonomous bool) *[]string {
	if autonomous {
		return c.Autonomous
	}
	return c.Interactive
}

// SessionStateConfig selects profile-owned Storage-backed state.
type SessionStateConfig struct {
	Enabled    bool     `json:"enabled"`
	StorageID  string   `json:"storage_id,omitempty"`
	Components []string `json:"components,omitempty"`
	Agents     []string `json:"agents,omitempty"`
}

// ErrSessionProfileAccessDenied is returned when a session profile cannot be
// used as the source of session settings.
type ErrSessionProfileAccessDenied struct {
	ID string
}

func (e ErrSessionProfileAccessDenied) Error() string {
	return "session profile access denied: " + e.ID
}

// ProfileFile represents a file owned by a session profile and written into a
// container when a session using that profile is created.
type ProfileFile struct {
	Name        string `json:"name,omitempty"`
	Path        string `json:"path"`
	Content     string `json:"content,omitempty"`
	Permissions string `json:"permissions,omitempty"`
}

// ProfileRepository is cloned before the agent starts. Unlike the session's
// primary repository, it does not change the agent working directory.
type ProfileRepository struct {
	Repository string `json:"repository"`
	Path       string `json:"path"`
	Branch     string `json:"branch,omitempty"`
}

// NewSessionProfile creates a new SessionProfile
func NewSessionProfile(id, name, userID string) *SessionProfile {
	now := time.Now()
	return &SessionProfile{
		id:        id,
		version:   1,
		name:      name,
		userID:    userID,
		scope:     ScopeUser,
		createdAt: now,
		updatedAt: now,
	}
}

// ID returns the profile ID
func (p *SessionProfile) ID() string { return p.id }

// Version returns the immutable revision number represented by this profile.
func (p *SessionProfile) Version() int {
	if p.version < 1 {
		return 1
	}
	return p.version
}

// SetVersion restores a persisted profile revision number.
func (p *SessionProfile) SetVersion(version int) {
	if version < 1 {
		version = 1
	}
	p.version = version
}

// Name returns the profile name
func (p *SessionProfile) Name() string { return p.name }

// SetName sets the profile name
func (p *SessionProfile) SetName(name string) {
	p.name = name
	p.updatedAt = time.Now()
}

// Description returns the profile description
func (p *SessionProfile) Description() string { return p.description }

// SetDescription sets the profile description
func (p *SessionProfile) SetDescription(desc string) {
	p.description = desc
	p.updatedAt = time.Now()
}

// UserID returns the user ID
func (p *SessionProfile) UserID() string { return p.userID }

// Scope returns the resource scope
func (p *SessionProfile) Scope() ResourceScope {
	if p.scope == "" {
		return ScopeUser
	}
	return p.scope
}

// SetScope sets the resource scope
func (p *SessionProfile) SetScope(scope ResourceScope) {
	p.scope = scope
	p.updatedAt = time.Now()
}

// TeamID returns the team ID
func (p *SessionProfile) TeamID() string { return p.teamID }

// SetTeamID sets the team ID
func (p *SessionProfile) SetTeamID(teamID string) {
	p.teamID = teamID
	p.updatedAt = time.Now()
}

// SetOwnership updates the resource ownership metadata.
func (p *SessionProfile) SetOwnership(scope ResourceScope, userID, teamID string) {
	p.scope = scope
	p.userID = userID
	if scope == ScopeTeam {
		p.teamID = teamID
	} else {
		p.teamID = ""
	}
	p.updatedAt = time.Now()
}

// IsDefault returns whether this profile is the tenant's default
func (p *SessionProfile) IsDefault() bool { return p.isDefault }

// SetIsDefault sets whether this profile is the tenant's default
func (p *SessionProfile) SetIsDefault(isDefault bool) {
	p.isDefault = isDefault
	p.updatedAt = time.Now()
}

// SelectorTags returns the tag selector used to choose this profile at launch time.
func (p *SessionProfile) SelectorTags() map[string]string {
	return copyStringMap(p.selectorTags)
}

// SetSelectorTags sets the tag selector used to choose this profile at launch time.
func (p *SessionProfile) SetSelectorTags(tags map[string]string) {
	p.selectorTags = copyStringMap(tags)
	p.updatedAt = time.Now()
}

// SelectorRepositories returns the repositories that may select this profile.
func (p *SessionProfile) SelectorRepositories() []string {
	return copyStringSlice(p.selectorRepositories)
}

// SetSelectorRepositories sets repository alternatives used for automatic selection.
func (p *SessionProfile) SetSelectorRepositories(repositories []string) {
	p.selectorRepositories = copyStringSlice(repositories)
	p.updatedAt = time.Now()
}

// MatchesSelectorTags returns true when requestTags contains all selector tags.
func (p *SessionProfile) MatchesSelectorTags(requestTags map[string]string) bool {
	if len(p.selectorTags) == 0 && len(p.selectorRepositories) == 0 {
		return false
	}
	if len(p.selectorRepositories) > 0 {
		repository := requestTags["repository"]
		if repository == "" {
			repository = requestTags["repo"]
		}
		matched := false
		for _, candidate := range p.selectorRepositories {
			if candidate == repository {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	for k, v := range p.selectorTags {
		if k == "repo" {
			if requestTags["repository"] != v && requestTags["repo"] != v {
				return false
			}
			continue
		}
		if requestTags[k] != v {
			return false
		}
	}
	return true
}

// SelectorSpecificity returns the number of selector tags.
func (p *SessionProfile) SelectorSpecificity() int {
	specificity := len(p.selectorTags)
	if len(p.selectorRepositories) > 0 {
		specificity++
	}
	return specificity
}

// Config returns the session profile configuration
func (p *SessionProfile) Config() SessionProfileConfig { return p.config }

// SetConfig sets the session profile configuration
func (p *SessionProfile) SetConfig(cfg SessionProfileConfig) {
	p.config = cfg
	p.updatedAt = time.Now()
}

// CreatedAt returns the creation time
func (p *SessionProfile) CreatedAt() time.Time { return p.createdAt }

// UpdatedAt returns the last update time
func (p *SessionProfile) UpdatedAt() time.Time { return p.updatedAt }

// SetCreatedAt sets the creation time
func (p *SessionProfile) SetCreatedAt(t time.Time) { p.createdAt = t }

// SetUpdatedAt sets the update time
func (p *SessionProfile) SetUpdatedAt(t time.Time) { p.updatedAt = t }

// Validate validates the session profile
func (p *SessionProfile) Validate() error {
	if p.id == "" {
		return ErrInvalidSessionProfile{Field: "id", Message: "id is required"}
	}
	if p.name == "" {
		return ErrInvalidSessionProfile{Field: "name", Message: "name is required"}
	}
	if p.userID == "" {
		return ErrInvalidSessionProfile{Field: "user_id", Message: "user_id is required"}
	}
	return nil
}

// --- SessionProfileConfig accessors ---

// NewSessionProfileConfig creates a new SessionProfileConfig
func NewSessionProfileConfig() SessionProfileConfig {
	return SessionProfileConfig{
		environment: make(map[string]string),
		tags:        make(map[string]string),
	}
}

// Environment returns the environment variables
func (c *SessionProfileConfig) Environment() map[string]string { return c.environment }

// SetEnvironment sets the environment variables
func (c *SessionProfileConfig) SetEnvironment(env map[string]string) { c.environment = env }

// Tags returns the tags
func (c *SessionProfileConfig) Tags() map[string]string { return c.tags }

// SetTags sets the tags
func (c *SessionProfileConfig) SetTags(tags map[string]string) { c.tags = tags }

// Pool returns the logical session runner pool selected by this profile.
func (c *SessionProfileConfig) Pool() string { return c.pool }

// SetPool sets the logical session runner pool selected by this profile.
func (c *SessionProfileConfig) SetPool(pool string) { c.pool = pool }

// InitialMessageTemplate returns the initial message template
func (c *SessionProfileConfig) InitialMessageTemplate() string { return c.initialMessageTemplate }

// SetInitialMessageTemplate sets the initial message template
func (c *SessionProfileConfig) SetInitialMessageTemplate(t string) { c.initialMessageTemplate = t }

// ReuseMessageTemplate returns the reuse message template
func (c *SessionProfileConfig) ReuseMessageTemplate() string { return c.reuseMessageTemplate }

// SetReuseMessageTemplate sets the reuse message template
func (c *SessionProfileConfig) SetReuseMessageTemplate(t string) { c.reuseMessageTemplate = t }

// CommandWrapperTemplate returns the Go template used to wrap the final agent command.
func (c *SessionProfileConfig) CommandWrapperTemplate() string { return c.commandWrapperTemplate }

// SetCommandWrapperTemplate sets the Go template used to wrap the final agent command.
func (c *SessionProfileConfig) SetCommandWrapperTemplate(value string) {
	c.commandWrapperTemplate = value
}

// SystemPrompt returns the agent instructions injected for sessions using this profile.
func (c *SessionProfileConfig) SystemPrompt() string { return c.systemPrompt }

// SetSystemPrompt sets the agent instructions injected for sessions using this profile.
func (c *SessionProfileConfig) SetSystemPrompt(value string) { c.systemPrompt = value }

// SystemPromptMode returns how this profile combines its prompt with an inherited prompt.
func (c *SessionProfileConfig) SystemPromptMode() string { return c.systemPromptMode }

// SetSystemPromptMode sets how this profile combines its prompt with an inherited prompt.
func (c *SessionProfileConfig) SetSystemPromptMode(value string) { c.systemPromptMode = value }

// Params returns the session params
func (c *SessionProfileConfig) Params() *SessionParams { return c.params }

// SetParams sets the session params
func (c *SessionProfileConfig) SetParams(p *SessionParams) { c.params = p }

// ReuseSession returns whether to reuse an existing session
func (c *SessionProfileConfig) ReuseSession() bool { return c.reuseSession }

// SetReuseSession sets whether to reuse an existing session
func (c *SessionProfileConfig) SetReuseSession(reuse bool) { c.reuseSession = reuse }

// SandboxPolicyID returns the sandbox policy ID
func (c *SessionProfileConfig) SandboxPolicyID() string { return c.sandboxPolicyID }

// SetSandboxPolicyID sets the sandbox policy ID
func (c *SessionProfileConfig) SetSandboxPolicyID(id string) { c.sandboxPolicyID = id }

// SessionTTL returns the session TTL override for this profile
func (c *SessionProfileConfig) SessionTTL() string { return c.sessionTTL }

// SetSessionTTL sets the session TTL override for this profile
func (c *SessionProfileConfig) SetSessionTTL(ttl string) { c.sessionTTL = ttl }

// UnsyncedFilePaths returns file paths excluded from managed file sync.
func (c *SessionProfileConfig) UnsyncedFilePaths() []string {
	return copyStringSlice(c.unsyncedFilePaths)
}

// SetUnsyncedFilePaths sets file paths excluded from managed file sync.
func (c *SessionProfileConfig) SetUnsyncedFilePaths(paths []string) {
	c.unsyncedFilePaths = copyStringSlice(paths)
}

// SourceSessionProfileID returns the profile referenced for environment and MCP settings.
func (c *SessionProfileConfig) SourceSessionProfileID() string { return c.sourceProfileID }

// SetSourceSessionProfileID sets the profile referenced for environment and MCP settings.
func (c *SessionProfileConfig) SetSourceSessionProfileID(id string) { c.sourceProfileID = id }

func (c *SessionProfileConfig) CompatibleAPISecretID() string { return c.compatibleAPISecretID }

func (c *SessionProfileConfig) SetCompatibleAPISecretID(id string) { c.compatibleAPISecretID = id }

func (c *SessionProfileConfig) CompatibleAPISecretIDs() map[string]string {
	return maps.Clone(c.compatibleAPISecretIDs)
}

func (c *SessionProfileConfig) SetCompatibleAPISecretIDs(ids map[string]string) {
	c.compatibleAPISecretIDs = maps.Clone(ids)
	if ids != nil {
		c.compatibleAPISecretID = ""
	}
}

func (c *SessionProfileConfig) EffectiveCompatibleAPISecretIDs() map[string]string {
	if c.compatibleAPISecretID != "" {
		return map[string]string{"codex": c.compatibleAPISecretID, "claude": c.compatibleAPISecretID, "pi": c.compatibleAPISecretID}
	}
	return c.CompatibleAPISecretIDs()
}

// DetachSecret removes references to a Settings Secret from this config.
func (c *SessionProfileConfig) DetachSecret(id string) bool {
	ids := c.SecretIDs()
	remaining := slices.DeleteFunc(ids, func(current string) bool { return current == id })
	changed := len(remaining) != len(ids)
	if changed {
		c.SetSecretIDs(remaining)
		c.SecretKeys = maps.Clone(c.SecretKeys)
		delete(c.SecretKeys, id)
	}
	if c.compatibleAPISecretID == id {
		c.compatibleAPISecretID = ""
		changed = true
	}
	compatible := c.CompatibleAPISecretIDs()
	maps.DeleteFunc(compatible, func(_ string, current string) bool { return current == id })
	if len(compatible) != len(c.compatibleAPISecretIDs) {
		c.compatibleAPISecretIDs = compatible
		changed = true
	}
	if c.slackPosting != nil && c.slackPosting.SecretID == id {
		c.slackPosting = nil
		changed = true
	}
	return changed
}

// ValidateSecretKeys prevents an empty restriction from falling back to legacy whole-secret access.
func (c *SessionProfileConfig) ValidateSecretKeys() error {
	for id, keys := range c.SecretKeys {
		if id == "" || !slices.Contains(c.secretIDs, id) || len(keys) == 0 || slices.Contains(keys, "") {
			return ErrInvalidSessionProfile{Field: "secret_keys", Message: "expected non-empty keys for a selected secret"}
		}
	}
	return nil
}

// SecretIDs returns the settings Secret references selected by this profile.
func (c *SessionProfileConfig) SecretIDs() []string { return copyStringSlice(c.secretIDs) }

// SetSecretIDs sets the settings Secret references selected by this profile.
func (c *SessionProfileConfig) SetSecretIDs(ids []string) { c.secretIDs = copyStringSlice(ids) }

// ResolvedSecretReferences returns the scope-bound launch capability produced
// while resolving this profile and its sources.
func (c *SessionProfileConfig) ResolvedSecretReferences() []ProfileSecretReference {
	return append([]ProfileSecretReference(nil), c.resolvedSecretReferences...)
}

// SetResolvedSecretReferences replaces the internal scope-bound capability.
func (c *SessionProfileConfig) SetResolvedSecretReferences(refs []ProfileSecretReference) {
	c.resolvedSecretReferences = append([]ProfileSecretReference(nil), refs...)
}

// GitHubRepositories returns additional repositories made available by this profile.
func (c *SessionProfileConfig) GitHubRepositories() []string {
	return copyStringSlice(c.githubRepositories)
}

// SetGitHubRepositories sets additional repositories made available by this profile.
func (c *SessionProfileConfig) SetGitHubRepositories(repositories []string) {
	c.githubRepositories = copyStringSlice(repositories)
}

// Skills returns skills.sh package sources contributed by this profile.
func (c *SessionProfileConfig) Skills() []string { return copyStringSlice(c.skills) }

// SetSkills sets skills.sh package sources contributed by this profile.
func (c *SessionProfileConfig) SetSkills(skills []string) { c.skills = copyStringSlice(skills) }

// PiPackages returns Pi packages installed before a Pi session starts.
func (c *SessionProfileConfig) PiPackages() []string { return copyStringSlice(c.piPackages) }

// SetPiPackages sets Pi package sources (for example git:github.com/org/pi-harness@v1).
func (c *SessionProfileConfig) SetPiPackages(packages []string) {
	c.piPackages = copyStringSlice(packages)
}

// ProfileFiles returns files managed by this profile.
func (c *SessionProfileConfig) ProfileFiles() []ProfileFile {
	files := make([]ProfileFile, len(c.files))
	copy(files, c.files)
	return files
}

// SetProfileFiles sets files managed by this profile.
func (c *SessionProfileConfig) SetProfileFiles(files []ProfileFile) {
	c.files = append([]ProfileFile(nil), files...)
}

// ProfileRepositories returns repositories preloaded by this profile.
func (c *SessionProfileConfig) ProfileRepositories() []ProfileRepository {
	return append([]ProfileRepository(nil), c.repositories...)
}

// SetProfileRepositories sets repositories preloaded by this profile.
func (c *SessionProfileConfig) SetProfileRepositories(repositories []ProfileRepository) {
	c.repositories = append([]ProfileRepository(nil), repositories...)
}

// MCPServers returns the MCP servers contributed by this profile.
func (c *SessionProfileConfig) MCPServers() *MCPServersSettings { return c.mcpServers }

// SetMCPServers sets the MCP servers contributed by this profile.
func (c *SessionProfileConfig) SetMCPServers(servers *MCPServersSettings) { c.mcpServers = servers }

// SessionState returns the Storage-backed session state selection.
func (c *SessionProfileConfig) SessionState() *SessionStateConfig {
	if c.sessionState == nil {
		return nil
	}
	value := *c.sessionState
	value.Components = copyStringSlice(value.Components)
	value.Agents = copyStringSlice(value.Agents)
	return &value
}

// SetSessionState sets the Storage-backed session state selection.
func (c *SessionProfileConfig) SetSessionState(value *SessionStateConfig) {
	if value == nil {
		c.sessionState = nil
		return
	}
	copyValue := *value
	copyValue.Components = copyStringSlice(value.Components)
	copyValue.Agents = copyStringSlice(value.Agents)
	c.sessionState = &copyValue
}

func (c *SessionProfileConfig) PolicyYAML() string         { return c.policyYAML }
func (c *SessionProfileConfig) SetPolicyYAML(value string) { c.policyYAML = value }

// AuthorizedTeamIDs is the launch-time allowlist of team resources a personal
// session may access through the local API broker.
func (c *SessionProfileConfig) AuthorizedTeamIDs() []string {
	return copyStringSlice(c.authorizedTeamIDs)
}
func (c *SessionProfileConfig) APITokenRoles() []string {
	return copyStringSlice(c.apiTokenRoles)
}

func (c *SessionProfileConfig) SetAPITokenRoles(values []string) {
	c.apiTokenRoles = copyStringSlice(values)
}

func (c *SessionProfileConfig) SetAuthorizedTeamIDs(values []string) {
	c.authorizedTeamIDs = copyStringSlice(values)
}

// --- Error types ---

// ErrInvalidSessionProfile represents a validation error for session profiles
type ErrInvalidSessionProfile struct {
	Field   string
	Message string
}

func (e ErrInvalidSessionProfile) Error() string {
	return "invalid session profile: " + e.Field + ": " + e.Message
}

// ErrSessionProfileNotFound is returned when a session profile is not found
type ErrSessionProfileNotFound struct {
	ID string
}

func (e ErrSessionProfileNotFound) Error() string {
	return "session profile not found: " + e.ID
}

func copyStringMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func (c *SessionProfileConfig) CodexConnection() *modelprovider.Connection {
	return c.codexConnection.Clone()
}
func (c *SessionProfileConfig) ClaudeConnection() *modelprovider.Connection {
	return c.claudeConnection.Clone()
}
func (c *SessionProfileConfig) SetCodexConnection(v *modelprovider.Connection) {
	c.codexConnection = v.Clone()
}
func (c *SessionProfileConfig) SetClaudeConnection(v *modelprovider.Connection) {
	c.claudeConnection = v.Clone()
}
func (c *SessionProfileConfig) PiConnection() *modelprovider.Connection {
	return c.piConnection.Clone()
}
func (c *SessionProfileConfig) SetPiConnection(v *modelprovider.Connection) {
	c.piConnection = v.Clone()
}

func (c *SessionProfileConfig) SettingsTeamID() string      { return c.settingsTeamID }
func (c *SessionProfileConfig) SetSettingsTeamID(id string) { c.settingsTeamID = id }
