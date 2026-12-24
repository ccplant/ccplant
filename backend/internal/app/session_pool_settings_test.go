package app

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	sessionrunnercore "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	infrasessionrunner "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/sessionrunner"
	portrepos "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"k8s.io/client-go/kubernetes/fake"
)

type rejectedProfileSettingsManager struct{ portrepos.SessionManager }

func (rejectedProfileSettingsManager) BuildRemoteProvisionSettings(context.Context, string, *entities.RunServerRequest) (*sessionsettings.SessionSettings, error) {
	return nil, errors.New("team membership is required")
}

type capturingPoolSettingsManager struct {
	portrepos.SessionManager
	request *entities.RunServerRequest
}

type poolSettingsRepository struct{ settings *entities.Settings }

func (r *poolSettingsRepository) Save(context.Context, *entities.Settings) error { return nil }
func (r *poolSettingsRepository) FindByName(_ context.Context, name string) (*entities.Settings, error) {
	if r.settings != nil && r.settings.Name() == name {
		return r.settings, nil
	}
	return nil, errors.New("not found")
}
func (r *poolSettingsRepository) Delete(context.Context, string) error               { return nil }
func (r *poolSettingsRepository) Exists(context.Context, string) (bool, error)       { return false, nil }
func (r *poolSettingsRepository) List(context.Context) ([]*entities.Settings, error) { return nil, nil }

func (m *capturingPoolSettingsManager) BuildRemoteProvisionSettings(_ context.Context, _ string, request *entities.RunServerRequest) (*sessionsettings.SessionSettings, error) {
	m.request = request
	return &sessionsettings.SessionSettings{}, nil
}

func TestPoolSessionPreservesDockerRequirement(t *testing.T) {
	store := infrasessionrunner.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	manager := &capturingPoolSettingsManager{}
	server := &Server{sessionManager: manager, sessionRunnerStore: store, sessionRouteRepo: &recordingSessionRouteRepository{}}

	_, err := server.createPoolSession(
		context.Background(),
		testAuthorizedRoute(t, "pool", nil),
		"session",
		entities.StartRequest{Params: &entities.SessionParams{Docker: &entities.DockerParams{Enabled: true}}},
		"user",
		nil,
	)

	require.NoError(t, err)
	require.NotNil(t, manager.request)
	require.NotNil(t, manager.request.Docker)
	require.True(t, manager.request.Docker.Enabled)
	allocation, err := store.GetAllocation(context.Background(), "session")
	require.NoError(t, err)
	require.Equal(t, "true", allocation.Requirements["dind"])
	require.Equal(t, []string{"test-manager"}, allocation.AuthorizedManagerIDs)
}

func TestPoolSessionPreservesProfileRuntimeCustomization(t *testing.T) {
	store := infrasessionrunner.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	manager := &capturingPoolSettingsManager{}
	server := &Server{sessionManager: manager, sessionRunnerStore: store, sessionRouteRepo: &recordingSessionRouteRepository{}}

	_, err := server.createPoolSession(
		context.Background(),
		testAuthorizedRoute(t, "pool", nil),
		"session",
		entities.StartRequest{ProfileCommandWrapper: "exec env WRAPPED=1 {{ .Command }}", ProfileSystemPrompt: "profile instructions"},
		"user",
		nil,
	)

	require.NoError(t, err)
	require.NotNil(t, manager.request)
	require.Equal(t, "exec env WRAPPED=1 {{ .Command }}", manager.request.ProfileCommandWrapper)
	require.Equal(t, "profile instructions", manager.request.ProfileSystemPrompt)
}

func TestPoolSessionPreservesProfileSecretAuthorization(t *testing.T) {
	store := infrasessionrunner.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	manager := &capturingPoolSettingsManager{}
	routes := &recordingSessionRouteRepository{}
	server := &Server{sessionManager: manager, sessionRunnerStore: store, sessionRouteRepo: routes}

	_, err := server.createPoolSession(
		context.Background(),
		testAuthorizedRoute(t, "pool", nil),
		"session",
		entities.StartRequest{ProfileSecretIDs: []string{"secret-a", "secret-b"}, SettingsTeamID: "org/team"},
		"user",
		nil,
	)

	require.NoError(t, err)
	require.NotNil(t, manager.request)
	require.Equal(t, []string{"secret-a", "secret-b"}, manager.request.ProfileSecretIDs)
	require.Equal(t, "org/team", manager.request.SettingsTeamID)
	require.Equal(t, []string{"secret-a", "secret-b"}, routes.route.AuthorizedSecretIDs)
	require.Equal(t, "org/team", routes.route.SettingsName)
}

func TestPoolSessionPreservesWorkspaceAuthorization(t *testing.T) {
	store := infrasessionrunner.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	manager := &capturingPoolSettingsManager{}
	routes := &recordingSessionRouteRepository{}
	server := &Server{sessionManager: manager, sessionRunnerStore: store, sessionRouteRepo: routes}

	_, err := server.createPoolSession(
		context.Background(),
		testAuthorizedRoute(t, "pool", nil),
		"session",
		entities.StartRequest{WorkspaceID: "tpl_owned"},
		"user",
		nil,
	)

	require.NoError(t, err)
	require.NotNil(t, manager.request)
	require.Equal(t, "tpl_owned", manager.request.ContextTemplateID)
	require.Equal(t, "tpl_owned", routes.route.ContextTemplateID)
}

func TestPoolSessionDoesNotIgnoreSettingsAuthorizationError(t *testing.T) {
	// No allocation store: the function must stop before enqueueing anything.
	server := &Server{sessionManager: rejectedProfileSettingsManager{}}
	result, err := server.createPoolSession(context.Background(), testAuthorizedRoute(t, "pool", nil), "session", entities.StartRequest{ResolvedSessionProfileID: "profile"}, "user", nil)
	require.Nil(t, result)
	require.ErrorContains(t, err, "team membership is required")
}

