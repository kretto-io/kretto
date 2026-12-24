package limiter

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/kretto-io/kretto/internal/contracts"
)

// SnapshotSource is the narrow usage snapshot contract
type SnapshotSource interface {
	GetDataLimiter() contracts.LimiterDebug
}

// Collector exposes the limiter usage
type Collector struct {
	source SnapshotSource

	podsUsed *prometheus.Desc
	limit    *prometheus.Desc
}

// NewCollector creates the limiter usage collector
func NewCollector(source SnapshotSource) *Collector {
	return &Collector{
		source:   source,
		podsUsed: prometheus.NewDesc("kretto_limiter_pods_used", "Pods reserved by the limiter per action", []string{"action"}, nil),
		limit:    prometheus.NewDesc("kretto_limiter_limit", "Effective pod limit per action (series absent when the action has no limit)", []string{"action"}, nil),
	}
}

// Describe sends the metric descriptors to the channel
func (c *Collector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.podsUsed
	ch <- c.limit
}

// Register registers the collector with the metrics registry
func (c *Collector) Register(reg *prometheus.Registry) {
	reg.MustRegister(c)
}

// Collect yields the usage snapshot
func (c *Collector) Collect(ch chan<- prometheus.Metric) {
	if c.source == nil {
		return
	}

	snapshot := c.source.GetDataLimiter()

	for _, action := range snapshot.Actions {
		ch <- prometheus.MustNewConstMetric(c.podsUsed, prometheus.GaugeValue, float64(action.PodsUsed), action.Action)

		if action.Limit > 0 {
			ch <- prometheus.MustNewConstMetric(c.limit, prometheus.GaugeValue, float64(action.Limit), action.Action)
		}
	}
}
