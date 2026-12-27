package runtimeconfig

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

func TestWorkerSettingsCannotChangeServiceIdentity(t *testing.T) {
	cfg := config.Config{Worker: config.WorkerConfig{ControlAPIToken: "control", SlackAPIToken: "slack", ExecutionTokenSigningKey: "signing"}}
	before := cfg.Worker
	cfg.ScheduleWorker.Namespace = "trusted"
	values := map[string]any{"control_api_token": "other", "slack_api_token": "other", "execution_token_signing_key": "other", "control_api_url": "other", "schedule": map[string]any{"namespace": "other", "enabled": true}, "stock": map[string]any{"target_count": 3}}
	require.NoError(t, applySections(&cfg, map[string]any{"worker": values, "workers": values}))
	require.True(t, cfg.ScheduleWorker.Enabled)
	require.Equal(t, 3, cfg.StockInventoryWorker.TargetCount)
	require.Equal(t, "trusted", cfg.ScheduleWorker.Namespace)
	require.True(t, before == cfg.Worker)
}
