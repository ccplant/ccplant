package heartbeat

import "github.com/prometheus/client_golang/prometheus"

var (
	LastAccepted = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "agentapi_session_manager_heartbeat_last_accepted_timestamp_seconds", Help: "Last authenticated manager heartbeat persisted by this replica."}, []string{"manager_id"})
	LastFullSync = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "agentapi_session_manager_last_full_sync_timestamp_seconds", Help: "Last complete manager inventory reconciled by this replica."}, []string{"manager_id"})
)
