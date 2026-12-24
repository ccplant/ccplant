package controllers

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/modelprovider"
)

func TestApplySessionProfileDoesNotMaterializePiConnectionAsEnvironment(t *testing.T) {
	profile := entities.NewSessionProfile("profile", "Pi", "user")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetPiConnection(&modelprovider.Connection{
		Mode: "openai_compatible", BaseURL: "https://mock.example/v1", Model: "ani-1", Authentication: "none",
	})
	request := &entities.StartRequest{}

	applySessionProfile(request, profile, cfg, false, false)

	require.Empty(t, request.ProfileEnvironment)
}

func TestApplySessionProfilePreservesSecretCapabilitiesForRunnerPool(t *testing.T) {
	profile := entities.NewSessionProfile("profile", "Profile", "user")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetSecretIDs([]string{"secret-a", "secret-b"})
	cfg.SetSettingsTeamID("org/team")
	request := &entities.StartRequest{}

	applySessionProfile(request, profile, cfg, false, false)

	require.Equal(t, []string{"secret-a", "secret-b"}, request.ProfileSecretIDs)
	require.Equal(t, "org/team", request.SettingsTeamID)
}

func TestApplyTeamSessionProfileUsesProfileTeamForSettingsSecrets(t *testing.T) {
	profile := entities.NewSessionProfile("profile", "Team Profile", "owner")
	profile.SetScope(entities.ScopeTeam)
	profile.SetTeamID("org/team")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetSecretIDs([]string{"team-secret"})
	request := &entities.StartRequest{Scope: entities.ScopeUser}

	applySessionProfile(request, profile, cfg, false, false)

	require.Equal(t, []string{"team-secret"}, request.ProfileSecretIDs)
	require.Equal(t, "org/team", request.SettingsTeamID)
}

func TestProfileAuthMethodsValidationAndMerge(t *testing.T) {
	cfg := entities.NewSessionProfileConfig()
	cfg.SetParams(&entities.SessionParams{CodexAuthMode: "oauth"})
	require.Error(t, validateSessionProfileConfig(cfg))
	cfg.SetParams(&entities.SessionParams{CodexAuthMode: "auth_json", ClaudeAuthMode: "anthropic_compatible"})
	require.NoError(t, validateSessionProfileConfig(cfg))
	cfg.SetParams(&entities.SessionParams{CodexDefaultModels: map[string]string{"auth_json": "gpt-account", "openai_compatible": "gateway-model"}, ClaudeDefaultModels: map[string]string{"oauth": "claude-oauth", "bedrock": "claude-bedrock"}})
	require.NoError(t, validateSessionProfileConfig(cfg))
	cfg.SetParams(&entities.SessionParams{CodexDefaultModels: map[string]string{"oauth": "wrong-agent"}})
	require.Error(t, validateSessionProfileConfig(cfg))
	cfg.SetParams(&entities.SessionParams{ClaudeDefaultModels: map[string]string{"oauth": "invalid\nmodel"}})
	require.Error(t, validateSessionProfileConfig(cfg))
	cfg.SetParams(&entities.SessionParams{Model: "invalid\nmodel"})
	require.Error(t, validateSessionProfileConfig(cfg))
	cfg.SetParams(&entities.SessionParams{Model: "gpt-test"})
	require.NoError(t, validateSessionProfileConfig(cfg))
	cfg.SetParams(&entities.SessionParams{PiDefaultModel: "pi-model"})
	require.NoError(t, validateSessionProfileConfig(cfg))
	cfg.SetParams(&entities.SessionParams{PiDefaultModel: "invalid\nmodel"})
	require.Error(t, validateSessionProfileConfig(cfg))
	cfg.SetParams(&entities.SessionParams{ModelOptions: []string{"gpt-test", "invalid\nmodel"}})
	require.Error(t, validateSessionProfileConfig(cfg))
	cfg.SetParams(&entities.SessionParams{ModelOptions: []string{"sonnet", "opus"}})
	require.NoError(t, validateSessionProfileConfig(cfg))
	cfg.SetParams(&entities.SessionParams{CodexAuthMode: "auth_json", ClaudeAuthMode: "anthropic_compatible", Model: "gpt-test"})
	merged := mergeSessionParams(cfg.Params(), &entities.SessionParams{ClaudeAuthMode: "oauth"})
	require.Equal(t, "auth_json", merged.CodexAuthMode)
	require.Equal(t, "oauth", merged.ClaudeAuthMode)
	require.Equal(t, "anthropic_compatible", cfg.Params().ClaudeAuthMode)
	profile := entities.NewSessionProfile("profile", "Profile", "owner")
	request := &entities.StartRequest{Params: &entities.SessionParams{ClaudeAuthMode: "oauth"}}
	applySessionProfile(request, profile, cfg, false, false)
	require.True(t, request.ProfileCodexAuthMode)
	require.False(t, request.ProfileClaudeAuthMode)
}

