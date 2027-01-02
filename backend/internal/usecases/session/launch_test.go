package session

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/modelprovider"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

type recordingSessionManager struct {
	req             *entities.RunServerRequest
	existing        []entities.Session
	sendMessageErr  error
	stopAgentErr    error
	sendMessageID   string
	sendMessageBody string
	stopAgentID     string
	calls           []string
	createdID       string
}

func (m *recordingSessionManager) CreateSession(_ context.Context, id string, req *entities.RunServerRequest, _ []byte) (entities.Session, error) {
	m.req = req
	m.createdID = id
	return &launchTestSession{id: id, userID: req.UserID, status: "active"}, nil
}

func (m *recordingSessionManager) GetSession(string) entities.Session { return nil }
func (m *recordingSessionManager) ListSessions(entities.SessionFilter) []entities.Session {
	return m.existing
}
func (m *recordingSessionManager) DeleteSession(string) error { return nil }
func (m *recordingSessionManager) SendMessage(_ context.Context, id string, message string) error {
	m.calls = append(m.calls, "send")
	m.sendMessageID = id
	m.sendMessageBody = message
	return m.sendMessageErr
}
func (m *recordingSessionManager) StopAgent(_ context.Context, id string) error {
	m.calls = append(m.calls, "stop")
	m.stopAgentID = id
	return m.stopAgentErr
}
func (m *recordingSessionManager) GetMessages(context.Context, string) ([]repositories.Message, error) {
	return nil, nil
}
func (m *recordingSessionManager) Shutdown(time.Duration) error { return nil }

type launchTestSession struct {
	id     string
	userID string
	status string
}

func (s *launchTestSession) ID() string                    { return s.id }
func (s *launchTestSession) Addr() string                  { return "" }
func (s *launchTestSession) UserID() string                { return s.userID }
func (s *launchTestSession) Scope() entities.ResourceScope { return entities.ScopeUser }
func (s *launchTestSession) TeamID() string                { return "" }
func (s *launchTestSession) Tags() map[string]string       { return nil }
func (s *launchTestSession) Status() string                { return s.status }
func (s *launchTestSession) StartedAt() time.Time          { return time.Time{} }
func (s *launchTestSession) UpdatedAt() time.Time          { return time.Time{} }
func (s *launchTestSession) LastMessageAt() time.Time      { return time.Time{} }
func (s *launchTestSession) Description() string           { return "" }
func (s *launchTestSession) Cancel()                       {}

type fakeSessionProfileRepo struct {
	profiles []*entities.SessionProfile
}

type fakeLaunchSettingsRepo struct{ settings *entities.Settings }

func (r *fakeLaunchSettingsRepo) Save(context.Context, *entities.Settings) error { return nil }
func (r *fakeLaunchSettingsRepo) FindByName(context.Context, string) (*entities.Settings, error) {
	return r.settings, nil
}
func (r *fakeLaunchSettingsRepo) Delete(context.Context, string) error { return nil }
func (r *fakeLaunchSettingsRepo) Exists(context.Context, string) (bool, error) {
	return r.settings != nil, nil
}
func (r *fakeLaunchSettingsRepo) List(context.Context) ([]*entities.Settings, error) { return nil, nil }

func (r *fakeSessionProfileRepo) Create(context.Context, *entities.SessionProfile, auth.ProfileCreateGrant) error {
	return nil
}
func (r *fakeSessionProfileRepo) Get(_ context.Context, id string) (*entities.SessionProfile, error) {
	for _, p := range r.profiles {
		if p.ID() == id {
			return p, nil
		}
	}
	return nil, entities.ErrSessionProfileNotFound{ID: id}
}
func (r *fakeSessionProfileRepo) List(_ context.Context, filter repositories.SessionProfileFilter) ([]*entities.SessionProfile, error) {
	var result []*entities.SessionProfile
	for _, p := range r.profiles {
		if filter.UserID != "" && p.UserID() != filter.UserID {
			continue
		}
		if filter.Scope != "" && p.Scope() != filter.Scope {
			continue
		}
		if filter.TeamID != "" && p.TeamID() != filter.TeamID {
			continue
		}
		if len(filter.TeamIDs) > 0 && p.Scope() == entities.ScopeTeam {
			matched := false
			for _, teamID := range filter.TeamIDs {
				matched = matched || p.TeamID() == teamID
			}
			if !matched {
				continue
			}
		}
		result = append(result, p)
	}
	return result, nil
}
func (r *fakeSessionProfileRepo) Update(context.Context, *entities.SessionProfile, auth.ProfileWriteGrant) error {
	return nil
}
func (r *fakeSessionProfileRepo) Delete(context.Context, string, auth.ProfileDeleteGrant) error {
	return nil
}

func TestLaunchPropagatesTriggeredUserAndCredentialSource(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	launcher := NewLaunchUseCase(sessionManager)

	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID:            "webhook-owner",
		TriggeredUserID:   "github-actor",
		Scope:             entities.ScopeTeam,
		TeamID:            "org/team-a",
		Teams:             []string{"org/team-a"},
		CredentialSource:  "triggered_user",
		ContextTemplateID: "tpl_owned",
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if got := sessionManager.req.TriggeredUserID; got != "github-actor" {
		t.Fatalf("TriggeredUserID = %q, want github-actor", got)
	}
	if got := sessionManager.req.CredentialSource; got != "triggered_user" {
		t.Fatalf("CredentialSource = %q, want triggered_user", got)
	}
	if got := sessionManager.req.ContextTemplateID; got != "tpl_owned" {
		t.Fatalf("ContextTemplateID = %q, want tpl_owned", got)
	}
	if got := sessionManager.req.UserID; got != "webhook-owner" {
		t.Fatalf("UserID = %q, want webhook-owner", got)
	}
}

