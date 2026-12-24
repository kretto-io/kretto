package controller

import (
	"context"

	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/client"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/log"
)

const actionExecutionDeliveryCollectorComponentName string = "ae_delivery_metrics_collector"

// ActionExecutionDeliveryCollector exposes a snapshot of the webhook delivery states per execution record
type ActionExecutionDeliveryCollector struct {
	ctx    context.Context
	client client.Client
	lister *ActionExecutionsLister
	logger log.Logger

	deliveryState *prometheus.Desc
}

// NewActionExecutionDeliveryCollector creates the delivery state collector
func NewActionExecutionDeliveryCollector(ctx context.Context, c client.Client, lister *ActionExecutionsLister, logger log.Logger) *ActionExecutionDeliveryCollector {
	if ctx == nil {
		ctx = context.Background()
	}

	return &ActionExecutionDeliveryCollector{
		ctx:           ctx,
		client:        c,
		lister:        lister,
		logger:        logger.WithComponent(actionExecutionDeliveryCollectorComponentName),
		deliveryState: prometheus.NewDesc("kretto_webhook_delivery_state", "Number of action executions by webhook delivery state", []string{"state"}, nil),
	}
}

// Register registers the collector with the metrics registry
func (c *ActionExecutionDeliveryCollector) Register(registry *prometheus.Registry) {
	registry.MustRegister(c)
}

// Describe sends the metric descriptors
func (c *ActionExecutionDeliveryCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.deliveryState
}

// Collect counts records by the delivery state
func (c *ActionExecutionDeliveryCollector) Collect(ch chan<- prometheus.Metric) {
	list, err := c.lister.List(c.ctx, c.client, conf.Config.Kubernetes.Namespace)
	if err != nil {
		c.logger.ErrorwCtx(c.ctx, "", "Failed to list action executions for delivery metrics", "error", err)

		return
	}

	counts := map[actionv1.DeliveryState]int{}
	for i := range list {
		delivery := list[i].Status.Delivery
		if delivery == nil {
			continue
		}

		counts[delivery.State]++
	}

	for _, state := range []actionv1.DeliveryState{
		actionv1.DeliveryStatePending, actionv1.DeliveryStateRetrying, actionv1.DeliveryStateDelivered, actionv1.DeliveryStateFailed,
	} {
		ch <- prometheus.MustNewConstMetric(c.deliveryState, prometheus.GaugeValue, float64(counts[state]), string(state))
	}
}
