package services

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/logger"
	"github.com/takutakahashi/agentapi-proxy/pkg/modelprovider"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"k8s.io/client-go/kubernetes/fake"
)

func TestResolveConnectionsAndProfileModel(t *testing.T) {
	personal := entities.NewSettings("user")
	personal.SetCodexConnection(&modelprovider.Connection{Mode: "openai_compatible", BaseURL: "https://personal.example/v1", Model: "default", Authentication: "api_key", APIKey: "personal-key"})
	personal.SetClaudeConnection(&modelprovider.Connection{Mode: "anthropic_compatible", BaseURL: "https://personal.example/anthropic", Model: "claude-default", Authentication: "api_key", APIKey: "claude-key"})
	team := entities.NewSettings("org/team")
	team.SetCodexConnection(&modelprovider.Connection{Mode: "openai_compatible", BaseURL: "https://team.example/v1", Model: "team-model", Authentication: "api_key", APIKey: "team-key"})
	manager := &KubernetesSessionManager{client: fake.NewSimpleClientset(), settingsRepo: &fakeSettingsRepository{settings: map[string]*entities.Settings{"user": personal, "org/team": team}}}
	req := &entities.RunServerRequest{UserID: "user", AgentType: "auto", ProfileEnvironment: map[string]string{"CODEX_MODEL": "profile", "ANTHROPIC_MODEL": "claude-profile"}, Environment: map[string]string{"OPENAI_MODEL": "request"}}
	require.NoError(t, manager.prepareModelConnections(context.Background(), req))
	require.Equal(t, "codex-acp", manager.resolveAutoAgentType(context.Background(), req))
	require.Equal(t, "request", req.CodexConnection.Model)
	require.Equal(t, "personal-key", req.CodexConnection.APIKey)
	require.Equal(t, "default", personal.CodexConnection().Model)
	req.AgentType = "claude-acp"
	settings := &sessionsettings.SessionSettings{}
	applyModelConnections(settings, req)
	require.Nil(t, settings.CodexConnection)
	require.Equal(t, "claude-profile", settings.Env["ANTHROPIC_MODEL"])
	require.NotContains(t, settings.Env, "CCPLANT_CODEX_API_KEY")
	req = &entities.RunServerRequest{UserID: "user", Scope: entities.ScopeTeam, TeamID: "org/team", CredentialSource: "team", AgentType: "codex-acp"}
	require.NoError(t, manager.prepareModelConnections(context.Background(), req))
	require.Equal(t, "team-key", req.CodexConnection.APIKey)
	req = &entities.RunServerRequest{Scope: entities.ScopeTeam, TeamID: "org/team"}
	require.NoError(t, manager.prepareModelConnections(context.Background(), req))
	require.Equal(t, "team-key", req.CodexConnection.APIKey)
	req = &entities.RunServerRequest{AgentType: "", ClaudeConnection: personal.ClaudeConnection()}
	legacy := &sessionsettings.SessionSettings{}
	applyModelConnections(legacy, req)
	require.Equal(t, "claude-key", legacy.Env["ANTHROPIC_API_KEY"])
	require.NotContains(t, legacy.Env, "ANTHROPIC_AUTH_TOKEN")
	req = &entities.RunServerRequest{UserID: "user", CredentialSource: "none"}
	require.NoError(t, manager.prepareModelConnections(context.Background(), req))
	require.Nil(t, req.CodexConnection)
	require.Nil(t, req.ClaudeConnection)
	req = &entities.RunServerRequest{UserID: "user", ProfileEnvironment: map[string]string{"OPENAI_BASE_URL": "https://other.example"}}
	require.Error(t, manager.prepareModelConnections(context.Background(), req))
	require.False(t, req.ModelConnectionsResolved)
	require.Error(t, manager.prepareModelConnections(context.Background(), req))
}

func TestGenericModelOverrideUsesSelectedAgent(t *testing.T) {
	connection := &modelprovider.Connection{Mode: "openai_compatible", BaseURL: "https://example.com/v1", Model: "connection-default", Authentication: "api_key", APIKey: "secret"}

	codex := &sessionsettings.SessionSettings{Codex: sessionsettings.CodexConfig{ConfigTOML: "approval-mode = \"full-auto\"\n"}}
	applyModelConnections(codex, &entities.RunServerRequest{AgentType: "codex-acp", Model: "profile-model", CodexConnection: connection})
	require.Equal(t, "profile-model", codex.CodexConnection.Model)
	require.Equal(t, "connection-default", connection.Model)

	accountCodex := &sessionsettings.SessionSettings{Codex: sessionsettings.CodexConfig{ConfigTOML: "approval-mode = \"full-auto\"\n"}}
	applyModelConnections(accountCodex, &entities.RunServerRequest{AgentType: "codex-acp", Model: "account-model"})
	require.Contains(t, accountCodex.Codex.ConfigTOML, "model =")
	require.Contains(t, accountCodex.Codex.ConfigTOML, "account-model")

	claude := &sessionsettings.SessionSettings{}
	applyModelConnections(claude, &entities.RunServerRequest{AgentType: "claude-acp", Model: "claude-model"})
	require.Equal(t, "claude-model", claude.Env["ANTHROPIC_MODEL"])

	pi := &sessionsettings.SessionSettings{}
	applyModelConnections(pi, &entities.RunServerRequest{AgentType: "pi", Model: "ollama/model"})
	require.NotContains(t, pi.Env, "PI_MODEL")
}

