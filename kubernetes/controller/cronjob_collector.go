package controller

import (
	"context"

	"github.com/prometheus/client_golang/prometheus"
	v1 "k8s.io/api/batch/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/log"
)

const cronJobCollectorComponentName = "k8s_cronjob_metrics_collector"

// CronJobMetricsCollector is a scrape-time snapshot of the CronJob state (pull):
//   - kretto_cronjob_status{name, action, status}: active | suspended (exactly one series per CronJob);
//   - kretto_cronjob_active_jobs{name, action}: the number of active Jobs (cronJob.Status.Active);
//   - kretto_cronjob_last_success_timestamp_seconds / _last_schedule_timestamp_seconds
type CronJobMetricsCollector struct {
	ctx    context.Context
	client client.Client
	logger log.Logger

	status           *prometheus.Desc
	activeJobs       *prometheus.Desc
	lastSuccessTime  *prometheus.Desc
	lastScheduleTime *prometheus.Desc
}

type onlineMetrics struct {
	lastSuccessTime  float64
	lastScheduleTime float64
}

// NewCronJobMetricsCollector create new collector for cronjob metrics
func NewCronJobMetricsCollector(ctx context.Context, cacheClient client.Client, logger log.Logger) *CronJobMetricsCollector {
	if ctx == nil {
		ctx = context.Background()
	}

	return &CronJobMetricsCollector{
		ctx:    ctx,
		client: cacheClient,
		logger: logger.WithComponent(cronJobCollectorComponentName),
		status: prometheus.NewDesc(
			"kretto_cronjob_status",
			"CronJob state by name and action (1 for the current state, active or suspended)",
			[]string{"name", "action", "status"}, nil,
		),
		activeJobs: prometheus.NewDesc(
			"kretto_cronjob_active_jobs",
			"Number of currently active jobs per cronjob (from cronjob status)",
			[]string{"name", "action"}, nil,
		),
		lastSuccessTime: prometheus.NewDesc(
			"kretto_cronjob_last_success_timestamp_seconds",
			"Unix timestamp of last successful execution",
			[]string{"name", "action"}, nil,
		),
		lastScheduleTime: prometheus.NewDesc(
			"kretto_cronjob_last_schedule_timestamp_seconds",
			"Unix timestamp of last scheduled execution",
			[]string{"name", "action"}, nil,
		),
	}
}

// Register registers the cronjob collector with the provided Prometheus registry.
func (c *CronJobMetricsCollector) Register(reg *prometheus.Registry) {
	reg.MustRegister(c)
}

// Describe implements prometheus.Collector
func (c *CronJobMetricsCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.status
	ch <- c.activeJobs
	ch <- c.lastSuccessTime
	ch <- c.lastScheduleTime
}

// Collect gathers the cronjob metric and sends it to the provided channel.
func (c *CronJobMetricsCollector) Collect(ch chan<- prometheus.Metric) {
	var list v1.CronJobList
	if err := c.client.List(c.ctx, &list, client.InNamespace(conf.Config.Kubernetes.Namespace)); err != nil {
		c.logger.ErrorwCtx(c.ctx, "", "Failed to list cronjobs from cache", "error", err)

		return
	}

	for i := range list.Items {
		cronJob := &list.Items[i]
		actionName := cronJob.Labels["job_type"]

		ch <- prometheus.MustNewConstMetric(c.status, prometheus.GaugeValue, 1, cronJob.Name, actionName, cronJobState(cronJob))
		ch <- prometheus.MustNewConstMetric(c.activeJobs, prometheus.GaugeValue, float64(len(cronJob.Status.Active)), cronJob.Name, actionName)

		c.emitOnlineMetrics(ch, cronJob.Name, actionName, c.calculateOnlineMetrics(cronJob))
	}
}

// cronJobState returns the current CronJob state (the source is spec.suspend)
func cronJobState(cronJob *v1.CronJob) string {
	if cronJob.Spec.Suspend != nil && *cronJob.Spec.Suspend {
		return "suspended"
	}

	return "active"
}

func (c *CronJobMetricsCollector) calculateOnlineMetrics(cronJob *v1.CronJob) onlineMetrics {
	var metrics onlineMetrics

	// 1. Last Success Time
	if cronJob.Status.LastSuccessfulTime != nil {
		metrics.lastSuccessTime = float64(cronJob.Status.LastSuccessfulTime.Unix())
	}

	// 2. Last Schedule Time
	if cronJob.Status.LastScheduleTime != nil {
		metrics.lastScheduleTime = float64(cronJob.Status.LastScheduleTime.Unix())
	}

	return metrics
}

func (c *CronJobMetricsCollector) emitOnlineMetrics(ch chan<- prometheus.Metric, name, action string, m onlineMetrics) {
	if m.lastSuccessTime > 0 {
		ch <- prometheus.MustNewConstMetric(c.lastSuccessTime, prometheus.GaugeValue, m.lastSuccessTime, name, action)
	}

	if m.lastScheduleTime > 0 {
		ch <- prometheus.MustNewConstMetric(c.lastScheduleTime, prometheus.GaugeValue, m.lastScheduleTime, name, action)
	}
}
