package dispatcher

import (
	"context"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/kretto-io/kretto/hub"
	actioncontroller "github.com/kretto-io/kretto/internal/controller/action"
	"github.com/kretto-io/kretto/internal/controller/actionexecution"
	webhookcontroller "github.com/kretto-io/kretto/internal/controller/webhook"
	"github.com/kretto-io/kretto/kubernetes/controller"
	"github.com/kretto-io/kretto/limiter"
	"github.com/kretto-io/kretto/log"
	redisclient "github.com/kretto-io/kretto/redis"
	"github.com/kretto-io/kretto/system/certificates"
	"github.com/kretto-io/kretto/system/health"
)

// MetricsCollectors combines every metrics collector
type MetricsCollectors struct {
	JobDuration *controller.JobDurationCollector
	Workload    *controller.WorkloadMetricsCollector
	Actions     *actioncontroller.MetricsCollector
	Health      *health.HealthCollector
	Queue       *redisclient.QueueCollector
	Limiter     *limiter.Collector
	Webhook     *webhookcontroller.WebhookHandlerCollector
	CronJob     *controller.CronJobMetricsCollector
	Certificate *certificates.CertificateCollector
	Delivery    *controller.ActionExecutionDeliveryCollector
	JobEvents   *hub.MetricsCollector
	Executions  *actionexecution.ExecutionsCollector
}

// RegisterAll registers every collector with the metrics registry
func (mc *MetricsCollectors) RegisterAll(registry *prometheus.Registry) {
	mc.JobDuration.Register(registry)
	mc.Workload.Register(registry)
	mc.Actions.Register(registry)
	mc.Health.Register(registry)
	mc.Queue.Register(registry)
	mc.Limiter.Register(registry)
	mc.Webhook.Register(registry)
	mc.CronJob.Register(registry)
	mc.Certificate.Register(registry)
	mc.Delivery.Register(registry)
	mc.JobEvents.Register(registry)
	mc.Executions.Register(registry)
}

// InitializeMetricsCollectors creates and registers every metrics collector
func (d *Dispatcher) InitializeMetricsCollectors(mainCtx context.Context, mgrLog *log.Manager) *MetricsCollectors {
	metricsRegistry := d.metrics.Registry()

	jobDuration := controller.NewJobDurationCollector(mainCtx, d.k8sController, mgrLog.Logger())
	cronJobMetrics := controller.NewCronJobMetricsCollector(mainCtx, d.mgrWithControllers.GetClient(), mgrLog.Logger())
	executionLister := controller.NewActionExecutionsLister(controller.ActionExecutionsListerTTL)

	collectors := &MetricsCollectors{
		JobDuration: jobDuration,
		Workload:    controller.NewWorkloadMetricsCollector(d.k8sController),
		Actions:     actioncontroller.NewMetricsCollector(mainCtx, d.mgrWithControllers.GetClient(), mgrLog.Logger()),
		Health:      health.NewHealthCollector(health.GetHealthManager()),
		Queue:       d.queueCollector,
		Limiter:     limiter.NewCollector(d),
		Webhook:     webhookcontroller.NewWebhookHandlerCollector(mainCtx, d.k8sClient, mgrLog.Logger()),
		CronJob:     cronJobMetrics,
		Certificate: certificates.NewCertificateCollector(mainCtx, d.certificateManager, mgrLog.Logger()),
		Delivery:    controller.NewActionExecutionDeliveryCollector(mainCtx, d.mgrWithControllers.GetClient(), executionLister, mgrLog.Logger()),
		JobEvents:   hub.NewMetricsCollector(d.eventHub),
		Executions:  actionexecution.NewExecutionsCollector(mainCtx, d.mgrWithControllers.GetClient(), executionLister, mgrLog.Logger()),
	}
	collectors.RegisterAll(metricsRegistry)

	d.extension().RegisterCollectors(mainCtx, metricsRegistry, mgrLog.Logger())

	return collectors
}
