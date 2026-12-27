package services

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/modelprovider"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

const (
	bedrockAWSProfile      = "bedrock"
	bedrockCredentialsFile = "/tmp/ccplant/aws/credentials"
	bedrockConfigFile      = "/tmp/ccplant/aws/config"
)

var validAWSRegionPattern = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

var bedrockAmbientEnvKeys = []string{
	"AWS_ACCESS_KEY_ID",
	"AWS_SECRET_ACCESS_KEY",
	"AWS_SESSION_TOKEN",
	"AWS_ROLE_ARN",
	"AWS_ROLE_SESSION_NAME",
	"AWS_WEB_IDENTITY_TOKEN_FILE",
	"AWS_CONTAINER_CREDENTIALS_FULL_URI",
	"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI",
	"AWS_CONTAINER_AUTHORIZATION_TOKEN",
	"AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE",
	"AWS_REGION",
	"AWS_DEFAULT_REGION",
}

// Resolve once so auto selection, local allocation and remote provisioning agree.
func (m *KubernetesSessionManager) prepareModelConnections(ctx context.Context, req *entities.RunServerRequest) error {
	if req.ProvisionSettings != nil || req.ModelConnectionsResolved {
		return nil
	}
	if err := modelprovider.ValidateAuthModes(req.CodexAuthMode, req.ClaudeAuthMode); err != nil {
		return err
	}
	if strings.TrimSpace(req.Model) != "" {
		if err := modelprovider.ValidateModel(req.Model); err != nil {
			return err
		}
		req.Model = strings.TrimSpace(req.Model)
	}
	var profileConfig entities.SessionProfileConfig
	var profileOwner string
	useProfileConnections := req.CredentialSource != "none"
	req.SettingsTeamID = ""
	if req.ResolvedSessionProfileID != "" {
		if m.sessionProfileRepo == nil {
			return fmt.Errorf("session profile repository unavailable")
		}
		profile, err := m.sessionProfileRepo.Get(ctx, req.ResolvedSessionProfileID)
		if err != nil {
			return fmt.Errorf("failed to load session profile connection")
		}
		profileConfig = profile.Config()
		profileOwner = profile.UserID()
		if profile.Scope() == entities.ScopeTeam {
			profileOwner = profile.TeamID()
		}
		if profile.Scope() == entities.ScopeTeam && req.Scope != entities.ScopeTeam && req.CredentialSource == "session_user" {
			useProfileConnections = false
		}
		team := profileConfig.SettingsTeamID()
		if team == "" && profile.Scope() == entities.ScopeTeam && req.Scope != entities.ScopeTeam {
			team = profile.TeamID()
		}
		if team != "" {
			allowed := false
			if req.Scope == entities.ScopeTeam {
				allowed = req.TeamID == team
			} else {
				for _, memberTeam := range req.Teams {
					if memberTeam == team {
						allowed = true
						break
					}
				}
			}
			if !allowed {
				return fmt.Errorf("team membership is required to inherit profile settings")
			}
			if m.settingsRepo == nil {
				return fmt.Errorf("team settings unavailable")
			}
			exists, err := m.settingsRepo.Exists(settingsaccess.Launch(ctx, team), team)
			if err != nil || !exists {
				return fmt.Errorf("selected team settings are not configured")
			}
			req.SettingsTeamID = team
		}
	}
	codexAuthMode, claudeAuthMode := req.CodexAuthMode, req.ClaudeAuthMode
	if !useProfileConnections {
		if req.ProfileCodexAuthMode {
			codexAuthMode = ""
			req.CodexAuthMode = ""
		}
		if req.ProfileClaudeAuthMode {
			claudeAuthMode = ""
			req.ClaudeAuthMode = ""
		}
	}
	var codexConnection, claudeConnection *modelprovider.Connection
	piConnection := profileConfig.PiConnection()
	if !useProfileConnections {
		piConnection = nil
	}
	owners := credentialOwnersForRequest(req)
	// Team-scoped API connections default to the team's settings. Legacy auth
	// file mounting keeps its existing credential_source behavior.
	if req.SettingsTeamID == "" && req.CredentialSource == "" && req.Scope == entities.ScopeTeam && req.TeamID != "" {
		owners = []string{req.TeamID}
	}
	for _, owner := range owners {
		if owner == "" || m.settingsRepo == nil {
			continue
		}
		exists, err := m.settingsRepo.Exists(settingsaccess.Launch(ctx, owner), owner)
		if err != nil {
			return fmt.Errorf("failed to read connection settings")
		}
		if exists {
			settings, err := m.settingsRepo.FindByName(settingsaccess.Launch(ctx, owner), owner)
			if err != nil {
				return fmt.Errorf("failed to read connection settings")
			}
			if codexConnection == nil {
				codexConnection = settings.CodexConnection()
			}
			if claudeConnection == nil {
				claudeConnection = settings.ClaudeConnection()
			}
		}
		files, _ := m.loadCredentialFiles(ctx, owner)
		if len(files) > 0 {
			break
		}
		if codexConnection != nil && claudeConnection != nil {
			break
		}
	}
	if useProfileConnections {
		codexConnection = selectProfileConnection(codexConnection, profileConfig.CodexConnection(), codexAuthMode)
		claudeConnection = selectProfileConnection(claudeConnection, profileConfig.ClaudeConnection(), claudeAuthMode)
	}
	mounted := map[string]bool{}
	if useProfileConnections {
		if profileConfig.CompatibleAPISecretID() != "" {
			codexAuthMode, claudeAuthMode = "", ""
		}
		compatibleIDs := profileConfig.EffectiveCompatibleAPISecretIDs()
		if codexAuthMode != "" && codexAuthMode != "openai_compatible" {
			delete(compatibleIDs, "codex")
		}
		if claudeAuthMode != "" && claudeAuthMode != "anthropic_compatible" {
			delete(compatibleIDs, "claude")
		}
		if len(compatibleIDs) > 0 {
			if req.SettingsTeamID != "" {
				profileOwner = req.SettingsTeamID
			}
			if m.settingsRepo == nil || profileOwner == "" {
				return fmt.Errorf("compatible API settings are unavailable")
			}
			settings, err := m.settingsRepo.FindByName(settingsaccess.Launch(ctx, profileOwner), profileOwner)
			if err != nil || settings == nil {
				return fmt.Errorf("compatible API settings are unavailable")
			}
			for agent, connection := range map[string]**modelprovider.Connection{
				"codex": &codexConnection, "claude": &claudeConnection, "pi": &piConnection,
			} {
				id := compatibleIDs[agent]
				if id == "" {
					continue
				}
				values, err := settings.CompatibleAPISecret(id)
				if err != nil {
					return err
				}
				existing := *connection
				switch agent {
				case "codex":
					existing = selectProfileConnection(existing, profileConfig.CodexConnection(), "openai_compatible")
				case "claude":
					existing = selectProfileConnection(existing, profileConfig.ClaudeConnection(), "anthropic_compatible")
				}
				*connection, err = modelprovider.ApplyCompatibleAPISecret(values, agent, existing)
				if err != nil {
					return err
				}
				mounted[agent] = true
			}
		}
	}

	var err error
	codexConnection, err = modelprovider.SelectAuthMode(codexConnection, codexAuthMode)
	if err != nil {
		return err
	}
	claudeConnection, err = modelprovider.SelectAuthMode(claudeConnection, claudeAuthMode)
	if err != nil {
		return claudeConnectionSettingsError(req, err)
	}
	if claudeConnection != nil && claudeConnection.Compatible() && strings.TrimSpace(claudeConnection.BaseURL) == "" {
		return claudeConnectionSettingsError(req, fmt.Errorf("anthropic_compatible connection base_url is empty"))
	}
	for agent, c := range map[string]*modelprovider.Connection{"codex": codexConnection, "claude": claudeConnection} {
		if c == nil {
			continue
		}
		// The profile-wide model is a fallback for every authentication mode.
		// A mode-specific profile value takes priority over that fallback, while
		// an explicit model on the session request remains the highest layer.
		fallback := modelprovider.ModelForLayers(agent, c.Model, req.ProfileEnvironment)
		if params := profileConfig.Params(); params != nil {
			models := params.ClaudeDefaultModels
			if agent == "codex" {
				models = params.CodexDefaultModels
			}
			if model := strings.TrimSpace(models[c.Mode]); model != "" {
				fallback = model
			}
		}
		c.Model = modelprovider.ModelForLayers(agent, fallback, req.Environment)
		if !mounted[agent] || c.Model != "" {
			if err := c.Validate(agent); err != nil {
				return fmt.Errorf("invalid %s connection: %w", agent, err)
			}
		}
		// Built-in authentication modes may coexist with legacy environment
		// credentials. Only compatible API connections own these variables.
		if c.Compatible() {
			for _, layer := range []map[string]string{req.ProfileEnvironment, req.Environment} {
				for _, key := range modelprovider.ConnectionEnvKeys(agent) {
					if _, ok := layer[key]; ok {
						return fmt.Errorf("%s conflicts with managed %s connection; only model overrides are allowed", key, agent)
					}
				}
			}
		}
	}
	if piConnection != nil {
		if params := profileConfig.Params(); params != nil {
			if model := strings.TrimSpace(params.PiDefaultModel); model != "" {
				piConnection.Model = model
			}
		}
		if req.AgentType == "pi" && req.Model != "" {
			piConnection.Model = req.Model
		}
		if !mounted["pi"] || piConnection.Model != "" {
			if err := piConnection.Validate("pi"); err != nil {
				return fmt.Errorf("invalid pi connection: %w", err)
			}
		}
	}
	req.CodexConnection, req.ClaudeConnection, req.PiConnection = codexConnection, claudeConnection, piConnection
	req.CompatibleAPISecretProviders = mounted
	req.ModelConnectionsResolved = true
	return nil
}