func TestApplyBedrockCredentialsProfile(t *testing.T) {
	settings := &sessionsettings.SessionSettings{Env: map[string]string{
		"CLAUDE_CODE_USE_BEDROCK":                "1",
		"AWS_ACCESS_KEY_ID":                      "AKIATEST",
		"AWS_SECRET_ACCESS_KEY":                  "secret/key",
		"AWS_SESSION_TOKEN":                      "stale-session-token",
		"AWS_ROLE_ARN":                           "arn:aws:iam::123:role/wif",
		"AWS_WEB_IDENTITY_TOKEN_FILE":            "/var/run/token",
		"AWS_CONTAINER_CREDENTIALS_FULL_URI":     "http://169.254.170.23/v1/credentials",
		"AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE": "/var/run/pod-identity-token",
		"AWS_REGION":                             "ap-northeast-1",
	}}

	applyBedrockCredentialsProfile(settings)

	require.Equal(t, bedrockAWSProfile, settings.Env["AWS_PROFILE"])
	require.Equal(t, bedrockCredentialsFile, settings.Env["AWS_SHARED_CREDENTIALS_FILE"])
	require.Equal(t, bedrockConfigFile, settings.Env["AWS_CONFIG_FILE"])
	for _, key := range bedrockAmbientEnvKeys {
		require.NotContains(t, settings.Env, key)
		require.Contains(t, settings.UnsetEnv, key)
	}
	require.Len(t, settings.Files, 2)
	require.Equal(t, bedrockCredentialsFile, settings.Files[0].Path)
	require.Equal(t, "0600", settings.Files[0].Permissions)
	require.Equal(t, "[bedrock]\naws_access_key_id = AKIATEST\naws_secret_access_key = secret/key\n", settings.Files[0].Content)
	require.Equal(t, bedrockConfigFile, settings.Files[1].Path)
	require.Equal(t, "0600", settings.Files[1].Permissions)
	require.Equal(t, "[profile bedrock]\nregion = ap-northeast-1\n", settings.Files[1].Content)
}

func TestApplyBedrockCredentialsProfileUsesDefaultRegion(t *testing.T) {
	settings := &sessionsettings.SessionSettings{Env: map[string]string{
		"CLAUDE_CODE_USE_BEDROCK": "1",
		"AWS_ACCESS_KEY_ID":       "AKIATEST",
		"AWS_SECRET_ACCESS_KEY":   "secret/key",
		"AWS_DEFAULT_REGION":      "us-west-2",
	}}

	applyBedrockCredentialsProfile(settings)

	require.NotContains(t, settings.Env, "AWS_DEFAULT_REGION")
	require.Equal(t, bedrockConfigFile, settings.Env["AWS_CONFIG_FILE"])
	require.Len(t, settings.Files, 2)
	require.Equal(t, "[profile bedrock]\nregion = us-west-2\n", settings.Files[1].Content)
}

