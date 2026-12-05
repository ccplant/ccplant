package slackbot

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

func TestRequiredWorkersOnlyIncludesActiveBots(t *testing.T) {
	manager := &SlackSocketManager{defaultAppToken: "xapp", defaultBotToken: "xoxb"}
	active := entities.NewSlackBot("active", "active", "owner")
	active.SetBotTokenSecretName("active-secret")
	active.SetUpdatedAt(time.Unix(10, 0))
	paused := entities.NewSlackBot("paused", "paused", "owner")
	paused.SetBotTokenSecretName("paused-secret")
	paused.SetStatus(entities.SlackBotStatusPaused)
	paused.SetUpdatedAt(time.Unix(20, 0))
	defaultPaused := entities.NewSlackBot("default-paused", "default-paused", "owner")
	defaultPaused.SetStatus(entities.SlackBotStatusPaused)

	required := manager.requiredWorkers([]*entities.SlackBot{active, paused, defaultPaused})

	require.Equal(t, map[string]time.Time{"active": time.Unix(10, 0)}, required)
}

func TestDefaultWorkerReceivesManagedWorkspaceReporter(t *testing.T) {
	reporter := &managedWorkspaceReporterStub{}
	manager := NewSlackSocketManager(nil, "test", newMockSlackBotRepository(), nil, nil, SlackSocketManagerConfig{
		DefaultAppToken: "xapp", DefaultBotToken: "xoxb", ManagedWorkspaceReporter: reporter,
	})

	worker := manager.newWorker(defaultBotKey)
	require.NotNil(t, worker)
	require.Same(t, reporter, worker.workspaceReporter)
}

func TestRequiredWorkersCoalescesSharedCredentialGeneration(t *testing.T) {
	manager := &SlackSocketManager{}
	older := entities.NewSlackBot("older", "older", "owner")
	older.SetSettingsSecret("shared", "bot-token", "app-token")
	older.SetUpdatedAt(time.Unix(10, 0))
	newer := entities.NewSlackBot("newer", "newer", "owner")
	newer.SetSettingsSecret("shared", "bot-token", "app-token")
	newer.SetUpdatedAt(time.Unix(20, 0))

	required := manager.requiredWorkers([]*entities.SlackBot{newer, older})

	require.Equal(t, map[string]time.Time{settingsSecretBotKeyPrefix + "user-owner-shared": time.Unix(20, 0)}, required)
}

func TestRequiredWorkersSeparatesSettingsSecretsByOwner(t *testing.T) {
	manager := &SlackSocketManager{}
	first := entities.NewSlackBot("first", "first", "owner-a")
	first.SetSettingsSecret("shared", "bot-token", "app-token")
	second := entities.NewSlackBot("second", "second", "owner-b")
	second.SetSettingsSecret("shared", "bot-token", "app-token")

	required := manager.requiredWorkers([]*entities.SlackBot{first, second})

	require.Contains(t, required, settingsSecretBotKeyPrefix+"user-owner-a-shared")
	require.Contains(t, required, settingsSecretBotKeyPrefix+"user-owner-b-shared")
	require.Len(t, required, 2)
}

func TestStopFencesFutureReconcile(t *testing.T) {
	repo := newMockSlackBotRepository()
	manager := NewSlackSocketManager(nil, "test", repo, nil, nil, SlackSocketManagerConfig{})

	manager.Stop()
	manager.reconcile(context.Background())

	require.Zero(t, repo.listAllCalls)
	require.Empty(t, manager.running)
}
