package actionexecution

import (
	"context"

	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/client"

	conf "github.com/kretto-io/kretto/config"
	kubecontroller "github.com/kretto-io/kretto/kubernetes/controller"
	"github.com/kretto-io/kretto/log"
)

const executionsCollectorComponentName = "ae_executions_collector"

// ExecutionsCollector exposes the stored ActionExecution count per Action on scrape
type ExecutionsCollector struct {
	ctx    context.Context
	client client.Client
	lister *kubecontroller.ActionExecutionsLister
	logger log.Logger

	executions *prometheus.Desc
}

// NewExecutionsCollector creates the per-Action execution count collector
func NewExecutionsCollector(ctx context.Context, c client.Client, lister *kubecontroller.ActionExecutionsLister, logger log.Logger) *ExecutionsCollector {
	if ctx == nil {
		ctx = context.Background()
	}

	return &ExecutionsCollector{
		ctx:        ctx,
		client:     c,
		lister:     lister,
		logger:     logger.WithComponent(executionsCollectorComponentName),
		executions: prometheus.NewDesc("kretto_actionexecutions", "Number of stored action executions by action", []string{"action"}, nil),
	}
}

// Describe sends the metric descriptors
func (c *ExecutionsCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.executions
}

// Register registers the collector with the metrics registry
func (c *ExecutionsCollector) Register(registry *prometheus.Registry) {
	registry.MustRegister(c)
}

// Collect counts records per Action from the shared snapshot
func (c *ExecutionsCollector) Collect(ch chan<- prometheus.Metric) {
	items, err := c.lister.List(c.ctx, c.client, conf.Config.Kubernetes.Namespace)
	if err != nil {
		c.logger.ErrorwCtx(c.ctx, "", "Failed to list action executions for metrics", "error", err)

		return
	}

	counts := make(map[string]int, len(items))
	for i := range items {
		counts[items[i].Spec.ParentRef.Name]++
	}

	for action, count := range counts {
		ch <- prometheus.MustNewConstMetric(c.executions, prometheus.GaugeValue, float64(count), action)
	}
}