func TestLaunchAppliesDefaultProfileDocker(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-1", "default", "user-1")
	profile.SetIsDefault(true)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetParams(&entities.SessionParams{
		Docker:     &entities.DockerParams{Enabled: true},
		SessionTTL: "48h",
	})
	profile.SetConfig(cfg)

	launcher := NewLaunchUseCase(sessionManager).
		WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}})

	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1",
		Scope:  entities.ScopeUser,
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if sessionManager.req == nil {
		t.Fatal("CreateSession was not called")
	}
	if sessionManager.req.Docker == nil || !sessionManager.req.Docker.Enabled {
		t.Fatalf("expected profile Docker.Enabled to be applied, got %#v", sessionManager.req.Docker)
	}
	if sessionManager.req.SessionTTL != "48h" {
		t.Fatalf("expected profile SessionTTL to be applied, got %q", sessionManager.req.SessionTTL)
	}
}

func TestLaunchAppliesProfilePoolAsSessionParam(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-1", "pooled", "user-1")
	profile.SetIsDefault(true)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetPool("native-linux")
	profile.SetConfig(cfg)

	launcher := NewLaunchUseCase(sessionManager).
		WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}})

	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1",
		Scope:  entities.ScopeUser,
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if got := sessionManager.req.Pool; got != "native-linux" {
		t.Fatalf("Pool = %q, want %q", got, "native-linux")
	}
}

func TestLaunchExplicitPoolSelectorOverridesProfilePool(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-1", "pooled", "user-1")
	profile.SetIsDefault(true)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetPool("profile-pool")
	profile.SetConfig(cfg)

	launcher := NewLaunchUseCase(sessionManager).
		WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}})

	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1",
		Scope:  entities.ScopeUser,
		Pool:   "request-pool",
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if got := sessionManager.req.Pool; got != "request-pool" {
		t.Fatalf("Pool = %q, want %q", got, "request-pool")
	}
}

func TestLaunchPropagatesProfileMCPServers(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-1", "mcp", "user-1")
	profile.SetIsDefault(true)
	servers := entities.NewMCPServersSettings()
	github := entities.NewMCPServer("github", "http")
	github.SetURL("https://mcp.example.com/github")
	github.SetHeaders(map[string]string{"Authorization": "Bearer token"})
	servers.SetServer("github", github)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetMCPServers(servers)
	profile.SetConfig(cfg)

	launcher := NewLaunchUseCase(sessionManager).WithSessionProfileRepository(
		&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}},
	)
	if _, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1", Scope: entities.ScopeUser,
	}); err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if sessionManager.req == nil || sessionManager.req.ProfileMCPServers == nil {
		t.Fatal("profile MCP servers were not propagated")
	}
	got := sessionManager.req.ProfileMCPServers.GetServer("github")
	if got == nil || got.URL() != "https://mcp.example.com/github" || got.Headers()["Authorization"] != "Bearer token" {
		t.Fatalf("unexpected MCP server: %#v", got)
	}
}

func TestLaunchPropagatesProfileSkills(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-1", "skills", "user-1")
	profile.SetIsDefault(true)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetSkills([]string{"org/profile-skills"})
	profile.SetConfig(cfg)

	launcher := NewLaunchUseCase(sessionManager).WithSessionProfileRepository(
		&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}},
	)
	if _, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1", Scope: entities.ScopeUser,
	}); err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if got := sessionManager.req.ProfileSkills; len(got) != 1 || got[0] != "org/profile-skills" {
		t.Fatalf("ProfileSkills = %#v", got)
	}
}

func TestLaunchMaterializesPiProfilePackagesAndConnection(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-1", "pi", "user-1")
	profile.SetIsDefault(true)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetPiPackages([]string{"git:github.com/org/pi-harness@v1"})
	cfg.SetPiConnection(&modelprovider.Connection{Mode: "openai_compatible", BaseURL: "https://gateway.example/v1", Model: "custom-model", Authentication: "api_key", APIKey: "secret"})
	profile.SetConfig(cfg)

	launcher := NewLaunchUseCase(sessionManager).WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}})
	if _, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{UserID: "user-1", Scope: entities.ScopeUser, AgentType: "pi"}); err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	env := sessionManager.req.ProfileEnvironment
	if env["CCPLANT_PI_PACKAGES"] != "git:github.com/org/pi-harness@v1" || len(env) != 1 {
		t.Fatalf("unexpected Pi profile environment: %#v", env)
	}
}

func TestLaunchPropagatesProfileSecretReferences(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-1", "secrets", "user-1")
	profile.SetIsDefault(true)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetSecretIDs([]string{"secret-a", "secret-b"})
	cfg.SetSettingsTeamID("org/team-a")
	profile.SetConfig(cfg)

	launcher := NewLaunchUseCase(sessionManager).WithSessionProfileRepository(
		&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}},
	)
	if _, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{UserID: "user-1", Scope: entities.ScopeUser}); err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if got := sessionManager.req.ProfileSecretIDs; len(got) != 2 || got[0] != "secret-a" || got[1] != "secret-b" {
		t.Fatalf("ProfileSecretIDs = %#v", got)
	}
	if got := sessionManager.req.SettingsTeamID; got != "org/team-a" {
		t.Fatalf("SettingsTeamID = %q, want org/team-a", got)
	}
}

func TestLaunchKeepsProfileEnvironmentSeparateFromExplicitEnvironment(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-1", "environment", "user-1")
	profile.SetIsDefault(true)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetEnvironment(map[string]string{"SHARED": "profile", "PROFILE_ONLY": "profile-value"})
	profile.SetConfig(cfg)

	launcher := NewLaunchUseCase(sessionManager).WithSessionProfileRepository(
		&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}},
	)
	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1", Scope: entities.ScopeUser,
		Environment: map[string]string{"SHARED": "request"},
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if got := sessionManager.req.ProfileEnvironment["SHARED"]; got != "profile" {
		t.Fatalf("profile environment SHARED = %q, want profile", got)
	}
	if got := sessionManager.req.Environment["SHARED"]; got != "request" {
		t.Fatalf("explicit environment SHARED = %q, want request", got)
	}
}

