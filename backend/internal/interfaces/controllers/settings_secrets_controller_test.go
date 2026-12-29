package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

func TestListSecretsDecodesTeamNameSlash(t *testing.T) {
	repo := newMockSettingsRepository()
	require.NoError(t, repo.Save(context.Background(), entities.NewSettings("ccplant/developers")))

	user := createTestUser("member", false)
	user.SetGitHubInfo(&entities.GitHubUserInfo{}, []entities.GitHubTeamMembership{{
		Organization: "ccplant",
		TeamSlug:     "developers",
	}})

	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/settings/ccplant%2Fdevelopers/secrets", nil)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetParamNames("name")
	ctx.SetParamValues("ccplant\x01developers")
	authenticateSecretRequest(t, ctx, user)

	require.NoError(t, NewSettingsController(repo, nil).ListSecrets(ctx))
	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `{"secrets":[]}`, rec.Body.String())
}

func TestValidateSecretSettingFileProjectionUsesSessionFilePathRules(t *testing.T) {
	values := map[string]string{"credential": "secret"}

	for _, test := range []struct {
		path string
		want string
	}{
		{path: ".config/service/credential", want: "/home/agentapi/.config/service/credential"},
		{path: "/home/agentapi/.config/service/credential", want: "/home/agentapi/.config/service/credential"},
		{path: "/tmp/service-credential", want: "/tmp/service-credential"},
		{path: "/opt/service/credential", want: "/opt/service/credential"},
	} {
		t.Run(test.path, func(t *testing.T) {
			projections := []entities.SecretProjection{{
				Key: "credential", Type: "file", Path: test.path, Permissions: "0600",
			}}
			require.NoError(t, validateSecretSetting(values, projections))
			require.Equal(t, test.want, projections[0].Path)
		})
	}

	for _, path := range []string{"", "/", "../credential", "config/../credential", "/tmp/../credential"} {
		t.Run("invalid "+path, func(t *testing.T) {
			require.ErrorContains(t, validateSecretSetting(values, []entities.SecretProjection{{
				Key: "credential", Type: "file", Path: path, Permissions: "0600",
			}}), "invalid secret file path")
		})
	}
}

func TestCreateSecretNormalizesRelativeFilePath(t *testing.T) {
	repo := newMockSettingsRepository()
	user := createTestUser("alice", false)
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/settings/alice/secrets", strings.NewReader(`{
		"name":"service credential",
		"values":{"credential":"secret-value"},
		"projections":[{"key":"credential","type":"file","path":".config/service/credential","permissions":"0600"}]
	}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetParamNames("name")
	ctx.SetParamValues("alice")
	authenticateSecretRequest(t, ctx, user)

	require.NoError(t, NewSettingsController(repo, nil).CreateSecret(ctx))
	require.Equal(t, http.StatusCreated, rec.Code)
	var response secretSettingResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.Equal(t, "service credential", response.Name)
	require.Equal(t, []string{"credential"}, response.Keys)
	require.Equal(t, []entities.SecretProjection{{
		Key: "credential", Type: "file", Path: "/home/agentapi/.config/service/credential", Permissions: "0600",
	}}, response.Projections)
	require.NotContains(t, rec.Body.String(), "secret-value")
}