func claudeConnectionSettingsError(req *entities.RunServerRequest, err error) error {
	switch {
	case req.CredentialSource == "session_user":
		err = fmt.Errorf("personal authentication settings: %w", err)
	case req.CredentialSource == "team" || (req.CredentialSource == "" && (req.Scope == entities.ScopeTeam || req.SettingsTeamID != "")):
		err = fmt.Errorf("team authentication settings for the session pool: %w", err)
	case req.CredentialSource == "" && req.UserID != "":
		err = fmt.Errorf("personal authentication settings: %w", err)
	}
	return &entities.ModelConnectionConfigurationError{Cause: err}
}

// applySelectedAgentDefaultModel resolves the provider-specific default only
// after auto agent selection. An explicit session/profile model always wins.
func applySelectedAgentDefaultModel(req *entities.RunServerRequest) {
	if req == nil || req.Model != "" {
		return
	}
	agent := "claude"
	fallback := ""
	switch req.AgentType {
	case "codex-acp":
		agent = "codex"
		if req.CodexConnection != nil {
			fallback = req.CodexConnection.Model
		}
	case "", "claude-acp", "claude-legacy", "claude":
		if req.ClaudeConnection != nil {
			fallback = req.ClaudeConnection.Model
		}
	default:
		return
	}
	// prepareModelConnections has already folded the profile-wide fallback and
	// the authentication-mode-specific profile model into the connection. Only
	// an explicit per-session model may override that resolved value here.
	req.Model = modelprovider.ModelForLayers(agent, fallback, req.Environment)
}