func TestApplyBedrockCredentialsProfileRequiresCompleteSafePair(t *testing.T) {
	for _, env := range []map[string]string{
		{"CLAUDE_CODE_USE_BEDROCK": "0", "AWS_ACCESS_KEY_ID": "AKIA", "AWS_SECRET_ACCESS_KEY": "secret"},
		{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_ACCESS_KEY_ID": "AKIA"},
		{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_ACCESS_KEY_ID": "AKIA\ninjected", "AWS_SECRET_ACCESS_KEY": "secret"},
	} {
		settings := &sessionsettings.SessionSettings{Env: env}
		applyBedrockCredentialsProfile(settings)
		require.Empty(t, settings.Files)
		require.Empty(t, settings.Env["AWS_PROFILE"])
	}
}

func TestPiProfileConnectionIsResolvedWithoutEnvironment(t *testing.T) {
	cfg := entities.NewSessionProfileConfig()
	cfg.SetPiConnection(&modelprovider.Connection{Mode: "openai_compatible", BaseURL: "https://mock.example/v1", Model: "ani-1", Authentication: "none"})
	profile := entities.NewSessionProfile("profile", "Pi", "user")
	profile.SetConfig(cfg)
	manager := &KubernetesSessionManager{client: fake.NewSimpleClientset(), sessionProfileRepo: profileConnectionRepository{profile: profile}}
	req := &entities.RunServerRequest{UserID: "user", AgentType: "pi", ResolvedSessionProfileID: "profile"}

	require.NoError(t, manager.prepareModelConnections(context.Background(), req))
	require.Equal(t, "https://mock.example/v1", req.PiConnection.BaseURL)
	require.Equal(t, "ani-1", req.PiConnection.Model)
	require.Empty(t, req.ProfileEnvironment)
	require.Empty(t, req.Environment)
}

func TestSelectedAgentUsesItsDefaultModel(t *testing.T) {
	tests := []struct {
		name      string
		agentType string
		explicit  string
		want      string
	}{
		{name: "auto selected codex", agentType: "codex-acp", want: "openai-default"},
		{name: "auto selected claude", agentType: "claude-acp", want: "anthropic-default"},
		{name: "explicit override wins", agentType: "codex-acp", explicit: "profile-model", want: "profile-model"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := &entities.RunServerRequest{
				AgentType:        tt.agentType,
				Model:            tt.explicit,
				CodexConnection:  &modelprovider.Connection{Mode: "auth_json", Model: "openai-default"},
				ClaudeConnection: &modelprovider.Connection{Mode: "oauth", Model: "anthropic-default"},
			}
			applySelectedAgentDefaultModel(req)
			require.Equal(t, tt.want, req.Model)
		})
	}
}

func TestSelectedAgentKeepsResolvedModeSpecificModel(t *testing.T) {
	req := &entities.RunServerRequest{
		AgentType: "claude-acp",
		ClaudeConnection: &modelprovider.Connection{
			Mode:  "oauth",
			Model: "mode-specific-model",
		},
		ProfileEnvironment: map[string]string{"ANTHROPIC_MODEL": "profile-model"},
	}

	applySelectedAgentDefaultModel(req)

	require.Equal(t, "mode-specific-model", req.Model)
	settings := &sessionsettings.SessionSettings{}
	applyModelConnections(settings, req)
	require.Equal(t, "mode-specific-model", settings.Env["ANTHROPIC_MODEL"])

	req.Model = ""
	req.Environment = map[string]string{"ANTHROPIC_MODEL": "session-model"}
	applySelectedAgentDefaultModel(req)
	require.Equal(t, "session-model", req.Model)
}

func TestBuiltInAuthDefaultModelAllowsLegacyCredentialEnvironment(t *testing.T) {
	personal := entities.NewSettings("user")
	personal.SetClaudeConnection(&modelprovider.Connection{Mode: "oauth", Model: "anthropic-default"})
	manager := &KubernetesSessionManager{client: fake.NewSimpleClientset(), settingsRepo: &fakeSettingsRepository{settings: map[string]*entities.Settings{"user": personal}}}
	req := &entities.RunServerRequest{
		UserID:             "user",
		AgentType:          "claude-acp",
		ProfileEnvironment: map[string]string{"ANTHROPIC_API_KEY": "legacy-key"},
	}
	require.NoError(t, manager.prepareModelConnections(context.Background(), req))
	applySelectedAgentDefaultModel(req)
	require.Equal(t, "anthropic-default", req.Model)
}

func TestSessionAuthenticationOverrides(t *testing.T) {
	personal := entities.NewSettings("user")
	personal.SetCodexConnection(&modelprovider.Connection{Mode: "openai_compatible", BaseURL: "https://example.com/v1", Model: "default", Authentication: "api_key", APIKey: "secret"})
	personal.SetClaudeConnection(&modelprovider.Connection{Mode: "anthropic_compatible", BaseURL: "https://example.com", Model: "default", Authentication: "api_key", APIKey: "secret"})
	manager := &KubernetesSessionManager{client: fake.NewSimpleClientset(), settingsRepo: &fakeSettingsRepository{settings: map[string]*entities.Settings{"user": personal}}}
	for _, mode := range []string{"oauth", "bedrock"} {
		req := &entities.RunServerRequest{UserID: "user", AgentType: "claude-acp", CodexAuthMode: "auth_json", ClaudeAuthMode: mode}
		require.NoError(t, manager.prepareModelConnections(context.Background(), req))
		require.Equal(t, "auth_json", req.CodexConnection.Mode)
		require.Equal(t, mode, req.ClaudeConnection.Mode)
		require.Empty(t, req.ClaudeConnection.APIKey)
		settings := &sessionsettings.SessionSettings{Env: map[string]string{"ANTHROPIC_API_KEY": "stale", "ANTHROPIC_BASE_URL": "https://stale.example"}}
		applyModelConnections(settings, req)
		require.NotContains(t, settings.Env, "ANTHROPIC_API_KEY")
		require.NotContains(t, settings.Env, "ANTHROPIC_BASE_URL")
	}
	require.Equal(t, "openai_compatible", personal.CodexConnection().Mode)
	require.Equal(t, "anthropic_compatible", personal.ClaudeConnection().Mode)
	req := &entities.RunServerRequest{UserID: "user", CodexAuthMode: "openai_compatible", ProfileEnvironment: map[string]string{"CODEX_MODEL": "override"}}
	require.NoError(t, manager.prepareModelConnections(context.Background(), req))
	require.Equal(t, "override", req.CodexConnection.Model)
	for _, req := range []*entities.RunServerRequest{
		{CodexAuthMode: "invalid"}, {ClaudeAuthMode: "invalid"},
		{CodexAuthMode: "openai_compatible"}, {ClaudeAuthMode: "anthropic_compatible"},
		{UserID: "user", CredentialSource: "none", CodexAuthMode: "openai_compatible"},
	} {
		require.Error(t, manager.prepareModelConnections(context.Background(), req))
		require.False(t, req.ModelConnectionsResolved)
	}
}

type profileConnectionRepository struct {
	portrepos.SessionProfileRepository
	profile *entities.SessionProfile
}

func (r profileConnectionRepository) Get(_ context.Context, _ string) (*entities.SessionProfile, error) {
	return r.profile, nil
}

func TestProfileConnectionOverridesEndpointAndKey(t *testing.T) {
	global := entities.NewSettings("user")
	global.SetCodexConnection(&modelprovider.Connection{Mode: "auth_json", BaseURL: "https://global.example/v1", Model: "default", Authentication: "api_key", APIKey: "global-key"})
	cfg := entities.NewSessionProfileConfig()
	cfg.SetCodexConnection(&modelprovider.Connection{Mode: "openai_compatible", BaseURL: "https://profile.example/v1", Authentication: "api_key", APIKey: "profile-key"})
	cfg.SetParams(&entities.SessionParams{CodexDefaultModels: map[string]string{"auth_json": "profile-account-model", "openai_compatible": "profile-gateway-model"}})
	profile := entities.NewSessionProfile("profile", "Profile", "user")
	profile.SetConfig(cfg)
	manager := &KubernetesSessionManager{client: fake.NewSimpleClientset(), settingsRepo: &fakeSettingsRepository{settings: map[string]*entities.Settings{"user": global}}, sessionProfileRepo: profileConnectionRepository{profile: profile}}
	req := &entities.RunServerRequest{UserID: "user", AgentType: "codex-acp", ResolvedSessionProfileID: "profile", CodexAuthMode: "openai_compatible"}
	require.NoError(t, manager.prepareModelConnections(context.Background(), req))
	require.Equal(t, "https://profile.example/v1", req.CodexConnection.BaseURL)
	require.Equal(t, "profile-key", req.CodexConnection.APIKey)
	require.Equal(t, "profile-gateway-model", req.CodexConnection.Model)
	require.Equal(t, "global-key", global.CodexConnection().APIKey)
	// Internal worker transport carries the profile ID, not its secret.
	encoded, err := json.Marshal(req)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "profile-key")
	require.Contains(t, string(encoded), "ResolvedSessionProfileID")
	req = &entities.RunServerRequest{UserID: "user", ResolvedSessionProfileID: "profile", CodexAuthMode: "auth_json"}
	require.NoError(t, manager.prepareModelConnections(context.Background(), req))
	require.Equal(t, "auth_json", req.CodexConnection.Mode)
	require.Equal(t, "profile-account-model", req.CodexConnection.Model)
	require.Empty(t, req.CodexConnection.APIKey)
	// A personal profile may provide its complete connection while the personal
	// session selects the session user's credential scope.
	req = &entities.RunServerRequest{UserID: "user", CredentialSource: "session_user", ResolvedSessionProfileID: "profile", CodexAuthMode: "openai_compatible", ProfileEnvironment: map[string]string{"CODEX_MODEL": "profile-model"}}
	require.NoError(t, manager.prepareModelConnections(context.Background(), req))
	require.Equal(t, "profile-gateway-model", req.CodexConnection.Model)
	require.Equal(t, "profile-key", req.CodexConnection.APIKey)
	// An explicit model supplied for this session still overrides profile defaults.
	req = &entities.RunServerRequest{UserID: "user", CredentialSource: "session_user", ResolvedSessionProfileID: "profile", CodexAuthMode: "openai_compatible", ProfileEnvironment: map[string]string{"CODEX_MODEL": "profile-model"}, Environment: map[string]string{"CODEX_MODEL": "session-model"}}
	require.NoError(t, manager.prepareModelConnections(context.Background(), req))
	require.Equal(t, "session-model", req.CodexConnection.Model)
	req = &entities.RunServerRequest{UserID: "user", CredentialSource: "none", ResolvedSessionProfileID: "profile", CodexAuthMode: "openai_compatible"}
	require.Error(t, manager.prepareModelConnections(context.Background(), req))
}

