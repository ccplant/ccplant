package controllers

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"k8s.io/client-go/kubernetes/fake"
)

func TestMigrateProfileInputs(t *testing.T) {
	client := fake.NewSimpleClientset()
	profiles := repositories.NewKubernetesSessionProfileRepository(client, "default")
	settings := repositories.NewKubernetesSettingsRepository(client, "default")
	controller := NewSessionProfileController(profiles, settings)
	request := func(user *entities.User, query string) (echo.Context, *httptest.ResponseRecorder) {
		rec := httptest.NewRecorder()
		ec := echo.New().NewContext(httptest.NewRequest("POST", "/"+query, nil), rec)
		ec.SetParamNames("id")
		ec.SetParamValues("legacy")
		authenticateSecretRequest(t, ec, user)
		return ec, rec
	}
	alice := createTestUser("alice", false)
	ec, _ := request(alice, "")
	ctx := ec.Request().Context()
	p := entities.NewSessionProfile("legacy", "Legacy", "alice")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetEnvironment(map[string]string{"TOKEN": "fixture-env", "EMPTY": ""})
	cfg.SetSessionState(&entities.SessionStateConfig{Enabled: true, StorageID: "storage", Components: []string{"agent_state"}, Agents: []string{"codex"}})
	servers := entities.NewMCPServersSettings()
	m := entities.NewMCPServer("server", "http")
	m.SetURL("https://example.com")
	m.SetHeaders(map[string]string{"Authorization": "fixture-header"})
	m.SetEnv(map[string]string{"TOKEN": "fixture-mcp"})
	servers.SetServer("server", m)
	cfg.SetMCPServers(servers)
	p.SetConfig(cfg)
	require.Error(t, validateSessionProfileConfig(cfg))
	grant, ok := auth.AuthorizeProfileCreate(ctx, p)
	require.True(t, ok)
	require.NoError(t, profiles.Create(ctx, p, grant))
	client.ClearActions()

	denied, _ := request(createTestUser("bob", false), "?apply=true")
	require.ErrorIs(t, controller.MigrateInputs(denied), echo.ErrForbidden)
	for _, permission := range []entities.Permission{entities.PermissionSettingsSecretUse, entities.PermissionSettingsSecretCreate} {
		limited := createTestUser("alice", false)
		limited.MarkNamedAPIToken()
		limited.SetPermissions([]entities.Permission{entities.PermissionProfileRead, entities.PermissionProfileUpdate, permission})
		denied, _ = request(limited, "?apply=true")
		require.ErrorIs(t, controller.MigrateInputs(denied), echo.ErrForbidden)
	}

	for _, step := range []struct {
		query, body string
		version     int
	}{
		{"", `{"inputs":3,"applied":false}`, 1},
		{"?apply=true", `{"inputs":3,"applied":true}`, 2},
		{"?apply=true", `{"inputs":0,"applied":false}`, 2},
	} {
		ec, rec := request(alice, step.query)
		require.NoError(t, controller.MigrateInputs(ec))
		require.JSONEq(t, step.body, rec.Body.String())
		current, err := profiles.Get(ctx, p.ID())
		require.NoError(t, err)
		require.Equal(t, step.version, current.Version())
		got := current.Config()
		require.Equal(t, cfg.Environment(), got.Environment())
		require.Equal(t, cfg.SessionState(), got.SessionState())
		require.Equal(t, m.Headers(), got.MCPServers().GetServer("server").Headers())
		require.Equal(t, m.Env(), got.MCPServers().GetServer("server").Env())
		if step.version == 1 {
			require.Empty(t, got.SecretBindings)
			for _, action := range client.Actions() {
				require.Contains(t, []string{"get", "list"}, action.GetVerb())
			}
		} else {
			require.Len(t, got.SecretBindings, 3)
		}
	}
	old, err := profiles.GetVersion(ctx, p.ID(), 1)
	require.NoError(t, err)
	require.Empty(t, old.Config().SecretBindings)
}