func TestLaunchRejectsProfileOutsideLaunchTenant(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-other", "other", "other-user")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetEnvironment(map[string]string{"SECRET": "other-user-value"})
	profile.SetConfig(cfg)

	launcher := NewLaunchUseCase(sessionManager).WithSessionProfileRepository(
		&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}},
	)
	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID:           "user-1",
		Scope:            entities.ScopeUser,
		SessionProfileID: "profile-other",
	})
	if err == nil {
		t.Fatal("expected access denied error")
	}
	if sessionManager.req != nil {
		t.Fatal("profile environment must not leak to another user")
	}
}

func TestLaunchAllowsTeamProfileForPersonalSessionWhenUserBelongsToTeam(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-team", "shared", "owner")
	profile.SetScope(entities.ScopeTeam)
	profile.SetTeamID("acme/platform")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetEnvironment(map[string]string{"SHARED": "team-value"})
	cfg.SetTags(map[string]string{"wif": "analytics"})
	cfg.SetSecretIDs([]string{"team-secret"})
	profile.SetConfig(cfg)

	settings := entities.NewSettings("user-1")
	settings.SetEnabledTeamSessionProfileIDs([]string{"profile-team"})
	launcher := NewLaunchUseCase(sessionManager).
		WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}}).
		WithSettingsRepository(&fakeLaunchSettingsRepo{settings: settings})
	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1", Scope: entities.ScopeUser, Teams: []string{"acme/platform"},
		SessionProfileID: "profile-team",
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if got := sessionManager.req.ProfileEnvironment["SHARED"]; got != "team-value" {
		t.Fatalf("profile environment = %q, want team-value", got)
	}
	if got := sessionManager.req.Tags["wif"]; got != "analytics" {
		t.Fatalf("local launch WIF tag = %q, want analytics", got)
	}
	if got := sessionManager.req.SettingsTeamID; got != "acme/platform" {
		t.Fatalf("SettingsTeamID = %q, want acme/platform", got)
	}
	if got := sessionManager.req.ProfileSecretIDs; len(got) != 1 || got[0] != "team-secret" {
		t.Fatalf("ProfileSecretIDs = %#v, want team Secret snapshot", got)
	}
	if got := sessionManager.req.CredentialSource; got != "team" {
		t.Fatalf("CredentialSource = %q, want legacy team source", got)
	}
}

func TestLaunchUsesPersonalCredentialPreferenceForTeamProfile(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-team", "shared", "owner")
	profile.SetScope(entities.ScopeTeam)
	profile.SetTeamID("acme/platform")
	profile.SetConfig(entities.NewSessionProfileConfig())
	settings := entities.NewSettings("user-1")
	settings.SetEnabledTeamSessionProfileIDs([]string{"profile-team"})
	settings.SetTeamProfileCredentialSources(map[string]string{"profile-team": "session_user"})
	launcher := NewLaunchUseCase(sessionManager).
		WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}}).
		WithSettingsRepository(&fakeLaunchSettingsRepo{settings: settings})

	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1", Scope: entities.ScopeUser, Teams: []string{"acme/platform"}, SessionProfileID: "profile-team",
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if got := sessionManager.req.CredentialSource; got != "session_user" {
		t.Fatalf("CredentialSource = %q, want session_user", got)
	}
	if got := sessionManager.req.SettingsTeamID; got != "acme/platform" {
		t.Fatalf("SettingsTeamID = %q, want profile team", got)
	}
}

func TestLaunchRejectsTeamProfileForPersonalSessionOutsideUserTeams(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-team", "shared", "owner")
	profile.SetScope(entities.ScopeTeam)
	profile.SetTeamID("other/team")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetSecretIDs([]string{"team-secret"})
	profile.SetConfig(cfg)

	launcher := NewLaunchUseCase(sessionManager).WithSessionProfileRepository(
		&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}},
	)
	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1", Scope: entities.ScopeUser, Teams: []string{"acme/platform"},
		SessionProfileID: "profile-team",
	})
	if err == nil {
		t.Fatal("expected access denied error")
	}
	if sessionManager.req != nil {
		t.Fatal("team profile must not be applied outside the user's teams")
	}
}

func TestLaunchRejectsTeamProfileForPersonalSessionWithoutOptIn(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-team", "shared", "owner")
	profile.SetScope(entities.ScopeTeam)
	profile.SetTeamID("acme/platform")
	settings := entities.NewSettings("user-1")
	launcher := NewLaunchUseCase(sessionManager).
		WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}}).
		WithSettingsRepository(&fakeLaunchSettingsRepo{settings: settings})

	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1", Scope: entities.ScopeUser, Teams: []string{"acme/platform"},
		SessionProfileID: "profile-team",
	})
	if err == nil {
		t.Fatal("expected access denied error")
	}
}

func TestLaunchPropagatesProfileFiles(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-1", "files", "user-1")
	profile.SetIsDefault(true)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetProfileFiles([]entities.ProfileFile{{
		Name:        "SSH key",
		Path:        "/home/agentapi/.ssh/id_ed25519",
		Content:     "private-key",
		Permissions: "0600",
	}})
	profile.SetConfig(cfg)

	launcher := NewLaunchUseCase(sessionManager).WithSessionProfileRepository(
		&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}},
	)
	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1", Scope: entities.ScopeUser,
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	want := []sessionsettings.ManagedFile{{
		Path:        "/home/agentapi/.ssh/id_ed25519",
		Content:     "private-key",
		Permissions: "0600",
	}}
	if !reflect.DeepEqual(sessionManager.req.ProfileFiles, want) {
		t.Fatalf("ProfileFiles = %#v, want %#v", sessionManager.req.ProfileFiles, want)
	}
}

func TestLaunchPropagatesProfileRepositories(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-1", "repositories", "user-1")
	profile.SetIsDefault(true)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetProfileRepositories([]entities.ProfileRepository{{
		Repository: "acme/shared", Path: "/home/agentapi/workdir/shared", Branch: "develop",
	}})
	profile.SetConfig(cfg)

	launcher := NewLaunchUseCase(sessionManager).WithSessionProfileRepository(
		&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}},
	)
	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{UserID: "user-1", Scope: entities.ScopeUser})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	want := []sessionsettings.RepositoryConfig{{FullName: "acme/shared", CloneDir: "/home/agentapi/workdir/shared", Branch: "develop"}}
	if !reflect.DeepEqual(sessionManager.req.ProfileRepositories, want) {
		t.Fatalf("ProfileRepositories = %#v, want %#v", sessionManager.req.ProfileRepositories, want)
	}
}