func TestProfileTeamSettingsInheritance(t *testing.T) {
	team := entities.NewSettings("org/team")
	team.SetCodexConnection(&modelprovider.Connection{Mode: "openai_compatible", BaseURL: "https://team.example/v1", Model: "team-model", Authentication: "api_key", APIKey: "team-key"})
	personal := entities.NewSettings("user")
	personal.SetCodexConnection(&modelprovider.Connection{Mode: "openai_compatible", BaseURL: "https://personal.example/v1", Model: "personal-model", Authentication: "api_key", APIKey: "personal-key"})
	cfg := entities.NewSessionProfileConfig()
	cfg.SetSettingsTeamID("org/team")
	profile := entities.NewSessionProfile("profile", "Profile", "user")
	profile.SetConfig(cfg)
	manager := &KubernetesSessionManager{client: fake.NewSimpleClientset(), settingsRepo: &fakeSettingsRepository{settings: map[string]*entities.Settings{"user": personal, "org/team": team}}, sessionProfileRepo: profileConnectionRepository{profile: profile}}
	req := &entities.RunServerRequest{UserID: "user", Teams: []string{"org/team"}, ResolvedSessionProfileID: "profile", CredentialSource: "session_user"}
	require.NoError(t, manager.prepareModelConnections(context.Background(), req))
	require.Equal(t, "personal-key", req.CodexConnection.APIKey)
	require.Equal(t, "personal-model", req.CodexConnection.Model)
	require.Equal(t, []string{"user"}, credentialOwnersForRequest(req))
	require.Equal(t, []string{"org/team"}, credentialOwnersForRequest(&entities.RunServerRequest{
		UserID: "user", Scope: entities.ScopeUser, SettingsTeamID: "org/team",
	}))
	cfg.SetCodexConnection(&modelprovider.Connection{Mode: "openai_compatible", BaseURL: "https://profile.example/v1", Authentication: "api_key", APIKey: "profile-key"})
	profile.SetConfig(cfg)
	req = &entities.RunServerRequest{UserID: "user", Teams: []string{"org/team"}, ResolvedSessionProfileID: "profile", CodexAuthMode: "openai_compatible", ProfileEnvironment: map[string]string{"CODEX_MODEL": "override-model"}}
	require.NoError(t, manager.prepareModelConnections(context.Background(), req))
	require.Equal(t, "profile-key", req.CodexConnection.APIKey)
	require.Equal(t, "override-model", req.CodexConnection.Model)
	for _, req := range []*entities.RunServerRequest{
		{UserID: "user", ResolvedSessionProfileID: "profile"},
		{UserID: "user", Teams: []string{"org/team"}, Scope: entities.ScopeTeam, TeamID: "org/other", ResolvedSessionProfileID: "profile"},
	} {
		require.Error(t, manager.prepareModelConnections(context.Background(), req))
		require.False(t, req.ModelConnectionsResolved)
	}
	// Explicitly selected missing settings never fall back to personal settings.
	delete(manager.settingsRepo.(*fakeSettingsRepository).settings, "org/team")
	req = &entities.RunServerRequest{UserID: "user", Teams: []string{"org/team"}, ResolvedSessionProfileID: "profile"}
	require.Error(t, manager.prepareModelConnections(context.Background(), req))
}