func TestProfileEnvironmentRemovalAfterSecretMigration(t *testing.T) {
	client := fake.NewSimpleClientset()
	profiles := repositories.NewKubernetesSessionProfileRepository(client, "default")
	controller := NewSessionProfileController(profiles, repositories.NewKubernetesSettingsRepository(client, "default"))
	request := func(body any) echo.Context {
		data, err := json.Marshal(body)
		require.NoError(t, err)
		req := httptest.NewRequest("PUT", "/?apply=true", bytes.NewReader(data))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		ec := echo.New().NewContext(req, httptest.NewRecorder())
		ec.SetParamNames("id")
		ec.SetParamValues("pi")
		authenticateSecretRequest(t, ec, createTestUser("alice", false))
		return ec
	}
	ec := request(nil)
	ctx := ec.Request().Context()
	p := entities.NewSessionProfile("pi", "Pi", "alice")
	cfg := entities.NewSessionProfileConfig()
	cfg.SetEnvironment(map[string]string{"PI_MODEL": "fixture", "KEEP": "keep"})
	p.SetConfig(cfg)
	grant, ok := auth.AuthorizeProfileCreate(ctx, p)
	require.True(t, ok)
	require.NoError(t, profiles.Create(ctx, p, grant))
	require.NoError(t, controller.MigrateInputs(ec))

	current, err := profiles.Get(ctx, p.ID())
	require.NoError(t, err)
	cfg = current.Config()
	require.Len(t, cfg.SecretBindings, 2)
	require.Equal(t, cfg.SecretBindings[0].SecretID, cfg.SecretBindings[1].SecretID)
	for _, binding := range cfg.SecretBindings {
		require.Equal(t, binding.Name, binding.Key)
	}
	require.Equal(t, map[string]string{"PI_MODEL": "fixture", "KEEP": "keep"}, cfg.Environment())
	for _, key := range []string{"PI_MODEL", "KEEP"} {
		update := request(map[string]any{"config": map[string]any{
			"remove_environment_keys": []string{key},
			"secret_bindings":         cfg.SecretBindings,
		}})
		require.NoError(t, controller.UpdateSessionProfile(update))
		current, err = profiles.Get(ctx, p.ID())
		require.NoError(t, err)
		cfg = current.Config()
		require.NotContains(t, cfg.Environment(), key)
		if key == "PI_MODEL" {
			require.Equal(t, "keep", cfg.Environment()["KEEP"])
		}
	}
	require.Empty(t, cfg.SecretBindings)
}

func TestConsolidateProfileEnvSecrets(t *testing.T) {
	client := fake.NewSimpleClientset()
	profiles := repositories.NewKubernetesSessionProfileRepository(client, "default")
	settings := repositories.NewKubernetesSettingsRepository(client, "default")
	controller := NewSessionProfileController(profiles, settings)
	request := func(query string) (echo.Context, *httptest.ResponseRecorder) {
		rec := httptest.NewRecorder()
		ec := echo.New().NewContext(httptest.NewRequest("POST", "/"+query, nil), rec)
		ec.SetParamNames("id")
		ec.SetParamValues("legacy")
		authenticateSecretRequest(t, ec, createTestUser("alice", false))
		return ec, rec
	}
	ec, _ := request("")
	ctx := ec.Request().Context()
	p := entities.NewSessionProfile("legacy", "Legacy", "alice")
	cfg := entities.NewSessionProfileConfig()
	env := map[string]string{"A": "first", "B": "second", "MANUAL": "manual"}
	for name, value := range env {
		id := profileInputSecretID(`"alice"/"legacy"/1/"env"/""/"` + name + `"`)
		if name == "MANUAL" {
			id = "sec_manual"
		}
		grant, ok := auth.AuthorizeSettingsSecret(ctx, "alice", id, entities.PermissionSettingsSecretCreate)
		require.True(t, ok)
		require.NoError(t, settings.AppendSettingsSecrets(ctx, "alice", []entities.SecretSetting{{ID: id, Name: name, Values: map[string]string{"value": value}, Version: 1}}, []auth.SettingsSecretGrant{grant}))
		cfg.SecretBindings = append(cfg.SecretBindings, entities.SecretBinding{SecretTarget: entities.SecretTarget{Kind: "env", Name: name}, SecretKeyRef: entities.SecretKeyRef{SecretID: id, Key: "value"}})
	}
	p.SetConfig(cfg)
	grant, ok := auth.AuthorizeProfileCreate(ctx, p)
	require.True(t, ok)
	require.NoError(t, profiles.Create(ctx, p, grant))
	for _, step := range []struct {
		query, body string
		version     int
	}{
		{"", `{"inputs":2,"applied":false}`, 1},
		{"?apply=true", `{"inputs":2,"applied":true}`, 2},
		{"?apply=true", `{"inputs":0,"applied":false}`, 2},
	} {
		ec, rec := request(step.query)
		require.NoError(t, controller.MigrateInputs(ec))
		require.JSONEq(t, step.body, rec.Body.String())
		current, err := profiles.Get(ctx, p.ID())
		require.NoError(t, err)
		require.Equal(t, step.version, current.Version())
		got := current.Config()
		require.Equal(t, env, got.Environment())
		require.Len(t, got.SecretBindings, 3)
		if step.version == 2 {
			for _, b := range got.SecretBindings {
				if b.Name == "MANUAL" {
					require.Equal(t, "sec_manual", b.SecretID)
					continue
				}
				require.Equal(t, b.Name, b.Key)
				require.Equal(t, profileInputSecretID(`"alice"/"legacy"/2/env`), b.SecretID)
			}
		}
	}
	old, err := profiles.GetVersion(ctx, p.ID(), 1)
	require.NoError(t, err)
	prior := old.Config()
	require.Equal(t, env, prior.Environment())
	require.ElementsMatch(t, cfg.SecretBindings, prior.SecretBindings)
}