func TestMergeSessionParamsRequestPoolOverridesProfilePool(t *testing.T) {
	profile := &entities.SessionParams{Pool: "profile-pool"}
	merged := mergeSessionParams(profile, &entities.SessionParams{Pool: "request-pool"})

	require.Equal(t, "request-pool", merged.Pool)
	require.Equal(t, "profile-pool", profile.Pool)
}

func TestApplySessionProfilePreservesCapabilitiesForRunnerPool(t *testing.T) {
	profile := entities.NewSessionProfile("profile", "Profile", "user")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetParams(&entities.SessionParams{
		Docker: &entities.DockerParams{Enabled: true},
	})
	cfg.SetSandboxPolicyID("policy-1")
	request := &entities.StartRequest{Params: &entities.SessionParams{Pool: "fly-dev"}}

	applySessionProfile(request, profile, cfg, false, false)

	require.NotNil(t, request.Params.Sandbox)
	require.True(t, request.Params.Sandbox.Enabled)
	require.Equal(t, "policy-1", request.Params.Sandbox.PolicyID)
	require.NotNil(t, request.Params.Docker)
	require.True(t, request.Params.Docker.Enabled)
}

func TestApplySessionProfileRemovesImplicitCapabilitiesForNativeAllocator(t *testing.T) {
	profile := entities.NewSessionProfile("profile", "Profile", "user")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetParams(&entities.SessionParams{
		Sandbox: &entities.SandboxParams{Enabled: true},
		Docker:  &entities.DockerParams{Enabled: true},
	})
	request := &entities.StartRequest{
		Tags:   map[string]string{"allocator.os": "linux"},
		Params: &entities.SessionParams{Pool: "native"},
	}

	applySessionProfile(request, profile, cfg, false, false)

	require.Nil(t, request.Params.Sandbox)
	require.Nil(t, request.Params.Docker)
}

func TestMergeSessionParamsPreservesTemplateResumeSource(t *testing.T) {
	profile := &entities.SessionParams{AgentType: "codex-acp"}
	merged := mergeSessionParams(profile, &entities.SessionParams{ResumeFrom: "tpl_context"})

	require.Equal(t, "tpl_context", merged.ResumeFrom)
	require.Empty(t, profile.ResumeFrom)
}

func TestProfileFilesValidation(t *testing.T) {
	cfg := entities.NewSessionProfileConfig()
	cfg.SetProfileFiles([]entities.ProfileFile{{Path: "relative/path"}})
	require.Error(t, validateSessionProfileConfig(cfg))

	cfg.SetProfileFiles([]entities.ProfileFile{
		{Path: "/home/agentapi/.ssh/id_ed25519"},
		{Path: "/home/agentapi/.ssh/id_ed25519"},
	})
	require.Error(t, validateSessionProfileConfig(cfg))

	cfg.SetProfileFiles([]entities.ProfileFile{
		{Path: "/home/agentapi/.ssh/id_ed25519", Permissions: "0600"},
		{Path: "/home/agentapi/.claude/config.json"},
	})
	require.NoError(t, validateSessionProfileConfig(cfg))
}

func TestProfileRepositoriesValidation(t *testing.T) {
	cfg := entities.NewSessionProfileConfig()
	cfg.SetProfileRepositories([]entities.ProfileRepository{{Repository: "invalid", Path: "/home/agentapi/workdir/shared"}})
	require.Error(t, validateSessionProfileConfig(cfg))

	cfg.SetProfileRepositories([]entities.ProfileRepository{{Repository: "acme/shared", Path: "relative"}})
	require.Error(t, validateSessionProfileConfig(cfg))

	cfg.SetProfileRepositories([]entities.ProfileRepository{{Repository: "acme/shared", Path: "/home/agentapi/workdir/repo"}})
	require.Error(t, validateSessionProfileConfig(cfg))

	cfg.SetProfileRepositories([]entities.ProfileRepository{
		{Repository: "acme/shared", Path: "/home/agentapi/workdir/shared"},
		{Repository: "acme/tools", Path: "/home/agentapi/workdir/shared/../shared"},
	})
	require.Error(t, validateSessionProfileConfig(cfg))

	cfg.SetProfileRepositories([]entities.ProfileRepository{{Repository: "acme/shared", Path: "/home/agentapi/workdir/shared", Branch: "develop"}})
	require.NoError(t, validateSessionProfileConfig(cfg))
}

