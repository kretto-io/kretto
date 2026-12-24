package hub

import "github.com/prometheus/client_golang/prometheus"

type MetricsCollector struct {
	hub *Hub

	parkedEvents *prometheus.Desc
}

// NewMetricsCollector creates the bus state collector
func NewMetricsCollector(hubRef *Hub) *MetricsCollector {
	return &MetricsCollector{
		hub:          hubRef,
		parkedEvents: prometheus.NewDesc("kretto_job_events_parked", "Number of jobs with parked (not yet delivered) job events", nil, nil),
	}
}

// Describe sends the metric descriptors
func (c *MetricsCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.parkedEvents
}

// Register registers the collector with the metrics registry
func (c *MetricsCollector) Register(reg *prometheus.Registry) {
	reg.MustRegister(c)
}

func (c *MetricsCollector) Collect(ch chan<- prometheus.Metric) {
	if c.hub == nil {
		return
	}

	ch <- prometheus.MustNewConstMetric(c.parkedEvents, prometheus.GaugeValue, float64(c.hub.ParkedSnapshot()))
}
