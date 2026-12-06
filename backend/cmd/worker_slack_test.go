package cmd

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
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

	manager, worker, err := newIntegratedSlackManager(cfg, "default")

	require.NoError(t, err)
	require.NotNil(t, manager)
	require.NotNil(t, worker)
}