func TestTeamProfileUsesOwningTeamSettingsInPersonalSession(t *testing.T) {
	team := entities.NewSettings("org/team")
	team.SetCodexConnection(&modelprovider.Connection{Mode: "openai_compatible", BaseURL: "https://team.example/v1", Model: "team-model", Authentication: "api_key", APIKey: "team-key"})
	personal := entities.NewSettings("user")
	personal.SetCodexConnection(&modelprovider.Connection{Mode: "openai_compatible", BaseURL: "https://personal.example/v1", Model: "personal-model", Authentication: "api_key", APIKey: "personal-key"})
	profile := entities.NewSessionProfile("profile", "Team Profile", "owner")
	profile.SetScope(entities.ScopeTeam)
	profile.SetTeamID("org/team")
	profileConfig := entities.NewSessionProfileConfig()
	profileConfig.SetCodexConnection(&modelprovider.Connection{Mode: "openai_compatible", BaseURL: "https://profile.example/v1", Model: "profile-model", Authentication: "api_key", APIKey: "profile-key"})
	profile.SetConfig(profileConfig)
	manager := &KubernetesSessionManager{
		client:             fake.NewSimpleClientset(),
		settingsRepo:       &fakeSettingsRepository{settings: map[string]*entities.Settings{"org/team": team, "user": personal}},
		sessionProfileRepo: profileConnectionRepository{profile: profile},
	}

	req := &entities.RunServerRequest{
		UserID: "user", Scope: entities.ScopeUser, Teams: []string{"org/team"},
		ResolvedSessionProfileID: "profile", CredentialSource: "session_user", CodexAuthMode: "openai_compatible",
	}
	require.NoError(t, manager.prepareModelConnections(context.Background(), req))
	require.Equal(t, "org/team", req.SettingsTeamID)
	require.Equal(t, "personal-key", req.CodexConnection.APIKey)
	require.Equal(t, "personal-model", req.CodexConnection.Model)

	req = &entities.RunServerRequest{
		UserID: "user", Scope: entities.ScopeUser, Teams: []string{"other/team"},
		ResolvedSessionProfileID: "profile",
	}
	require.Error(t, manager.prepareModelConnections(context.Background(), req))
}