// Validate the selected agent after automatic agent selection and model defaults.
func validateMountedCompatibleAPIModel(req *entities.RunServerRequest) error {
	var agent string
	var connection *modelprovider.Connection
	switch req.AgentType {
	case "codex-acp":
		agent, connection = "codex", req.CodexConnection
	case "claude", "claude-acp", "claude-legacy":
		agent, connection = "claude", req.ClaudeConnection
	case "pi":
		agent, connection = "pi", req.PiConnection
	}
	if !req.CompatibleAPISecretProviders[agent] || connection == nil {
		return nil
	}
	if req.Model != "" {
		connection.Model = req.Model
	}
	if err := modelprovider.ValidateModel(connection.Model); err != nil {
		return fmt.Errorf("compatible API settings require a model for %s: %w", req.AgentType, err)
	}
	return nil
}

func applyModelConnections(settings *sessionsettings.SessionSettings, req *entities.RunServerRequest) {
	if req.SettingsTeamID != "" {
		// Remove process-level personal credentials before applying the selected
		// team's environment, including legacy OAuth/Bedrock configurations.
		settings.UnsetEnv = append(settings.UnsetEnv, modelprovider.ConnectionEnvKeys("codex")...)
		settings.UnsetEnv = append(settings.UnsetEnv, modelprovider.ConnectionEnvKeys("claude")...)
		settings.UnsetEnv = append(settings.UnsetEnv, "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE", "AWS_ROLE_ARN")
	}
	switch req.AgentType {
	case "codex-acp":
		settings.CodexConnection = req.CodexConnection.Clone()
		if req.Model != "" && settings.CodexConnection != nil && settings.CodexConnection.Compatible() {
			settings.CodexConnection.Model = req.Model
		}
	case "", "claude-acp", "claude-legacy", "claude":
		settings.ClaudeConnection = req.ClaudeConnection.Clone()
		if req.Model != "" && settings.ClaudeConnection != nil && settings.ClaudeConnection.Compatible() {
			settings.ClaudeConnection.Model = req.Model
		}
	}
	settings.ApplyModelConnections()
	if req.AgentType == "codex-acp" && len(req.ModelOptions) > 0 {
		// The provisioner registers these in the Codex model catalog so the ACP
		// model switcher can select them (see sessionsettings.CodexModelOptionsEnv).
		if encoded, err := json.Marshal(req.ModelOptions); err == nil {
			if settings.Env == nil {
				settings.Env = map[string]string{}
			}
			settings.Env[sessionsettings.CodexModelOptionsEnv] = string(encoded)
		}
	}
	if req.Model == "" {
		return
	}
	switch req.AgentType {
	case "codex-acp":
		// Compatible connections write their model while compiling the provider.
		if settings.CodexConnection == nil || !settings.CodexConnection.Compatible() {
			if merged, err := sessionsettings.MergeCodexModelConfig(settings.Codex.ConfigTOML, req.Model); err == nil {
				settings.Codex.ConfigTOML = merged
			}
		}
	case "", "claude-acp", "claude-legacy", "claude":
		settings.Env["ANTHROPIC_MODEL"] = req.Model
	}
}