func TestProfileRuntimeCustomizationValidation(t *testing.T) {
	cfg := entities.NewSessionProfileConfig()
	cfg.SetCommandWrapperTemplate("exec env TEST=1 {{ .Command }}")
	require.NoError(t, validateSessionProfileConfig(cfg))

	cfg.SetCommandWrapperTemplate("echo missing-command")
	require.ErrorContains(t, validateSessionProfileConfig(cfg), "exactly one")

}

func TestApplySessionProfilePreservesCommandWrapper(t *testing.T) {
	profile := entities.NewSessionProfile("profile", "Profile", "user")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetCommandWrapperTemplate("exec env WRAPPED=1 {{ .Command }}")
	request := &entities.StartRequest{}

	applySessionProfile(request, profile, cfg, false, false)

	require.Equal(t, "exec env WRAPPED=1 {{ .Command }}", request.ProfileCommandWrapper)
}

func TestMergeSessionParamsModelOptions(t *testing.T) {
	profile := &entities.SessionParams{ModelOptions: []string{"sonnet", "opus"}}
	merged := mergeSessionParams(profile, &entities.SessionParams{})
	require.Equal(t, []string{"sonnet", "opus"}, merged.ModelOptions)

	override := mergeSessionParams(profile, &entities.SessionParams{ModelOptions: []string{"haiku"}})
	require.Equal(t, []string{"haiku"}, override.ModelOptions)
	require.Equal(t, []string{"sonnet", "opus"}, profile.ModelOptions)
}

func TestMergeSessionParamsConnectionID(t *testing.T) {
	profile := &entities.SessionParams{ConnectionID: "profile-connection"}
	require.Equal(t, "profile-connection", mergeSessionParams(profile, &entities.SessionParams{}).ConnectionID)
	require.Equal(t, "request-connection", mergeSessionParams(profile, &entities.SessionParams{ConnectionID: "request-connection"}).ConnectionID)
}

func TestMergeSessionParamsStorages(t *testing.T) {
	profile := &entities.SessionParams{Storages: []entities.StorageAttachment{
		{StorageID: "shared", MountPath: "/home/agentapi/workdir/shared"},
		{StorageID: "cache", MountPath: "/home/agentapi/workdir/cache", ReadOnly: true},
	}}
	override := &entities.SessionParams{Storages: []entities.StorageAttachment{
		{StorageID: "shared", MountPath: "/home/agentapi/project-data", ReadOnly: true},
		{StorageID: "extra", MountPath: "/home/agentapi/workdir/extra"},
	}}

	merged := mergeSessionParams(profile, override)

	require.Equal(t, []entities.StorageAttachment{
		{StorageID: "shared", MountPath: "/home/agentapi/workdir/shared"},
		{StorageID: "cache", MountPath: "/home/agentapi/workdir/cache", ReadOnly: true},
		{StorageID: "shared", MountPath: "/home/agentapi/project-data", ReadOnly: true},
		{StorageID: "extra", MountPath: "/home/agentapi/workdir/extra"},
	}, merged.Storages)
	require.Equal(t, "/home/agentapi/workdir/shared", profile.Storages[0].MountPath)
}

func TestApplySessionProfileAddsStorageAttachments(t *testing.T) {
	profile := entities.NewSessionProfile("profile", "Profile", "user")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetParams(&entities.SessionParams{Storages: []entities.StorageAttachment{{
		StorageID: "shared", MountPath: "/home/agentapi/workdir/shared",
	}}})
	request := &entities.StartRequest{Params: &entities.SessionParams{Storages: []entities.StorageAttachment{{
		StorageID: "shared", MountPath: "/home/agentapi/project-data", ReadOnly: true,
	}}}}

	applySessionProfile(request, profile, cfg, false, false)

	require.Len(t, request.Params.Storages, 2)
}

