package cmd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/pkg/metrics"
)

func TestRunnerMetricsDuringInventoryFailure(t *testing.T) {
	var episode metrics.Episode
	episode.Inventory(false)
	defer episode.Inventory(true)
	slow := true
	handler := metricsHandler(metrics.NewRunnerStatusCollector(func(ctx context.Context) (map[string]int, error) {
		if slow {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(4 * time.Second):
				t.Error("runner snapshot deadline missing")
				return nil, context.DeadlineExceeded
			}
		}
		return map[string]int{"running": 2}, nil
	}))
	scrape := func() string {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		require.Equal(t, http.StatusOK, rec.Code)
		return rec.Body.String()
	}
	body := scrape()
	require.Contains(t, body, "agentapi_session_manager_runner_snapshot_success 0")
	require.NotContains(t, body, "agentapi_session_manager_runners{")
	require.Regexp(t, `agentapi_resilience_transitions_total\{outcome="degraded",reason="runner_inventory"\} [1-9]`, body)
	require.Contains(t, body, `agentapi_resilience_transitions_total{outcome="timeout",reason="initial_claim_timeout"} 0`)
	slow = false
	body = scrape()
	require.Contains(t, body, "agentapi_session_manager_runner_snapshot_success 1")
	require.Contains(t, body, `agentapi_session_manager_runners{status="running"} 2`)
}