func TestLaunchPropagatesProfileSystemPrompt(t *testing.T) {
	profile := entities.NewSessionProfile("profile-1", "instructions", "user-1")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetSystemPrompt("# Profile instructions")
	profile.SetConfig(cfg)

	sessionManager := &recordingSessionManager{}
	launcher := NewLaunchUseCase(sessionManager).WithSessionProfileRepository(
		&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}},
	)
	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID:           "user-1",
		SessionProfileID: "profile-1",
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if got := sessionManager.req.ProfileSystemPrompt; got != "# Profile instructions" {
		t.Fatalf("ProfileSystemPrompt = %q", got)
	}
}

func TestLaunchResolvesProfileSourceEnvironmentAndMCPServers(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	source := entities.NewSessionProfile("profile-source", "source", "user-1")
	sourceCfg := entities.NewSessionProfileConfig()
	sourceCfg.SetEnvironment(map[string]string{
		"SHARED":      "source",
		"SOURCE_ONLY": "source-value",
	})
	sourceCfg.SetSkills([]string{"org/source-skills", "org/shared"})
	sourceCfg.SetCommandWrapperTemplate("exec env SOURCE=1 {{ .Command }}")
	sourceCfg.SetSystemPrompt("# Base instructions")
	github := entities.NewMCPServer("github", "http")
	github.SetURL("https://source.example/github")
	servers := entities.NewMCPServersSettings()
	servers.SetServer("github", github)
	sourceCfg.SetMCPServers(servers)
	source.SetConfig(sourceCfg)

	profile := entities.NewSessionProfile("profile-main", "main", "user-1")
	profileCfg := entities.NewSessionProfileConfig()
	profileCfg.SetSourceSessionProfileID("profile-source")
	profileCfg.SetEnvironment(map[string]string{
		"SHARED":       "profile",
		"PROFILE_ONLY": "profile-value",
	})
	profileCfg.SetSkills([]string{"org/shared", "org/profile-skills"})
	profileCfg.SetSystemPrompt("# Profile instructions")
	profileCfg.SetSystemPromptMode("append")
	githubOverride := entities.NewMCPServer("github", "http")
	githubOverride.SetURL("https://profile.example/github")
	githubOverride.SetHeaders(map[string]string{"Authorization": "Bearer profile"})
	profileServers := entities.NewMCPServersSettings()
	profileServers.SetServer("github", githubOverride)
	profileCfg.SetMCPServers(profileServers)
	profile.SetConfig(profileCfg)

	launcher := NewLaunchUseCase(sessionManager).WithSessionProfileRepository(
		&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile, source}},
	)
	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID:           "user-1",
		Scope:            entities.ScopeUser,
		SessionProfileID: "profile-main",
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	for key, want := range map[string]string{
		"SHARED":       "profile",
		"SOURCE_ONLY":  "source-value",
		"PROFILE_ONLY": "profile-value",
	} {
		if got := sessionManager.req.ProfileEnvironment[key]; got != want {
			t.Errorf("ProfileEnvironment[%s] = %q, want %q", key, got, want)
		}
	}
	got := sessionManager.req.ProfileMCPServers.GetServer("github")
	if got == nil || got.URL() != "https://profile.example/github" || got.Headers()["Authorization"] != "Bearer profile" {
		t.Fatalf("profile MCP override was not applied: %#v", got)
	}
	wantSkills := []string{"org/source-skills", "org/shared", "org/profile-skills"}
	if !reflect.DeepEqual(sessionManager.req.ProfileSkills, wantSkills) {
		t.Fatalf("ProfileSkills = %#v, want %#v", sessionManager.req.ProfileSkills, wantSkills)
	}
	if sessionManager.req.ProfileCommandWrapper != "exec env SOURCE=1 {{ .Command }}" {
		t.Fatalf("ProfileCommandWrapper = %q", sessionManager.req.ProfileCommandWrapper)
	}
	if got := sessionManager.req.ProfileSystemPrompt; got != "# Base instructions\n\n# Profile instructions" {
		t.Fatalf("ProfileSystemPrompt = %q", got)
	}
}

func TestLaunchPersonalProfileInheritsTeamParentSecretsWithScopeBindings(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	parent := entities.NewSessionProfile("team-parent", "team parent", "owner")
	parent.SetScope(entities.ScopeTeam)
	parent.SetTeamID("acme/platform")
	parentCfg := entities.NewSessionProfileConfig()
	parentCfg.SetSecretIDs([]string{"team-secret"})
	parent.SetConfig(parentCfg)

	child := entities.NewSessionProfile("personal-child", "personal child", "alice")
	childCfg := entities.NewSessionProfileConfig()
	childCfg.SetSourceSessionProfileID(parent.ID())
	childCfg.SetSecretIDs([]string{"personal-secret"})
	childCfg.SecretKeys = map[string][]string{"personal-secret": {"TOKEN", "FILE"}}
	child.SetConfig(childCfg)

	launcher := NewLaunchUseCase(sessionManager).WithSessionProfileRepository(
		&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{child, parent}},
	)
	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "alice", Scope: entities.ScopeUser, Teams: []string{"acme/platform"}, SessionProfileID: child.ID(),
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	want := []entities.ProfileSecretReference{
		{SettingsName: "acme/platform", SecretID: "team-secret"},
		{SettingsName: "alice", SecretID: "personal-secret", Key: "TOKEN"},
		{SettingsName: "alice", SecretID: "personal-secret", Key: "FILE"},
	}
	if !reflect.DeepEqual(sessionManager.req.ProfileSecretReferences, want) {
		t.Fatalf("ProfileSecretReferences = %#v, want %#v", sessionManager.req.ProfileSecretReferences, want)
	}
}