func TestApplySessionProfileDoesNotAddLegacyCodexSessionState(t *testing.T) {
	profile := entities.NewSessionProfile("profile", "Profile", "user")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetParams(&entities.SessionParams{AgentType: "codex-acp"})
	cfg.SetSessionState(&entities.SessionStateConfig{Enabled: true, StorageID: "state", Components: []string{"agent_state", "workspace"}, Agents: []string{"codex"}})
	request := &entities.StartRequest{}

	applySessionProfile(request, profile, cfg, false, false)

	require.Equal(t, []entities.StorageAttachment{
		{StorageID: "state", StoragePath: "workspace", MountPath: "/home/agentapi/workdir", Managed: true},
	}, request.Params.Storages)
}

func TestApplySessionProfileAddsClaudeSessionState(t *testing.T) {
	profile := entities.NewSessionProfile("profile", "Profile", "user")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetParams(&entities.SessionParams{AgentType: "claude-acp"})
	cfg.SetSessionState(&entities.SessionStateConfig{Enabled: true, StorageID: "state", Components: []string{"agent_state"}, Agents: []string{"claude"}})
	request := &entities.StartRequest{}

	applySessionProfile(request, profile, cfg, false, false)

	require.Equal(t, []entities.StorageAttachment{
		{StorageID: "state", StoragePath: "session-state/claude", MountPath: "/home/agentapi/.claude", Managed: true},
	}, request.Params.Storages)
}

func TestValidateSessionStateConfig(t *testing.T) {
	cfg := entities.NewSessionProfileConfig()
	cfg.SetParams(&entities.SessionParams{AgentType: "codex-acp"})
	cfg.SetSessionState(&entities.SessionStateConfig{Enabled: true, StorageID: "state", Components: []string{"agent_state"}, Agents: []string{"codex"}})
	require.ErrorContains(t, validateSessionProfileConfig(cfg), "not supported for codex")

	cfg.SetSessionState(&entities.SessionStateConfig{Enabled: true, StorageID: "state", Components: []string{"agent_state"}, Agents: []string{"claude"}})
	require.ErrorContains(t, validateSessionProfileConfig(cfg), "codex must be selected")

	cfg.SetParams(&entities.SessionParams{AgentType: "claude-acp"})
	require.NoError(t, validateSessionProfileConfig(cfg))

	cfg.SetSessionState(&entities.SessionStateConfig{Enabled: true, StorageID: "state", Components: []string{"workspace"}})
	require.NoError(t, validateSessionProfileConfig(cfg))
}

func TestProfileConnectionSecretLifecycle(t *testing.T) {
	raw := []byte(`{"mode":"openai_compatible","base_url":"https://profile.example/v1","authentication":"api_key","api_key":"profile-secret"}`)
	connection, err := mergeProfileConnection(nil, raw, "codex")
	require.NoError(t, err)
	require.Empty(t, connection.Model)
	require.Equal(t, "profile-secret", connection.APIKey)
	updated, err := mergeProfileConnection(connection, []byte(`{"mode":"openai_compatible","base_url":"https://updated.example/v1","authentication":"api_key","model":"profile-model"}`), "codex")
	require.NoError(t, err)
	require.Equal(t, "profile-secret", updated.APIKey)
	require.Equal(t, "https://profile.example/v1", connection.BaseURL)
	kept, err := mergeProfileConnection(updated, nil, "codex")
	require.NoError(t, err)
	require.Equal(t, updated, kept)
	cleared, err := mergeProfileConnection(updated, []byte(`null`), "codex")
	require.NoError(t, err)
	require.Nil(t, cleared)
	_, err = mergeProfileConnection(nil, []byte(`{"mode":"openai_compatible","base_url":"https://profile.example/v1","authentication":"api_key"}`), "codex")
	require.Error(t, err)
	_, err = mergeProfileConnection(nil, []byte(`{"mode":"oauth"}`), "claude")
	require.Error(t, err)

	cfg := entities.NewSessionProfileConfig()
	cfg.SetCodexConnection(connection)
	profile := entities.NewSessionProfile("profile", "Profile", "user")
	profile.SetConfig(cfg)
	response := (&SessionProfileController{}).toResponse(profile)
	encoded, err := json.Marshal(response)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "profile-secret")
	require.Contains(t, string(encoded), `"has_api_key":true`)
	require.NotContains(t, string(encoded), `"api_key":`)
}