func TestTeamProfileAuthModeIsIgnoredWithPersonalCredentials(t *testing.T) {
	personal := entities.NewSettings("user")
	personal.SetAuthMode(entities.AuthModeOAuth)
	personal.SetClaudeCodeOAuthToken("personal-oauth-token")
	personal.SetCodexConnection(&modelprovider.Connection{Mode: "auth_json", Model: "personal-codex-model"})
	personal.SetClaudeConnection(&modelprovider.Connection{Mode: "oauth", Model: "personal-model"})
	team := entities.NewSettings("org/team")
	team.SetAuthMode(entities.AuthModeAnthropicCompatible)
	team.SetClaudeConnection(&modelprovider.Connection{Mode: "anthropic_compatible", BaseURL: "https://team.example/anthropic", Model: "team-model", Authentication: "api_key", APIKey: "team-key"})
	profile := entities.NewSessionProfile("profile", "Team Profile", "owner")
	profile.SetScope(entities.ScopeTeam)
	profile.SetTeamID("org/team")
	profileConfig := entities.NewSessionProfileConfig()
	profileConfig.SetClaudeConnection(&modelprovider.Connection{Mode: "anthropic_compatible", BaseURL: "https://profile.example/anthropic", Model: "profile-model", Authentication: "api_key", APIKey: "profile-key"})
	profileConfig.SetParams(&entities.SessionParams{ClaudeAuthMode: "anthropic_compatible"})
	profile.SetConfig(profileConfig)
	manager, err := NewKubernetesSessionManagerWithClient(&config.Config{KubernetesSession: config.KubernetesSessionConfig{
		Namespace: "test", Image: "test-image", BasePort: 9000, PVCEnabled: boolPtrForTest(false),
	}}, false, logger.NewLogger(), fake.NewSimpleClientset())
	require.NoError(t, err)
	manager.SetSettingsRepository(&fakeSettingsRepository{settings: map[string]*entities.Settings{"user": personal, "org/team": team}})
	manager.SetSessionProfileRepository(profileConnectionRepository{profile: profile})

	personalRequest := &entities.RunServerRequest{
		UserID: "user", Scope: entities.ScopeUser, Teams: []string{"org/team"}, AgentType: "claude-acp",
		ResolvedSessionProfileID: "profile", CredentialSource: "session_user", ClaudeAuthMode: "anthropic_compatible",
		ProfileClaudeAuthMode: true,
	}
	require.NoError(t, manager.prepareModelConnections(context.Background(), personalRequest))
	require.Empty(t, personalRequest.ClaudeAuthMode)
	require.Equal(t, "oauth", personalRequest.ClaudeConnection.Mode)
	require.Equal(t, "personal-model", personalRequest.ClaudeConnection.Model)
	resolved := manager.resolveSettings(context.Background(), nil, personalRequest)
	require.Equal(t, "personal-oauth-token", resolved.EnvVars["CLAUDE_CODE_OAUTH_TOKEN"])
	require.NotContains(t, resolved.EnvVars, "ANTHROPIC_BASE_URL")
	require.NotContains(t, resolved.EnvVars, "ANTHROPIC_API_KEY")

	codexRequest := &entities.RunServerRequest{
		UserID: "user", Scope: entities.ScopeUser, Teams: []string{"org/team"}, AgentType: "codex-acp",
		ResolvedSessionProfileID: "profile", CredentialSource: "session_user", CodexAuthMode: "openai_compatible",
		ProfileCodexAuthMode: true,
	}
	require.NoError(t, manager.prepareModelConnections(context.Background(), codexRequest))
	require.Empty(t, codexRequest.CodexAuthMode)
	require.Equal(t, "auth_json", codexRequest.CodexConnection.Mode)

	teamRequest := &entities.RunServerRequest{
		UserID: "user", Scope: entities.ScopeTeam, TeamID: "org/team", Teams: []string{"org/team"}, AgentType: "claude-acp",
		ResolvedSessionProfileID: "profile", CredentialSource: "team", ClaudeAuthMode: "anthropic_compatible",
		ProfileClaudeAuthMode: true,
	}
	require.NoError(t, manager.prepareModelConnections(context.Background(), teamRequest))
	require.Equal(t, "anthropic_compatible", teamRequest.ClaudeAuthMode)
	require.Equal(t, "anthropic_compatible", teamRequest.ClaudeConnection.Mode)
	require.Equal(t, "https://profile.example/anthropic", teamRequest.ClaudeConnection.BaseURL)

	teamCredentialRequest := &entities.RunServerRequest{
		UserID: "user", Scope: entities.ScopeUser, Teams: []string{"org/team"}, AgentType: "claude-acp",
		ResolvedSessionProfileID: "profile", CredentialSource: "team", ClaudeAuthMode: "anthropic_compatible",
		ProfileClaudeAuthMode: true,
	}
	require.NoError(t, manager.prepareModelConnections(context.Background(), teamCredentialRequest))
	require.Equal(t, "anthropic_compatible", teamCredentialRequest.ClaudeAuthMode)
	require.Equal(t, "https://profile.example/anthropic", teamCredentialRequest.ClaudeConnection.BaseURL)

	explicitRequest := &entities.RunServerRequest{
		UserID: "user", Scope: entities.ScopeUser, Teams: []string{"org/team"}, AgentType: "claude-acp",
		ResolvedSessionProfileID: "profile", CredentialSource: "session_user", ClaudeAuthMode: "anthropic_compatible",
	}
	err = manager.prepareModelConnections(context.Background(), explicitRequest)
	require.EqualError(t, err, "personal authentication settings: anthropic_compatible connection must be configured in authentication settings (base_url is empty)")
	require.Equal(t, "anthropic_compatible", explicitRequest.ClaudeAuthMode)
}