func TestLaunchPersonalProfileRejectsTeamParentWithoutCurrentMembership(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	parent := entities.NewSessionProfile("team-parent", "team parent", "owner")
	parent.SetScope(entities.ScopeTeam)
	parent.SetTeamID("acme/platform")
	child := entities.NewSessionProfile("personal-child", "personal child", "alice")
	childCfg := entities.NewSessionProfileConfig()
	childCfg.SetSourceSessionProfileID(parent.ID())
	child.SetConfig(childCfg)

	launcher := NewLaunchUseCase(sessionManager).WithSessionProfileRepository(
		&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{child, parent}},
	)
	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "alice", Scope: entities.ScopeUser, SessionProfileID: child.ID(),
	})
	var denied entities.ErrSessionProfileAccessDenied
	if !errors.As(err, &denied) {
		t.Fatalf("Launch() error = %v, want access denied", err)
	}
	if sessionManager.req != nil {
		t.Fatal("unauthorized team parent must not launch a session")
	}
}

func TestResolveEffectiveSessionProfileConfigOverridesSourceSystemPromptByDefault(t *testing.T) {
	source := entities.NewSessionProfile("source", "source", "user-1")
	sourceCfg := entities.NewSessionProfileConfig()
	sourceCfg.SetSystemPrompt("base")
	source.SetConfig(sourceCfg)
	profile := entities.NewSessionProfile("profile", "profile", "user-1")
	profileCfg := entities.NewSessionProfileConfig()
	profileCfg.SetSourceSessionProfileID("source")
	profileCfg.SetSystemPrompt("override")
	profile.SetConfig(profileCfg)

	got, err := ResolveEffectiveSessionProfileConfig(context.Background(), &fakeSessionProfileRepo{profiles: []*entities.SessionProfile{source, profile}}, profile, entities.ScopeUser, "user-1", "")
	if err != nil {
		t.Fatalf("ResolveEffectiveSessionProfileConfig() error = %v", err)
	}
	if got.SystemPrompt() != "override" {
		t.Fatalf("SystemPrompt = %q", got.SystemPrompt())
	}
}

func TestLaunchRejectsCyclicProfileSource(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	source := entities.NewSessionProfile("profile-source", "source", "user-1")
	sourceCfg := entities.NewSessionProfileConfig()
	sourceCfg.SetSourceSessionProfileID("profile-main")
	source.SetConfig(sourceCfg)

	profile := entities.NewSessionProfile("profile-main", "main", "user-1")
	profileCfg := entities.NewSessionProfileConfig()
	profileCfg.SetSourceSessionProfileID("profile-source")
	profile.SetConfig(profileCfg)

	launcher := NewLaunchUseCase(sessionManager).WithSessionProfileRepository(
		&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile, source}},
	)
	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID:           "user-1",
		Scope:            entities.ScopeUser,
		SessionProfileID: "profile-main",
	})
	if err == nil {
		t.Fatal("expected cyclic source error")
	}
	if sessionManager.req != nil {
		t.Fatal("cyclic profile source must not launch a session")
	}
}

func TestLaunchAppliesDefaultProfileSandbox(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-1", "default", "user-1")
	profile.SetIsDefault(true)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetParams(&entities.SessionParams{
		Sandbox: &entities.SandboxParams{Enabled: true, CountMode: true},
	})
	profile.SetConfig(cfg)

	launcher := NewLaunchUseCase(sessionManager).
		WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}})

	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1",
		Scope:  entities.ScopeUser,
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if sessionManager.req == nil || sessionManager.req.Sandbox == nil || !sessionManager.req.Sandbox.Enabled || !sessionManager.req.Sandbox.CountMode {
		t.Fatalf("expected profile sandbox params to be applied, got %#v", sessionManager.req)
	}
}

func TestLaunchAppliesCountModeSandboxWhenProfileHasNoPolicy(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-1", "default", "user-1")
	profile.SetIsDefault(true)
	profile.SetConfig(entities.NewSessionProfileConfig())

	launcher := NewLaunchUseCase(sessionManager).
		WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}})

	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1",
		Scope:  entities.ScopeUser,
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if sessionManager.req == nil || sessionManager.req.Sandbox == nil {
		t.Fatalf("expected count mode sandbox params, got %#v", sessionManager.req)
	}
	if !sessionManager.req.Sandbox.Enabled || !sessionManager.req.Sandbox.CountMode || sessionManager.req.Sandbox.PolicyID != "" {
		t.Fatalf("expected count mode sandbox without policy, got %#v", sessionManager.req.Sandbox)
	}
}

func TestLaunchAppliesDefaultProfileSandboxPolicyID(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-1", "default", "user-1")
	profile.SetIsDefault(true)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetSandboxPolicyID("policy-1")
	profile.SetConfig(cfg)

	launcher := NewLaunchUseCase(sessionManager).
		WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}})

	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1",
		Scope:  entities.ScopeUser,
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if sessionManager.req == nil || sessionManager.req.Sandbox == nil {
		t.Fatalf("expected profile sandbox policy params, got %#v", sessionManager.req)
	}
	if !sessionManager.req.Sandbox.Enabled || sessionManager.req.Sandbox.PolicyID != "policy-1" {
		t.Fatalf("expected sandbox policy to enable sandbox, got %#v", sessionManager.req.Sandbox)
	}
}

func TestLaunchAppliesDefaultProfileUnsyncedFilePaths(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-1", "default", "user-1")
	profile.SetIsDefault(true)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetUnsyncedFilePaths([]string{"/home/agentapi/.codex/auth.json"})
	profile.SetConfig(cfg)

	launcher := NewLaunchUseCase(sessionManager).
		WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}})

	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1",
		Scope:  entities.ScopeUser,
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	want := []string{"/home/agentapi/.codex/auth.json"}
	if !reflect.DeepEqual(sessionManager.req.UnsyncedFilePaths, want) {
		t.Fatalf("expected unsynced file paths %#v, got %#v", want, sessionManager.req.UnsyncedFilePaths)
	}
}

