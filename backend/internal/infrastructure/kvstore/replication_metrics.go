package kvstore

import "github.com/prometheus/client_golang/prometheus"

var (
	replicationDepth = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "ccplant_kv_replication_queue_length",
		Help: "Unique pending replication keys, including active attempts and retries.",
	})
	replicationLag = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "ccplant_kv_replication_lag_seconds",
		Help:    "Time from first enqueue to successful reconciliation of a pending key.",
		Buckets: []float64{0.01, 0.1, 0.5, 1, 2, 5, 10, 20, 30, 60, 120, 300},
	})
	replicationFailures = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "ccplant_kv_replication_failures_total",
		Help: "Failed background replication attempts.",
	})
	replicationDropped = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "ccplant_kv_replication_dropped_total",
		Help: "Replication work dropped due to queue capacity or shutdown.",
	}, []string{"reason"})
)

// RegisterReplicationMetrics exposes the process-wide worker metrics.
func RegisterReplicationMetrics(registry prometheus.Registerer) {
	for _, reason := range []string{"full", "shutdown", "closed"} {
		replicationDropped.WithLabelValues(reason)
	}
	registry.MustRegister(replicationDepth, replicationLag, replicationFailures, replicationDropped)
}