// applyBedrockCredentialsProfile moves a complete static Bedrock credential pair
// out of the process environment and into a session-scoped shared credentials
// file. Selecting the dedicated profile and removing ambient credential sources
// keeps EKS web/container identity from changing which AWS principal Claude uses.
func applyBedrockCredentialsProfile(settings *sessionsettings.SessionSettings) {
	if settings == nil || settings.Env["CLAUDE_CODE_USE_BEDROCK"] != "1" {
		return
	}
	accessKeyID := settings.Env["AWS_ACCESS_KEY_ID"]
	secretAccessKey := settings.Env["AWS_SECRET_ACCESS_KEY"]
	region := settings.Env["AWS_REGION"]
	if region == "" {
		region = settings.Env["AWS_DEFAULT_REGION"]
	}
	if accessKeyID == "" || secretAccessKey == "" {
		return
	}
	// Newlines are not valid in AWS access keys and would also make it possible
	// to inject another INI property or profile.
	if strings.ContainsAny(accessKeyID, "\r\n") || strings.ContainsAny(secretAccessKey, "\r\n") {
		return
	}

	content := fmt.Sprintf("[%s]\naws_access_key_id = %s\naws_secret_access_key = %s\n", bedrockAWSProfile, accessKeyID, secretAccessKey)
	settings.Files = append(settings.Files, sessionsettings.ManagedFile{
		Path:        bedrockCredentialsFile,
		Content:     content,
		Permissions: "0600",
	})
	if region != "" && validAWSRegionPattern.MatchString(region) {
		settings.Files = append(settings.Files, sessionsettings.ManagedFile{
			Path:        bedrockConfigFile,
			Content:     fmt.Sprintf("[profile %s]\nregion = %s\n", bedrockAWSProfile, region),
			Permissions: "0600",
		})
		settings.Env["AWS_CONFIG_FILE"] = bedrockConfigFile
	}
	for _, key := range bedrockAmbientEnvKeys {
		delete(settings.Env, key)
		settings.UnsetEnv = append(settings.UnsetEnv, key)
	}
	settings.Env["AWS_PROFILE"] = bedrockAWSProfile
	settings.Env["AWS_SHARED_CREDENTIALS_FILE"] = bedrockCredentialsFile
}

func (m *KubernetesSessionManager) SetSessionProfileRepository(repo portrepos.SessionProfileRepository) {
	m.sessionProfileRepo = repo
}

// An explicit profile connection is a complete endpoint/credential pair. Never
// send an inherited settings API key to a profile-controlled endpoint.
func selectProfileConnection(base, override *modelprovider.Connection, mode string) *modelprovider.Connection {
	if override == nil || mode != override.Mode {
		return base
	}
	result := override.Clone()
	if result.Model == "" && base != nil {
		result.Model = base.Model
	}
	return result
}