func TestLaunchAppliesProfileCredentialSource(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-1", "team profile", "user-1")
	profile.SetOwnership(entities.ScopeTeam, "user-1", "org/team-a")
	profile.SetIsDefault(true)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetParams(&entities.SessionParams{CredentialSource: "session_user"})
	profile.SetConfig(cfg)

	launcher := NewLaunchUseCase(sessionManager).
		WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}})

	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1",
		Scope:  entities.ScopeTeam,
		TeamID: "org/team-a",
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if got := sessionManager.req.CredentialSource; got != "session_user" {
		t.Fatalf("credential source = %q, want session_user", got)
	}
}

func TestLaunchExplicitUnsyncedFilePathsOverrideProfile(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-1", "default", "user-1")
	profile.SetIsDefault(true)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetUnsyncedFilePaths([]string{"/home/agentapi/.codex/auth.json"})
	profile.SetConfig(cfg)

	launcher := NewLaunchUseCase(sessionManager).
		WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}})

	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID:            "user-1",
		Scope:             entities.ScopeUser,
		UnsyncedFilePaths: []string{"/home/agentapi/.claude/.credentials.json"},
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	want := []string{"/home/agentapi/.claude/.credentials.json"}
	if !reflect.DeepEqual(sessionManager.req.UnsyncedFilePaths, want) {
		t.Fatalf("expected explicit unsynced file paths %#v, got %#v", want, sessionManager.req.UnsyncedFilePaths)
	}
}

func TestLaunchExplicitDockerOverridesProfileDocker(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-1", "default", "user-1")
	profile.SetIsDefault(true)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetParams(&entities.SessionParams{
		Docker: &entities.DockerParams{Enabled: true},
	})
	profile.SetConfig(cfg)

	launcher := NewLaunchUseCase(sessionManager).
		WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}})

	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1",
		Scope:  entities.ScopeUser,
		Docker: &entities.DockerParams{Enabled: false},
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if sessionManager.req == nil || sessionManager.req.Docker == nil {
		t.Fatalf("expected explicit Docker params, got %#v", sessionManager.req)
	}
	if sessionManager.req.Docker.Enabled {
		t.Fatalf("expected explicit Docker.Enabled=false to override profile, got %#v", sessionManager.req.Docker)
	}
}

func TestLaunchAppliesDefaultProfileAuthProxy(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-1", "default", "user-1")
	profile.SetIsDefault(true)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetParams(&entities.SessionParams{
		AuthProxy: boolPointer(true),
	})
	profile.SetConfig(cfg)

	launcher := NewLaunchUseCase(sessionManager).
		WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}})

	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1",
		Scope:  entities.ScopeUser,
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if sessionManager.req == nil || sessionManager.req.AuthProxy == nil || !*sessionManager.req.AuthProxy {
		t.Fatalf("expected profile AuthProxy=true to be applied, got %#v", sessionManager.req)
	}
}

func TestLaunchExplicitAuthProxyOverridesProfileAuthProxy(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	profile := entities.NewSessionProfile("profile-1", "default", "user-1")
	profile.SetIsDefault(true)
	cfg := entities.NewSessionProfileConfig()
	cfg.SetParams(&entities.SessionParams{
		AuthProxy: boolPointer(true),
	})
	profile.SetConfig(cfg)

	launcher := NewLaunchUseCase(sessionManager).
		WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}})

	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID:    "user-1",
		Scope:     entities.ScopeUser,
		AuthProxy: boolPointer(false),
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if sessionManager.req == nil || sessionManager.req.AuthProxy == nil || *sessionManager.req.AuthProxy {
		t.Fatalf("expected explicit AuthProxy=false to override profile, got %#v", sessionManager.req)
	}
}

func TestLaunchAppliesProfileSelectedByTags(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	defaultProfile := entities.NewSessionProfile("profile-default", "default", "user-1")
	defaultProfile.SetIsDefault(true)
	defaultCfg := entities.NewSessionProfileConfig()
	defaultCfg.SetParams(&entities.SessionParams{AgentType: "claude"})
	defaultProfile.SetConfig(defaultCfg)

	selectedProfile := entities.NewSessionProfile("profile-selected", "selected", "user-1")
	selectedProfile.SetSelectorTags(map[string]string{"env": "dev"})
	selectedCfg := entities.NewSessionProfileConfig()
	selectedCfg.SetParams(&entities.SessionParams{AgentType: "codex"})
	selectedCfg.SetTags(map[string]string{"profile": "selected", "env": "profile"})
	selectedProfile.SetConfig(selectedCfg)

	launcher := NewLaunchUseCase(sessionManager).
		WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{
			defaultProfile,
			selectedProfile,
		}})

	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1",
		Scope:  entities.ScopeUser,
		Tags:   map[string]string{"env": "dev", "request": "kept"},
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if sessionManager.req.AgentType != "codex" {
		t.Fatalf("expected tag-selected profile agent type, got %q", sessionManager.req.AgentType)
	}
	if sessionManager.req.Tags["env"] != "dev" || sessionManager.req.Tags["profile"] != "selected" || sessionManager.req.Tags["request"] != "kept" {
		t.Fatalf("unexpected merged tags: %#v", sessionManager.req.Tags)
	}
}

func TestLaunchExplicitProfileIDOverridesTagSelector(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	explicitProfile := entities.NewSessionProfile("profile-explicit", "explicit", "user-1")
	explicitCfg := entities.NewSessionProfileConfig()
	explicitCfg.SetParams(&entities.SessionParams{AgentType: "claude"})
	explicitProfile.SetConfig(explicitCfg)

	selectedProfile := entities.NewSessionProfile("profile-selected", "selected", "user-1")
	selectedProfile.SetSelectorTags(map[string]string{"env": "dev"})
	selectedCfg := entities.NewSessionProfileConfig()
	selectedCfg.SetParams(&entities.SessionParams{AgentType: "codex"})
	selectedProfile.SetConfig(selectedCfg)

	launcher := NewLaunchUseCase(sessionManager).
		WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{
			explicitProfile,
			selectedProfile,
		}})

	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID:           "user-1",
		Scope:            entities.ScopeUser,
		Tags:             map[string]string{"env": "dev"},
		SessionProfileID: "profile-explicit",
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if sessionManager.req.AgentType != "claude" {
		t.Fatalf("expected explicit profile agent type, got %q", sessionManager.req.AgentType)
	}
}

