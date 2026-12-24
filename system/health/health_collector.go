package health

import (
	"strings"

	"github.com/prometheus/client_golang/prometheus"
)

// workerComponentPrefix: the kretto_workers_status metric describes workers only
// (worker_queue, worker_delayed_queue, worker_deadletter_queue, worker_manager)
const workerComponentPrefix = "worker_"

type HealthCollector struct {
	manager *Manager

	workerStatus *prometheus.Desc
}

func NewHealthCollector(manager *Manager) *HealthCollector {
	return &HealthCollector{
		manager: manager,
		workerStatus: prometheus.NewDesc(
			"kretto_workers_status",
			"Current status of workers by worker type (healthy, paused, unhealthy, starting)",
			[]string{"worker_type", "status"}, nil,
		),
	}
}

func (c *HealthCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.workerStatus
}

func (c *HealthCollector) Register(reg *prometheus.Registry) {
	reg.MustRegister(c)
}

func (c *HealthCollector) Collect(ch chan<- prometheus.Metric) {
	if c.manager == nil {
		return
	}

	for name, status := range c.manager.GetAllStatuses() {
		if !strings.HasPrefix(name, workerComponentPrefix) {
			continue
		}

		ch <- prometheus.MustNewConstMetric(c.workerStatus, prometheus.GaugeValue, 1, name, status)
	}
}