func TestPatchSecretValuesAddsReplacesAndDeletesWithoutDisclosure(t *testing.T) {
	repo := newMockSettingsRepository()
	settings := entities.NewSettings("alice")
	settings.SetSecretSettings([]entities.SecretSetting{{
		ID:      "sec_test",
		Name:    "service credential",
		Values:  map[string]string{"keep": "unchanged-secret", "replace": "old-secret", "remove": "deleted-secret"},
		Version: 3,
		Projections: []entities.SecretProjection{
			{Key: "keep", Type: "env", EnvName: "KEEP_SECRET"},
			{Key: "remove", Type: "file", Path: "/tmp/remove", Permissions: "0600"},
		},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}})
	require.NoError(t, repo.Save(context.Background(), settings))

	e := echo.New()
	req := httptest.NewRequest(http.MethodPatch, "/settings/alice/secrets/sec_test/values", strings.NewReader(`{
		"values":{"replace":"new-secret","added":"added-secret","remove":null},
		"base_version":3
	}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetParamNames("name", "secretId")
	ctx.SetParamValues("alice", "sec_test")
	authenticateSecretRequest(t, ctx, createTestUser("alice", false))

	require.NoError(t, NewSettingsController(repo, nil).PatchSecretValues(ctx))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	for _, secretValue := range []string{"unchanged-secret", "old-secret", "deleted-secret", "new-secret", "added-secret"} {
		require.NotContains(t, rec.Body.String(), secretValue)
	}

	var response secretSettingResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.Equal(t, []string{"added", "keep", "replace"}, response.Keys)
	require.Equal(t, int64(4), response.Version)
	require.Equal(t, []entities.SecretProjection{{Key: "keep", Type: "env", EnvName: "KEEP_SECRET"}}, response.Projections)

	stored, err := repo.FindByName(context.Background(), "alice")
	require.NoError(t, err)
	storedSecrets := stored.SecretSettings()
	require.Equal(t, map[string]string{"keep": "unchanged-secret", "replace": "new-secret", "added": "added-secret"}, storedSecrets[0].Values)
}

func TestPatchSecretValuesRejectsDeletingLastValue(t *testing.T) {
	repo := newMockSettingsRepository()
	settings := entities.NewSettings("alice")
	settings.SetSecretSettings([]entities.SecretSetting{{
		ID: "sec_test", Name: "only credential", Values: map[string]string{"only": "secret-value"}, Version: 1,
	}})
	require.NoError(t, repo.Save(context.Background(), settings))

	e := echo.New()
	req := httptest.NewRequest(http.MethodPatch, "/settings/alice/secrets/sec_test/values", strings.NewReader(`{"values":{"only":null},"base_version":1}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetParamNames("name", "secretId")
	ctx.SetParamValues("alice", "sec_test")
	authenticateSecretRequest(t, ctx, createTestUser("alice", false))

	err := NewSettingsController(repo, nil).PatchSecretValues(ctx)
	var httpErr *echo.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusBadRequest, httpErr.Code)
	require.Equal(t, map[string]string{"only": "secret-value"}, settings.SecretSettings()[0].Values)
}

func TestProfileEditDropsPreviouslyDeletedSecret(t *testing.T) {
	request := echo.New().NewContext(httptest.NewRequest(http.MethodPut, "/", nil), httptest.NewRecorder())
	authenticateSecretRequest(t, request, createTestUser("alice", false))
	ctx := request.Request().Context()
	repo := newMockSettingsRepository()
	settings := entities.NewSettings("alice")
	settings.SetSecretSettings([]entities.SecretSetting{{ID: "retained"}})
	require.NoError(t, repo.Save(ctx, settings))
	controller := NewSessionProfileController(nil, repo)
	profile := entities.NewSessionProfile("profile", "test", "alice")

	previous := entities.NewSessionProfileConfig()
	previous.SetSecretIDs([]string{"deleted", "retained"})
	previous.SetCompatibleAPISecretID("deleted")
	previous.SetSlackPosting(&entities.SlackPostingPolicy{SecretID: "deleted", AllowedChannelIDs: []string{"C123"}})
	config := previous

	require.NoError(t, controller.validateProfileSecretReferences(ctx, profile, &config, &previous))
	require.Equal(t, []string{"retained"}, config.SecretIDs())
	require.Empty(t, config.EffectiveCompatibleAPISecretIDs())
	require.Nil(t, config.SlackPosting())

	require.NoError(t, repo.Delete(ctx, settings.Name()))
	config = previous
	require.NoError(t, controller.validateProfileSecretReferences(ctx, profile, &config, &previous))
	require.Empty(t, config.SecretIDs())
	require.Empty(t, config.EffectiveCompatibleAPISecretIDs())
	require.Nil(t, config.SlackPosting())

	config.SetSecretIDs([]string{"unknown"})
	require.Error(t, controller.validateProfileSecretReferences(ctx, profile, &config, &previous))
}

func authenticateSecretRequest(t *testing.T, ctx echo.Context, user *entities.User) {
	t.Helper()
	ctx.Request().Header.Set("X-API-Key", "fixture")
	service := &MockAuthService{validateAPIKey: func(context.Context, string) (*entities.User, error) { return user, nil }}
	require.NoError(t, auth.AuthMiddleware(&config.Config{}, service)(func(echo.Context) error { return nil })(ctx))
}

func (m *mockSettingsRepository) CommitSettingsSecret(ctx context.Context, owner string, next entities.SecretSetting, mutation auth.SettingsSecretMutation) error {
	settings := m.settings[owner]
	if settings == nil {
		settings = entities.NewSettings(owner)
	}
	if !mutation.Apply(ctx, settings, next) {
		return echo.ErrConflict
	}
	return m.Save(ctx, settings)
}

func (m *mockSettingsRepository) CompleteSecretDetach(ctx context.Context, owner, id string, grant auth.ProfileSecretDetachGrant) error {
	if !grant.Matches(ctx, owner, id) {
		return echo.ErrForbidden
	}
	m.settings[owner].SetPendingSecretDetaches(nil)
	return nil
}

type secretDeleteStore struct {
	*mockSettingsRepository
	conflict bool
	attempts int
}

func (s *secretDeleteStore) CommitSettingsSecret(ctx context.Context, owner string, next entities.SecretSetting, mutation auth.SettingsSecretMutation) error {
	if s.conflict {
		return repositories.ErrSettingsSecretConflict
	}
	return s.mockSettingsRepository.CommitSettingsSecret(ctx, owner, next, mutation)
}

func (s *secretDeleteStore) DetachSettingsSecret(ctx context.Context, owner, id string, grant auth.ProfileSecretDetachGrant) error {
	if !grant.Matches(ctx, owner, id) {
		return echo.ErrForbidden
	}
	s.attempts++
	if s.attempts == 1 {
		return echo.ErrInternalServerError
	}
	return nil
}

func TestSettingsSecretDeleteConflictAndRetry(t *testing.T) {
	store := &secretDeleteStore{mockSettingsRepository: newMockSettingsRepository(), conflict: true}
	settings := entities.NewSettings("alice")
	settings.SetSecretSettings([]entities.SecretSetting{{ID: "secret", Version: 1}})
	require.NoError(t, store.Save(context.Background(), settings))
	ctrl := NewSettingsController(store, nil)
	ctrl.SetSessionProfileSecretDetacher(store)
	remove := func() error {
		ctx := echo.New().NewContext(httptest.NewRequest(http.MethodDelete, "/", nil), httptest.NewRecorder())
		ctx.SetParamNames("name", "secretId")
		ctx.SetParamValues("alice", "secret")
		authenticateSecretRequest(t, ctx, createTestUser("alice", false))
		return ctrl.DeleteSecret(ctx)
	}
	var httpErr *echo.HTTPError
	require.ErrorAs(t, remove(), &httpErr)
	require.Equal(t, http.StatusConflict, httpErr.Code)
	require.Zero(t, store.attempts)
	require.Len(t, settings.SecretSettings(), 1)
	store.conflict = false
	require.Error(t, remove())
	require.Empty(t, settings.SecretSettings())
	require.Equal(t, []string{"secret"}, settings.PendingSecretDetaches())
	require.NoError(t, remove())
	require.Empty(t, settings.PendingSecretDetaches())
	require.Equal(t, 2, store.attempts)
}

func (m *mockSettingsRepository) ListSettingsSecretMetadata(ctx context.Context, owner string, grant auth.SettingsSecretListGrant) ([]entities.SecretSetting, error) {
	if !grant.Matches(ctx, owner) {
		return nil, echo.ErrForbidden
	}
	return m.settings[owner].SecretSettings(), nil
}

type profileMigrationStore struct {
	*mockSettingsRepository
	fail bool
}

func (s *profileMigrationStore) AppendSettingsSecrets(ctx context.Context, owner string, items []entities.SecretSetting, grants []auth.SettingsSecretGrant) error {
	if s.fail {
		return echo.ErrConflict
	}
	settings := s.settings[owner]
	all := settings.SecretSettings()
	for i, item := range items {
		if !grants[i].Matches(ctx, owner, item.ID, entities.PermissionSettingsSecretCreate) {
			return echo.ErrForbidden
		}
		if findSecretSetting(all, item.ID) < 0 {
			all = append(all, item)
		}
	}
	settings.SetSecretSettings(all)
	return nil
}

func TestProfileSecretMigrationRetry(t *testing.T) {
	request := echo.New().NewContext(httptest.NewRequest("PUT", "/", nil), httptest.NewRecorder())
	authenticateSecretRequest(t, request, createTestUser("alice", false))
	ctx := request.Request().Context()
	stored := entities.NewSettings("alice")
	repo := &profileMigrationStore{mockSettingsRepository: &mockSettingsRepository{settings: map[string]*entities.Settings{"alice": stored}}, fail: true}
	controller := NewSessionProfileController(nil, repo)
	profile := entities.NewSessionProfile("legacy", "Legacy", "alice")
	original := entities.NewSessionProfileConfig()
	original.SetEnvironment(map[string]string{"TOKEN": "fixture-private"})
	original.SetProfileFiles([]entities.ProfileFile{{Path: "/home/agentapi/key", Content: "fixture-file", Permissions: "0600"}})
	servers := entities.NewMCPServersSettings()
	m := entities.NewMCPServer("server", "http")
	m.SetURL("https://example.com")
	m.SetHeaders(map[string]string{"Authorization": "fixture-header"})
	servers.SetServer("server", m)
	original.SetMCPServers(servers)
	profile.SetConfig(original)
	next := original
	require.Error(t, controller.bindProfileInputs(ctx, profile, &next, nil, 2))
	require.Empty(t, stored.SecretSettings())
	require.Equal(t, "fixture-private", original.Environment()["TOKEN"])
	repo.fail = false
	for range 2 {
		next = original
		require.NoError(t, controller.bindProfileInputs(ctx, profile, &next, nil, 2))
		require.Len(t, stored.SecretSettings(), 3)
		require.Len(t, next.SecretBindings, 3)
	}
	profile.SetConfig(next)
	body, err := json.Marshal(controller.toResponse(profile))
	require.NoError(t, err)
	require.NotContains(t, string(body), "fixture-")
	require.Contains(t, string(body), "secret_bindings")
	require.Empty(t, next.SecretIDs())
	next.SetSettingsTeamID("org/other")
	require.Error(t, controller.bindProfileInputs(ctx, profile, &next, nil, 3))
}