func TestLaunchChoosesMostSpecificTagSelectedProfile(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	genericProfile := entities.NewSessionProfile("profile-generic", "generic", "user-1")
	genericProfile.SetSelectorTags(map[string]string{"env": "dev"})
	genericCfg := entities.NewSessionProfileConfig()
	genericCfg.SetParams(&entities.SessionParams{AgentType: "claude"})
	genericProfile.SetConfig(genericCfg)

	specificProfile := entities.NewSessionProfile("profile-specific", "specific", "user-1")
	specificProfile.SetSelectorTags(map[string]string{"env": "dev", "repo": "owner/repo"})
	specificCfg := entities.NewSessionProfileConfig()
	specificCfg.SetParams(&entities.SessionParams{AgentType: "codex"})
	specificProfile.SetConfig(specificCfg)

	launcher := NewLaunchUseCase(sessionManager).
		WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{
			genericProfile,
			specificProfile,
		}})

	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1",
		Scope:  entities.ScopeUser,
		Tags:   map[string]string{"env": "dev", "repo": "owner/repo"},
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if sessionManager.req.AgentType != "codex" {
		t.Fatalf("expected most specific selected profile, got %q", sessionManager.req.AgentType)
	}
}

func TestLaunchSelectsProfileByRepositoryInfo(t *testing.T) {
	sessionManager := &recordingSessionManager{}
	defaultProfile := entities.NewSessionProfile("profile-default", "default", "user-1")
	defaultProfile.SetIsDefault(true)
	defaultCfg := entities.NewSessionProfileConfig()
	defaultCfg.SetParams(&entities.SessionParams{AgentType: "claude"})
	defaultProfile.SetConfig(defaultCfg)

	repositoryProfile := entities.NewSessionProfile("profile-repository", "repository", "user-1")
	repositoryProfile.SetSelectorTags(map[string]string{"repository": "owner/repo"})
	repositoryCfg := entities.NewSessionProfileConfig()
	repositoryCfg.SetParams(&entities.SessionParams{AgentType: "codex"})
	repositoryProfile.SetConfig(repositoryCfg)

	launcher := NewLaunchUseCase(sessionManager).
		WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{
			defaultProfile,
			repositoryProfile,
		}})

	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID: "user-1",
		Scope:  entities.ScopeUser,
		RepoInfo: &entities.RepositoryInfo{
			FullName: "owner/repo",
			CloneDir: "session-1",
		},
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if sessionManager.req.AgentType != "codex" {
		t.Fatalf("expected repository-selected profile agent type, got %q", sessionManager.req.AgentType)
	}
}

