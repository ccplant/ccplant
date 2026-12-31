package metrics

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// StatusCounter returns the current number of resources grouped by status.
type StatusCounter func(context.Context) (map[string]int, error)

// StatusCollector exports a snapshot returned by a StatusCounter as a gauge.
type StatusCollector struct {
	desc          *prometheus.Desc
	count         StatusCounter
	knownStatuses []string
}

func NewStatusCollector(name, help string, knownStatuses []string, count StatusCounter) *StatusCollector {
	return &StatusCollector{
		desc:          prometheus.NewDesc(name, help, []string{"status"}, nil),
		count:         count,
		knownStatuses: append([]string(nil), knownStatuses...),
	}
}

func (c *StatusCollector) Describe(ch chan<- *prometheus.Desc) { ch <- c.desc }

func (c *StatusCollector) Collect(ch chan<- prometheus.Metric) {
	counts, err := c.count(context.Background())
	if err != nil {
		ch <- prometheus.NewInvalidMetric(c.desc, err)
		return
	}
	c.emit(ch, counts)
}

func (c *StatusCollector) emit(ch chan<- prometheus.Metric, counts map[string]int) {
	if counts == nil {
		counts = make(map[string]int)
	}
	for _, status := range c.knownStatuses {
		if _, ok := counts[status]; !ok {
			counts[status] = 0
		}
	}
	for status, count := range counts {
		ch <- prometheus.MustNewConstMetric(c.desc, prometheus.GaugeValue, float64(count), status)
	}
}

type runnerStatusCollector struct {
	*StatusCollector
	success *prometheus.Desc
}

// NewRunnerStatusCollector keeps local heartbeat metrics available when Kubernetes is unavailable.
func NewRunnerStatusCollector(count StatusCounter) prometheus.Collector {
	return &runnerStatusCollector{
		StatusCollector: NewStatusCollector("agentapi_session_manager_runners", "Current number of session-manager runners by status.", []string{"idle", "running", "offline"}, count),
		success:         prometheus.NewDesc("agentapi_session_manager_runner_snapshot_success", "Whether this scrape obtained runner counts from Kubernetes.", nil, nil),
	}
}

func (c *runnerStatusCollector) Describe(ch chan<- *prometheus.Desc) {
	c.StatusCollector.Describe(ch)
	ch <- c.success
}

func (c *runnerStatusCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	counts, err := c.count(ctx)
	if err != nil || ctx.Err() != nil {
		ch <- prometheus.MustNewConstMetric(c.success, prometheus.GaugeValue, 0)
		return
	}
	ch <- prometheus.MustNewConstMetric(c.success, prometheus.GaugeValue, 1)
	c.emit(ch, counts)
}
