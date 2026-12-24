package action

import (
	"context"

	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/client"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/log"
)

const actionMetricsCollectorComponentName = "action_metrics_collector"

// MetricsCollector exposes a snapshot of Actions by the enabled flag
type MetricsCollector struct {
	ctx    context.Context
	client client.Reader
	logger log.Logger

	actions *prometheus.Desc
}

// NewMetricsCollector creates the Actions metrics collector
func NewMetricsCollector(ctx context.Context, cacheClient client.Reader, logger log.Logger) *MetricsCollector {
	if ctx == nil {
		ctx = context.Background()
	}

	return &MetricsCollector{
		ctx:    ctx,
		client: cacheClient,
		logger: logger.WithComponent(actionMetricsCollectorComponentName),
		actions: prometheus.NewDesc(
			"kretto_actions",
			"Number of Action objects by enabled flag",
			[]string{"enabled"}, nil,
		),
	}
}

// Register registers the collector with the metrics registry
func (c *MetricsCollector) Register(reg *prometheus.Registry) {
	reg.MustRegister(c)
}

// Describe sends the metric descriptors
func (c *MetricsCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.actions
}

// Collect counts Actions by the enabled flag on scrape
func (c *MetricsCollector) Collect(ch chan<- prometheus.Metric) {
	c.collectActions(ch)
}

// collectActions counts Actions by the enabled flag from the manager cache
func (c *MetricsCollector) collectActions(ch chan<- prometheus.Metric) {
	if c.client == nil {
		return
	}

	list := &actionv1.ActionList{}
	if err := c.client.List(c.ctx, list, client.InNamespace(conf.Config.Kubernetes.Namespace)); err != nil {
		c.logger.ErrorwCtx(c.ctx, "", "Failed to list actions for metrics", "error", err)

		return
	}

	enabled := 0
	for i := range list.Items {
		if action := &list.Items[i]; action.Spec.Params != nil && action.Spec.Params.Enabled {
			enabled++
		}
	}

	ch <- prometheus.MustNewConstMetric(c.actions, prometheus.GaugeValue, float64(enabled), "true")
	ch <- prometheus.MustNewConstMetric(c.actions, prometheus.GaugeValue, float64(len(list.Items)-enabled), "false")
}
