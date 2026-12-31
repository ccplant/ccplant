package metrics

import (
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

var (
	transitions = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "agentapi_resilience_transitions_total", Help: "Observed health transitions and persisted route failures.",
	}, []string{"reason", "outcome"})
	recovery = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "agentapi_resilience_recovery_seconds", Help: "Time from first degraded observation until observed recovery.",
		Buckets: prometheus.ExponentialBuckets(0.25, 2, 15),
	}, []string{"reason"})
	stall = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "agentapi_resilience_stall_seconds", Help: "Time in creating or resuming before a persisted failure.",
		Buckets: prometheus.ExponentialBuckets(1, 2, 14),
	}, []string{"reason"})
)

func RegisterResilience(r prometheus.Registerer) {
	// Expose a baseline for increase() before the first incident.
	for _, reason := range []string{"control_redis", "runner_inventory"} {
		transitions.WithLabelValues(reason, "degraded")
		transitions.WithLabelValues(reason, "recovered")
	}
	transitions.WithLabelValues("initial_claim_timeout", "timeout")
	transitions.WithLabelValues("resume_pod_missing", "error")
	transitions.WithLabelValues("resume_pod_failed", "error")
	r.MustRegister(transitions, recovery, stall)
}

// Episode belongs to one Redis client or one manager heartbeat loop.
// Keep labels internal so callers cannot pass arbitrary errors or IDs.
type Episode struct{ since atomic.Pointer[time.Time] }

func (e *Episode) Redis(healthy bool) bool { return e.observe("control_redis", healthy) }
func (e *Episode) Inventory(ready bool)    { e.observe("runner_inventory", ready) }

func (e *Episode) observe(reason string, healthy bool) bool {
	if healthy {
		start := e.since.Swap(nil)
		if start == nil {
			return false
		}
		recovery.WithLabelValues(reason).Observe(time.Since(*start).Seconds())
		transitions.WithLabelValues(reason, "recovered").Inc()
		return true
	}
	if e.since.Load() != nil {
		return false
	}
	now := time.Now()
	if !e.since.CompareAndSwap(nil, &now) {
		return false
	}
	transitions.WithLabelValues(reason, "degraded").Inc()
	return true
}

func InitialClaimTimeout(elapsed time.Duration) {
	routeFailure("initial_claim_timeout", "timeout", elapsed)
}

func ResumePodFailure(missing bool, elapsed time.Duration) {
	reason := "resume_pod_failed"
	if missing {
		reason = "resume_pod_missing"
	}
	routeFailure(reason, "error", elapsed)
}

func routeFailure(reason, outcome string, elapsed time.Duration) {
	transitions.WithLabelValues(reason, outcome).Inc()
	if elapsed >= 0 {
		stall.WithLabelValues(reason).Observe(elapsed.Seconds())
	}
}
