package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/controlapi"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/slackbot"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

func TestConfigureWorkerSlackCredential(t *testing.T) {
	cfg := &config.Config{Slack: config.SlackConfig{AppToken: "xapp-test", BotToken: "xoxb-test"}}

	require.NoError(t, configureWorkerSlackCredential(cfg))
	require.Equal(t, workerDefaultSlackSecretName, cfg.Slack.AppTokenSecretName)
	require.Equal(t, workerDefaultSlackSecretName, cfg.KubernetesSession.SlackBotTokenSecretName)
}

func TestConfigureWorkerSlackCredentialRequiresPair(t *testing.T) {
	cfg := &config.Config{Slack: config.SlackConfig{AppToken: "xapp-test"}}

	require.ErrorContains(t, configureWorkerSlackCredential(cfg), "requires both")
}

func TestIntegratedSlackManagerUsesRestrictedAPIAndCredential(t *testing.T) {
	const slackToken = "slack-only-token"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/internal/slack-worker/slackbots", r.URL.Path)
		require.Equal(t, "Bearer "+slackToken, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	}))
	t.Cleanup(server.Close)
	cfg := &config.Config{Worker: config.WorkerConfig{
		ControlAPIURL: server.URL,
		SessionAPIURL: server.URL,
		SlackAPIToken: slackToken,
	}}

	manager, worker, err := newIntegratedSlackManager(context.Background(), cfg, "default")

	require.NoError(t, err)
	require.NotNil(t, manager)
	require.NotNil(t, worker)
}

func TestDeliveryBotTokenUsesDefaultForBotConfiguredWithDefaultCredential(t *testing.T) {
	var credentialRequests atomic.Int32
	client := newWorkerSlackEventClientForTest(t, &slackbot.SlackBotResponse{
		ID: "bot-default", Name: "default", UserID: "owner", Status: entities.SlackBotStatusActive,
	}, func(w http.ResponseWriter, _ *http.Request) {
		credentialRequests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})

	token, err := client.DeliveryBotToken(context.Background(), "bot-default")

	require.NoError(t, err)
	require.Equal(t, "xoxb-default", token)
	require.Zero(t, credentialRequests.Load(), "default credential selection must not request bot-specific credentials")
}

func TestDeliveryBotTokenUsesConfiguredBotCredentialWithoutDefaultFallback(t *testing.T) {
	client := newWorkerSlackEventClientForTest(t, &slackbot.SlackBotResponse{
		ID: "bot-custom", Name: "custom", UserID: "owner", Status: entities.SlackBotStatusActive,
		BotTokenSecretName: "custom-slack", BotTokenSecretKey: "bot-token",
	}, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"app_token":"xapp-custom","bot_token":"xoxb-custom"}`))
	})

	token, err := client.DeliveryBotToken(context.Background(), "bot-custom")

	require.NoError(t, err)
	require.Equal(t, "xoxb-custom", token)
}

func TestDeliveryBotTokenDoesNotHideMissingConfiguredCredential(t *testing.T) {
	client := newWorkerSlackEventClientForTest(t, &slackbot.SlackBotResponse{
		ID: "bot-custom", Name: "custom", UserID: "owner", Status: entities.SlackBotStatusActive,
		BotTokenSecretName: "custom-slack", BotTokenSecretKey: "bot-token",
	}, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	token, err := client.DeliveryBotToken(context.Background(), "bot-custom")

	require.NoError(t, err)
	require.Empty(t, token)
}

func newWorkerSlackEventClientForTest(t *testing.T, bot *slackbot.SlackBotResponse, credentials http.HandlerFunc) *workerSlackEventClient {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/slack-worker/slackbots":
			w.Header().Set("Content-Type", "application/json")
			require.NoError(t, json.NewEncoder(w).Encode([]*slackbot.SlackBotResponse{bot}))
		case "/internal/slack-worker/slackbots/" + bot.ID + "/credentials":
			credentials(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	manager := controlapi.NewSessionManager(server.URL, "slack-token").WithControlPath("/internal/slack-worker")
	return &workerSlackEventClient{repo: controlapi.NewSlackBotRepository(manager), defaultBotToken: "xoxb-default"}
}

func TestWorkerCredentialKeysAndOwners(t *testing.T) {
	c := &workerSlackEventClient{defaultAppToken: "app", defaultBotToken: "bot"}
	for _, key := range []string{"", "other", "control-token"} {
		_, err := c.GetBotToken(context.Background(), workerDefaultSlackSecretName, key)
		require.Error(t, err)
	}
	_, err := c.GetBotToken(context.Background(), "agentapi-worker-control", "bot-token")
	require.Error(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = c.GetBotToken(ctx, workerDefaultSlackSecretName, "bot-token")
	require.ErrorIs(t, err, context.Canceled)
	var reads atomic.Int32
	client := newWorkerSlackEventClientForTest(t, &slackbot.SlackBotResponse{
		ID: "bot", UserID: "creator", Scope: entities.ScopeTeam, TeamID: "team", Status: entities.SlackBotStatusActive,
		Secret: &slackbot.SlackBotSecretRef{SecretID: "ref", BotTokenKey: "bot", AppTokenKey: "app"},
	}, func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		_, _ = w.Write([]byte(`{"app_token":"app","bot_token":"bot"}`))
	})
	for _, owner := range []string{"", "creator", "other"} {
		_, err = client.GetSettingsSecretValue(context.Background(), owner, "ref", "bot")
		require.Error(t, err)
	}
	_, err = client.GetSettingsSecretValue(context.Background(), "team", "ref", "other")
	require.Error(t, err)
	require.Zero(t, reads.Load())
	_, err = client.GetSettingsSecretValue(context.Background(), "team", "ref", "bot")
	require.NoError(t, err)
	require.Equal(t, int32(1), reads.Load())
}