func TestCodexModelOptionsEnv(t *testing.T) {
	req := &entities.RunServerRequest{AgentType: "codex-acp", ModelOptions: []string{"glm-5.2", "glm-5.3"}}
	settings := &sessionsettings.SessionSettings{}
	applyModelConnections(settings, req)
	require.JSONEq(t, `["glm-5.2","glm-5.3"]`, settings.Env[sessionsettings.CodexModelOptionsEnv])

	codex := &sessionsettings.SessionSettings{}
	applyModelConnections(codex, &entities.RunServerRequest{AgentType: "codex-acp"})
	require.NotContains(t, codex.Env, sessionsettings.CodexModelOptionsEnv)

	claude := &sessionsettings.SessionSettings{}
	applyModelConnections(claude, &entities.RunServerRequest{AgentType: "claude-acp", ModelOptions: []string{"sonnet"}})
	require.NotContains(t, claude.Env, sessionsettings.CodexModelOptionsEnv)

	pi := &sessionsettings.SessionSettings{}
	applyModelConnections(pi, &entities.RunServerRequest{AgentType: "pi", ModelOptions: []string{"ollama/model"}})
	require.NotContains(t, pi.Env, sessionsettings.CodexModelOptionsEnv)
}

func TestMountCompatibleAPISecretWithOnlySelectedAgentModel(t *testing.T) {
	personal := entities.NewSettings("user")
	personal.SetSecretSettings([]entities.SecretSetting{{
		ID: "gateway", Tags: []string{modelprovider.CompatibleAPISecretTag},
		Values: map[string]string{"base_url": "https://gateway.example", "api_key": "test-key"},
	}})
	profile := entities.NewSessionProfile("profile", "gateway", "user")
	cfg := profile.Config()
	cfg.SetCompatibleAPISecretID("gateway")
	profile.SetConfig(cfg)
	manager := &KubernetesSessionManager{
		client:             fake.NewSimpleClientset(),
		settingsRepo:       &fakeSettingsRepository{settings: map[string]*entities.Settings{"user": personal}},
		sessionProfileRepo: profileConnectionRepository{profile: profile},
	}
	for _, agent := range []string{"claude-acp", "codex-acp", "pi"} {
		t.Run(agent, func(t *testing.T) {
			req := &entities.RunServerRequest{
				UserID: "user", Scope: entities.ScopeUser, ResolvedSessionProfileID: "profile",
				AgentType: agent, Model: "test-model",
			}
			require.NoError(t, manager.prepareModelConnections(context.Background(), req))
			require.Len(t, req.CompatibleAPISecretProviders, 3)
			require.NoError(t, validateMountedCompatibleAPIModel(req))
		})
	}
}

func TestCompatibleAPISecretPreservesOtherProviderAuth(t *testing.T) {
	personal := entities.NewSettings("user")
	personal.SetSecretSettings([]entities.SecretSetting{{
		ID: "codex-gateway", Tags: []string{modelprovider.CompatibleAPISecretTag},
		Values: map[string]string{"codex_base_url": "https://gateway.example/v1", "codex_api_key": "fixture"},
	}})
	profile := entities.NewSessionProfile("profile", "gateway", "user")
	cfg := profile.Config()
	cfg.SetCompatibleAPISecretIDs(map[string]string{"codex": "codex-gateway"})
	profile.SetConfig(cfg)
	manager := &KubernetesSessionManager{
		client:             fake.NewSimpleClientset(),
		settingsRepo:       &fakeSettingsRepository{settings: map[string]*entities.Settings{"user": personal}},
		sessionProfileRepo: profileConnectionRepository{profile: profile},
	}
	req := &entities.RunServerRequest{
		UserID: "user", Scope: entities.ScopeUser, ResolvedSessionProfileID: "profile",
		AgentType: "claude-acp", CodexAuthMode: "openai_compatible", ClaudeAuthMode: "bedrock",
	}
	require.NoError(t, manager.prepareModelConnections(context.Background(), req))
	require.Equal(t, "https://gateway.example/v1", req.CodexConnection.BaseURL)
	require.Equal(t, "bedrock", req.ClaudeConnection.Mode)
	require.Nil(t, req.PiConnection)
	require.NoError(t, validateMountedCompatibleAPIModel(req))
	req.AgentType = "codex-acp"
	require.Error(t, validateMountedCompatibleAPIModel(req))
	req.Model = "fixture-model"
	require.NoError(t, validateMountedCompatibleAPIModel(req))
}

func TestCompatibleAPIPiDefaultModel(t *testing.T) {
	personal := entities.NewSettings("user")
	personal.SetSecretSettings([]entities.SecretSetting{{
		ID: "gateway", Tags: []string{modelprovider.CompatibleAPISecretTag},
		Values: map[string]string{"base_url": "https://gateway.example/v1", "api_key": "fixture"},
	}})
	profile := entities.NewSessionProfile("profile", "gateway", "user")
	cfg := profile.Config()
	cfg.SetCompatibleAPISecretIDs(map[string]string{"pi": "gateway"})
	cfg.SetParams(&entities.SessionParams{PiDefaultModel: "profile-pi-model"})
	profile.SetConfig(cfg)
	manager := &KubernetesSessionManager{
		client:             fake.NewSimpleClientset(),
		settingsRepo:       &fakeSettingsRepository{settings: map[string]*entities.Settings{"user": personal}},
		sessionProfileRepo: profileConnectionRepository{profile: profile},
	}
	for _, explicit := range []string{"", "session-pi-model"} {
		req := &entities.RunServerRequest{
			UserID: "user", Scope: entities.ScopeUser, ResolvedSessionProfileID: "profile",
			AgentType: "pi", Model: explicit,
		}
		require.NoError(t, manager.prepareModelConnections(context.Background(), req))
		require.NoError(t, validateMountedCompatibleAPIModel(req))
		want := "profile-pi-model"
		if explicit != "" {
			want = explicit
		}
		require.Equal(t, want, buildPiConfig(req.PiConnection).SettingsJSON["defaultModel"])
	}
}