func TestLaunchReuseRoutesMessageToExistingSession(t *testing.T) {
	sessionManager := &recordingSessionManager{
		existing: []entities.Session{&launchTestSession{id: "existing-1", userID: "user-1", status: "active"}},
	}
	launcher := NewLaunchUseCase(sessionManager)

	result, err := launcher.Launch(context.Background(), "new-1", LaunchRequest{
		UserID:         "user-1",
		Scope:          entities.ScopeUser,
		InitialMessage: "initial",
		ReuseSession:   true,
		ReuseMatchTags: map[string]string{"webhook_id": "webhook-1"},
		ReuseMessage:   "reuse",
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if !result.SessionReused || result.SessionID != "existing-1" {
		t.Fatalf("expected reused existing session, got %#v", result)
	}
	if sessionManager.req != nil {
		t.Fatal("CreateSession should not be called when reuse succeeds")
	}
	if sessionManager.sendMessageID != "existing-1" || sessionManager.sendMessageBody != "reuse" {
		t.Fatalf("unexpected SendMessage call: id=%q body=%q", sessionManager.sendMessageID, sessionManager.sendMessageBody)
	}
}

func TestLaunchReuseStopsExistingSessionBeforeSendingWhenRequested(t *testing.T) {
	sessionManager := &recordingSessionManager{
		existing: []entities.Session{&launchTestSession{id: "existing-1", userID: "user-1", status: "active"}},
	}
	launcher := NewLaunchUseCase(sessionManager)

	result, err := launcher.Launch(context.Background(), "new-1", LaunchRequest{
		UserID:          "user-1",
		Scope:           entities.ScopeUser,
		InitialMessage:  "initial",
		ReuseSession:    true,
		ReuseMatchTags:  map[string]string{"webhook_id": "webhook-1"},
		ReuseMessage:    "reuse",
		StopBeforeReuse: true,
	})
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if !result.SessionReused || result.SessionID != "existing-1" {
		t.Fatalf("expected reused existing session, got %#v", result)
	}
	if sessionManager.req != nil {
		t.Fatal("CreateSession should not be called when reuse succeeds")
	}
	if sessionManager.stopAgentID != "existing-1" {
		t.Fatalf("unexpected StopAgent id: %q", sessionManager.stopAgentID)
	}
	if sessionManager.sendMessageID != "existing-1" || sessionManager.sendMessageBody != "reuse" {
		t.Fatalf("unexpected SendMessage call: id=%q body=%q", sessionManager.sendMessageID, sessionManager.sendMessageBody)
	}
	if !reflect.DeepEqual(sessionManager.calls, []string{"stop", "send"}) {
		t.Fatalf("unexpected call order: %#v", sessionManager.calls)
	}
}

func TestLaunchReuseReturnsErrorWhenStopBeforeReuseFails(t *testing.T) {
	sessionManager := &recordingSessionManager{
		existing:     []entities.Session{&launchTestSession{id: "existing-1", userID: "user-1", status: "active"}},
		stopAgentErr: errors.New("stop failed"),
	}
	launcher := NewLaunchUseCase(sessionManager)

	_, err := launcher.Launch(context.Background(), "new-1", LaunchRequest{
		UserID:          "user-1",
		Scope:           entities.ScopeUser,
		InitialMessage:  "initial",
		ReuseSession:    true,
		ReuseMatchTags:  map[string]string{"webhook_id": "webhook-1"},
		StopBeforeReuse: true,
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if sessionManager.sendMessageID != "" {
		t.Fatal("SendMessage should not be called when StopAgent fails")
	}
	if sessionManager.req != nil {
		t.Fatal("CreateSession should not be called when StopAgent fails")
	}
}

func TestLaunchReuseReturnsErrorForNonStaleSendFailure(t *testing.T) {
	sessionManager := &recordingSessionManager{
		existing:       []entities.Session{&launchTestSession{id: "existing-1", userID: "user-1", status: "active"}},
		sendMessageErr: errors.New("connection refused"),
	}
	launcher := NewLaunchUseCase(sessionManager)

	_, err := launcher.Launch(context.Background(), "new-1", LaunchRequest{
		UserID:         "user-1",
		Scope:          entities.ScopeUser,
		InitialMessage: "initial",
		ReuseSession:   true,
		ReuseMatchTags: map[string]string{"webhook_id": "webhook-1"},
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if sessionManager.req != nil {
		t.Fatal("CreateSession should not be called for non-stale reuse errors")
	}
}

func boolPointer(v bool) *bool {
	return &v
}

func TestLaunchForwardsSessionProfileIDWhenRepositoryUnavailable(t *testing.T) {
	manager := &recordingSessionManager{}
	launcher := NewLaunchUseCase(manager)

	_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{
		UserID:           "user-1",
		Scope:            entities.ScopeUser,
		SessionProfileID: "profile-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if manager.req == nil {
		t.Fatal("CreateSession was not called")
	}
	if manager.req.ResolvedSessionProfileID != "profile-1" {
		t.Fatalf("profile ID was not forwarded: got %q", manager.req.ResolvedSessionProfileID)
	}
}

func TestLaunchProfileAuthenticationMethods(t *testing.T) {
	for _, override := range []string{"", "auth_json"} {
		t.Run("request_"+override, func(t *testing.T) {
			manager := &recordingSessionManager{}
			profile := entities.NewSessionProfile("profile-1", "default", "user-1")
			profile.SetIsDefault(true)
			cfg := entities.NewSessionProfileConfig()
			cfg.SetParams(&entities.SessionParams{Model: "profile-model", CodexAuthMode: "openai_compatible", ClaudeAuthMode: "bedrock"})
			profile.SetConfig(cfg)
			launcher := NewLaunchUseCase(manager).WithSessionProfileRepository(&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}})
			requestModel := ""
			if override != "" {
				requestModel = "request-model"
			}
			_, err := launcher.Launch(context.Background(), "session-1", LaunchRequest{UserID: "user-1", Scope: entities.ScopeUser, Model: requestModel, CodexAuthMode: override})
			if err != nil {
				t.Fatal(err)
			}
			if manager.req.ResolvedSessionProfileID != "profile-1" {
				t.Fatalf("profile ID was not propagated")
			}
			want := "openai_compatible"
			if override != "" {
				want = override
			}
			if manager.req.CodexAuthMode != want || manager.req.ClaudeAuthMode != "bedrock" {
				t.Fatalf("unexpected auth methods: %q / %q", manager.req.CodexAuthMode, manager.req.ClaudeAuthMode)
			}
			if manager.req.ProfileCodexAuthMode != (override == "") || !manager.req.ProfileClaudeAuthMode {
				t.Fatalf("unexpected profile auth mode provenance: %t / %t", manager.req.ProfileCodexAuthMode, manager.req.ProfileClaudeAuthMode)
			}
			wantModel := "profile-model"
			if requestModel != "" {
				wantModel = requestModel
			}
			if manager.req.Model != wantModel {
				t.Fatalf("unexpected model: %q", manager.req.Model)
			}
		})
	}
}

func TestLaunchSelectsCapabilitiesByMode(t *testing.T) {
	profile := entities.NewSessionProfile("profile-acp", "ACP", "user-1")
	config := entities.NewSessionProfileConfig()
	interactive := []string{"fs.readTextFile"}
	autonomous := []string{}
	config.SetACPCapabilities(entities.ACPCapabilityConfig{Interactive: &interactive, Autonomous: &autonomous})
	profile.SetConfig(config)

	for _, tc := range []struct {
		name       string
		autonomous bool
		want       []string
	}{
		{"interactive", false, interactive},
		{"autonomous", true, autonomous},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager := &recordingSessionManager{}
			launcher := NewLaunchUseCase(manager).WithSessionProfileRepository(
				&fakeSessionProfileRepo{profiles: []*entities.SessionProfile{profile}},
			)
			_, err := launcher.Launch(context.Background(), "session-acp", LaunchRequest{
				UserID: "user-1", SessionProfileID: profile.ID(), AutonomousLaunch: tc.autonomous,
			})
			if err != nil {
				t.Fatal(err)
			}
			selected := manager.req.ProfileACPCapabilities
			if selected == nil || !reflect.DeepEqual(*selected, tc.want) || manager.req.AutonomousLaunch != tc.autonomous {
				t.Fatalf("launch selected %v (autonomous=%v), want %v (autonomous=%v)", selected, manager.req.AutonomousLaunch, tc.want, tc.autonomous)
			}
		})
	}
}

func TestProfileSecretKeysRejectEmptyRestrictions(t *testing.T) {
	profile := entities.NewSessionProfile("profile", "name", "alice")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetSecretIDs([]string{"secret"})
	for _, keys := range [][]string{nil, {}, {""}} {
		cfg.SecretKeys = map[string][]string{"secret": keys}
		profile.SetConfig(cfg)
		if _, err := ResolveEffectiveSessionProfileConfigForTeams(context.Background(), nil, profile, entities.ScopeUser, "alice", "", nil); err == nil {
			t.Fatal("empty key selection must not grant the entire secret")
		}
	}
}