func TestPoolSessionRouteFailureRollsBackPendingAllocationForRetry(t *testing.T) {
	store := infrasessionrunner.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	routes := &recordingSessionRouteRepository{saveErr: errors.New("route persistence unavailable")}
	server := &Server{sessionRunnerStore: store, sessionRouteRepo: routes}

	result, err := server.createPoolSession(context.Background(), testAuthorizedRoute(t, "pool", nil), "session", entities.StartRequest{}, "user", nil)
	require.Nil(t, result)
	require.ErrorContains(t, err, "route persistence unavailable")
	_, err = store.GetAllocation(context.Background(), "session")
	require.ErrorIs(t, err, sessionrunnercore.ErrNotFound)

	routes.saveErr = nil
	result, err = server.createPoolSession(context.Background(), testAuthorizedRoute(t, "pool", nil), "session", entities.StartRequest{}, "user", nil)
	require.NoError(t, err)
	require.NotNil(t, result)
	allocation, err := store.GetAllocation(context.Background(), "session")
	require.NoError(t, err)
	require.Equal(t, int64(1), allocation.Generation)
}

func TestPoolSessionOverlaysScopedAutoSuspendPolicy(t *testing.T) {
	store := infrasessionrunner.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	manager := &capturingPoolSettingsManager{}
	userSettings := entities.NewSettings("user")
	userSettings.SetAutoSuspend(&entities.AutoSuspendSettings{Enabled: true, IdleTimeoutMinutes: 1})
	server := &Server{
		sessionManager: manager, sessionRunnerStore: store, sessionRouteRepo: &recordingSessionRouteRepository{},
		settingsRepo: &poolSettingsRepository{settings: userSettings},
	}

	_, err := server.createPoolSession(context.Background(),
		testAuthorizedRoute(t, "pool", nil),
		"session", entities.StartRequest{Scope: entities.ScopeUser}, "user", nil)
	require.NoError(t, err)
	allocation, err := store.GetAllocation(context.Background(), "session")
	require.NoError(t, err)
	var settings sessionsettings.SessionSettings
	require.NoError(t, json.Unmarshal(allocation.ProvisionSettings, &settings))
	require.NotNil(t, settings.Session.AutoSuspendEnabled)
	require.True(t, *settings.Session.AutoSuspendEnabled)
	require.Equal(t, 1, settings.Session.AutoSuspendMinutes)
}

func TestPoolSessionDoesNotAddDeprecatedPoolTag(t *testing.T) {
	store := infrasessionrunner.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	routes := &recordingSessionRouteRepository{}
	server := &Server{sessionRunnerStore: store, sessionRouteRepo: routes}
	tags := map[string]string{"repository": "owner/repo"}

	result, err := server.createPoolSession(
		context.Background(),
		testAuthorizedRoute(t, "pool", nil),
		"session",
		entities.StartRequest{Tags: tags},
		"user",
		nil,
	)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, tags, routes.route.Tags)
	require.NotContains(t, routes.route.Tags, "allocator.pool")
}

func TestPoolSessionPreservesSlackLaunchParameters(t *testing.T) {
	store := infrasessionrunner.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	manager := &capturingPoolSettingsManager{}
	server := &Server{sessionManager: manager, sessionRunnerStore: store, sessionRouteRepo: &recordingSessionRouteRepository{}}
	slack := &entities.SlackParams{Channel: "channel", ThreadTS: "123.45", BotTokenSecretName: "custom-bot"}
	delay := 5
	_, err := server.createPoolSession(context.Background(),
		testAuthorizedRoute(t, "pool", nil),
		"session", entities.StartRequest{TriggeredUserID: "actor", Params: &entities.SessionParams{Slack: slack, ResumeFrom: "previous", InitialMessageWaitSecond: &delay, CycleMessage: "continue", CycleMaxCount: 3}}, "owner", nil)
	require.NoError(t, err)
	require.Equal(t, slack, manager.request.SlackParams)
	require.Equal(t, "actor", manager.request.TriggeredUserID)
	require.Equal(t, "previous", manager.request.ResumeFrom)
	require.Equal(t, &delay, manager.request.InitialMessageWaitSecond)
	require.Equal(t, "continue", manager.request.CycleMessage)
	require.Equal(t, 3, manager.request.CycleMaxCount)
}

func TestPoolSessionPreservesWebhookPayloadAndResolvesOneshotTTL(t *testing.T) {
	store := infrasessionrunner.NewStore(kvstore.NewKubernetesStore(fake.NewSimpleClientset()), "test")
	routes := &recordingSessionRouteRepository{}
	server := &Server{sessionRunnerStore: store, sessionRouteRepo: routes}
	payload := []byte(`{"action":"opened"}`)
	_, err := server.createPoolSession(context.Background(), testAuthorizedRoute(t, "pool", nil), "session", entities.StartRequest{WebhookPayload: payload, Params: &entities.SessionParams{Oneshot: true, Message: "finish"}}, "owner", nil)
	require.NoError(t, err)
	allocation, err := store.GetAllocation(context.Background(), "session")
	require.NoError(t, err)
	var settings sessionsettings.SessionSettings
	require.NoError(t, json.Unmarshal(allocation.ProvisionSettings, &settings))
	require.Equal(t, string(payload), settings.WebhookPayload)
	require.False(t, settings.Session.Oneshot)
	require.Equal(t, "finish", settings.InitialMessage)
	require.NotNil(t, routes.route)
	require.Equal(t, "1m", routes.route.Tags["session_ttl"])
}
