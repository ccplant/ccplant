package app

import (
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/pkg/metrics"
)

func TestControlRedisMetrics(t *testing.T) {
	registry := prometheus.NewRegistry()
	metrics.RegisterResilience(registry)
	snapshot := func() (float64, float64, float64) {
		families, err := registry.Gather()
		require.NoError(t, err)
		var failures, successes, seconds float64
		for _, family := range families {
			for _, sample := range family.Metric {
				labels := map[string]string{}
				for _, label := range sample.Label {
					labels[label.GetName()] = label.GetValue()
				}
				if labels["reason"] != "control_redis" {
					continue
				}
				switch family.GetName() {
				case "agentapi_resilience_transitions_total":
					require.Len(t, labels, 2)
					switch labels["outcome"] {
					case "degraded":
						failures = sample.Counter.GetValue()
					case "recovered":
						successes = sample.Counter.GetValue()
					default:
						t.Fatal("unexpected outcome")
					}
				case "agentapi_resilience_recovery_seconds":
					require.Len(t, labels, 1)
					seconds = sample.Histogram.GetSampleSum()
				}
			}
		}
		return failures, successes, seconds
	}
	f, s, d := snapshot()
	h := controlRedisHealth{path: "transient-path"}
	start := time.Now()
	h.observe(errors.New("private error"))
	time.Sleep(5 * time.Millisecond)
	h.observe(errors.New("another private error"))
	h.observe(redis.Nil)
	h.observe(nil)
	elapsed := time.Since(start)
	failures, successes, seconds := snapshot()
	require.Equal(t, f+1, failures)
	require.Equal(t, s+1, successes)
	require.GreaterOrEqual(t, seconds-d, 0.005)
	require.LessOrEqual(t, seconds-d, elapsed.Seconds())
}