func TestScheduledPoolProvisionUsesSelectedAuthenticationSettings(t *testing.T) {
	const teamID = "org/team"
	team := entities.NewSettings(teamID)
	team.SetClaudeConnection(&modelprovider.Connection{Mode: "oauth"})
	profile := entities.NewSessionProfile("profile", "Team Profile", "profile-owner")
	profile.SetScope(entities.ScopeTeam)
	profile.SetTeamID(teamID)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetParams(&entities.SessionParams{ClaudeAuthMode: "anthropic_compatible"})
	profile.SetConfig(cfg)

	for _, tc := range []struct {
		name, source, personalURL, wantError string
	}{
		{name: "personal compatible", source: "session_user", personalURL: "https://personal.example"},
		{name: "personal OAuth", source: "session_user"},
		{name: "team connection missing", source: "team", wantError: "team authentication settings for the session pool: anthropic_compatible connection must be configured in authentication settings (base_url is empty)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			personal := entities.NewSettings("schedule-owner")
			personal.SetClaudeConnection(&modelprovider.Connection{Mode: "oauth"})
			if tc.personalURL != "" {
				personal.SetClaudeConnection(&modelprovider.Connection{
					Mode: "anthropic_compatible", BaseURL: tc.personalURL, Authentication: "api_key", APIKey: "test-key", Model: "claude-test",
				})
			}
			manager, err := NewKubernetesSessionManagerWithClient(&config.Config{KubernetesSession: config.KubernetesSessionConfig{
				Namespace: "test", Image: "test-image", BasePort: 9000, PVCEnabled: boolPtrForTest(false),
			}}, false, logger.NewLogger(), fake.NewSimpleClientset())
			require.NoError(t, err)
			manager.SetSettingsRepository(&fakeSettingsRepository{settings: map[string]*entities.Settings{personal.Name(): personal, teamID: team}})
			manager.SetSessionProfileRepository(profileConnectionRepository{profile: profile})
			// /start marks the mode inherited when it reapplies the profile.
			req := &entities.RunServerRequest{
				UserID: "schedule-owner", Scope: entities.ScopeUser, Teams: []string{teamID},
				Tags: map[string]string{"schedule_id": "schedule"}, Pool: "pool", AgentType: "claude-acp",
				ResolvedSessionProfileID: profile.ID(), CredentialSource: tc.source,
				ClaudeAuthMode: "anthropic_compatible", ProfileClaudeAuthMode: true,
			}
			settings, err := manager.BuildRemoteProvisionSettings(t.Context(), "session", req)
			if tc.wantError != "" {
				require.EqualError(t, err, tc.wantError)
				var configErr *entities.ModelConnectionConfigurationError
				require.ErrorAs(t, err, &configErr)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, settings.ClaudeConnection)
			require.Equal(t, tc.personalURL, settings.ClaudeConnection.BaseURL)
			require.Equal(t, personal.ClaudeConnection().Mode, settings.ClaudeConnection.Mode)
		})
	}
}

func TestTeamPoolPiProfileWithoutManagedCredentials(t *testing.T) {
	profile := entities.NewSessionProfile("profile", "Pi", "user")
	profile.SetScope(entities.ScopeTeam)
	profile.SetTeamID("org/team")
	cfg := profile.Config()
	cfg.SetPiConnection(&modelprovider.Connection{
		Mode: "openai_compatible", Authentication: "none",
		BaseURL: "http://127.0.0.1:19677/v1", Model: "team-pool-fixture",
	})
	profile.SetConfig(cfg)
	manager := &KubernetesSessionManager{sessionProfileRepo: profileConnectionRepository{profile: profile}}
	for _, source := range []string{"", "none"} {
		req := &entities.RunServerRequest{
			UserID: "user", Scope: entities.ScopeTeam, TeamID: "org/team", AgentType: "pi",
			ResolvedSessionProfileID: "profile", CredentialSource: source,
		}
		require.NoError(t, manager.prepareModelConnections(context.Background(), req))
		require.Empty(t, credentialOwnersForRequest(req))
		if source == "none" {
			require.Nil(t, req.PiConnection)
			continue
		}
		require.NotNil(t, req.PiConnection)
		require.Empty(t, req.PiConnection.APIKey)
		require.Equal(t, "team-pool-fixture", buildPiConfig(req.PiConnection).SettingsJSON["defaultModel"])
	}
}