func TestProfileConnectionEndpointAndWebSearch(t *testing.T) {
	c, err := mergeProfileConnection(nil, []byte(`{"mode":"openai_compatible","base_url":"https://gateway.example","endpoint_path":"/api/generate","authentication":"none","web_search_enabled":false}`), "codex")
	require.NoError(t, err)
	require.Equal(t, "/api/generate", c.EndpointPath)
	require.NotNil(t, c.WebSearchEnabled)
	require.False(t, *c.WebSearchEnabled)
	kept, err := mergeProfileConnection(c, []byte(`{"mode":"openai_compatible"}`), "codex")
	require.NoError(t, err)
	require.Equal(t, c, kept)
	cleared, err := mergeProfileConnection(c, []byte(`{"mode":"openai_compatible","endpoint_path":"","web_search_enabled":null}`), "codex")
	require.NoError(t, err)
	require.Empty(t, cleared.EndpointPath)
	require.Nil(t, cleared.WebSearchEnabled)
	require.False(t, *c.WebSearchEnabled)
	for _, path := range []string{"relative", "//other.example/path", "/../secret", "/api?key=secret", "/api#fragment", "/api/%2e%2e/path", "/api//path"} {
		raw, err := json.Marshal(map[string]interface{}{"mode": "openai_compatible", "endpoint_path": path})
		require.NoError(t, err)
		_, err = mergeProfileConnection(c, raw, "codex")
		require.Error(t, err, path)
	}
}

func TestProfileTeamSettingsAccess(t *testing.T) {
	user := entities.NewUser("user", entities.UserTypeGitHub, "user")
	user.SetGitHubInfo(entities.NewGitHubUserInfo(1, "user", "", "", "", "", ""), []entities.GitHubTeamMembership{{Organization: "org", TeamSlug: "team"}})
	p := entities.NewSessionProfile("profile", "Profile", "user")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetSettingsTeamID("org/team")
	require.NoError(t, validateProfileSettingsTeam(user, p, cfg))
	cfg.SetSettingsTeamID("org/other")
	require.Error(t, validateProfileSettingsTeam(user, p, cfg))
	p.SetScope(entities.ScopeTeam)
	p.SetTeamID("org/other")
	cfg.SetSettingsTeamID("org/team")
	require.Error(t, validateProfileSettingsTeam(user, p, cfg))
}

func TestValidateProfileAuthorizedTeamsRequiresCanonicalReadableTeams(t *testing.T) {
	e := echo.New()
	ctx := e.NewContext(httptest.NewRequest("POST", "/session-profiles", nil), httptest.NewRecorder())
	ctx.Set("authz_context", &auth.AuthorizationContext{TeamScope: auth.TeamScopeAuth{
		Teams: []string{"org/team"},
		TeamPermissions: map[string]auth.TeamPermissions{
			"org/team": {TeamID: "org/team", CanRead: true},
		},
	}})
	profile := entities.NewSessionProfile("profile", "Profile", "user")
	cfg := entities.NewSessionProfileConfig()

	cfg.SetAuthorizedTeamIDs([]string{"org/team"})
	require.NoError(t, validateProfileAuthorizedTeams(ctx, profile, cfg))

	for _, teamID := range []string{"org/other", " org/team", "org/team ", "org/team,org/other", ""} {
		cfg.SetAuthorizedTeamIDs([]string{teamID})
		require.Error(t, validateProfileAuthorizedTeams(ctx, profile, cfg), teamID)
	}

	cfg.SetAuthorizedTeamIDs([]string{"org/team", "org/team"})
	require.Error(t, validateProfileAuthorizedTeams(ctx, profile, cfg))
	profile.SetScope(entities.ScopeTeam)
	cfg.SetAuthorizedTeamIDs([]string{"org/team"})
	require.Error(t, validateProfileAuthorizedTeams(ctx, profile, cfg))
}

func TestValidateSessionProfileConfigPolicyYAML(t *testing.T) {
	cfg := entities.NewSessionProfileConfig()
	cfg.SetPolicyYAML("version: v1\nresources:\n  sessions:\n    read: true\n")
	require.NoError(t, validateSessionProfileConfig(cfg))

	cfg.SetPolicyYAML("version: v1\nresources:\n  sessions:\n    execute: true\n")
	require.ErrorContains(t, validateSessionProfileConfig(cfg), "invalid policy.yaml")
}
