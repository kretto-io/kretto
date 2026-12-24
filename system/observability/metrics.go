package observability

import (
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/version"
)

const (
	// nativeHistogramBucketFactor is the relative accuracy of the native histogram (~10%)
	nativeHistogramBucketFactor = 1.1
	// nativeHistogramMaxBucketNumber caps the bucket count of the native histogram
	nativeHistogramMaxBucketNumber = 160
)

type MetricsManager struct {
	QueueMode            prometheus.Gauge
	PlatformCapacityPods prometheus.Gauge
	BuildInfo            prometheus.Gauge

	TasksTotal          *prometheus.CounterVec
	TasksCreated        prometheus.Counter
	TasksMovedToDelayed *prometheus.CounterVec
	TasksMoved          *prometheus.CounterVec

	QueueProcessingStale   *prometheus.CounterVec
	QueueLastPollTimestamp *prometheus.GaugeVec

	DLQHintErrorsTotal *prometheus.CounterVec
	DLQRequeueSkipped  *prometheus.CounterVec
	DLQTotal           *prometheus.CounterVec

	CronJobTotalJobs *prometheus.CounterVec

	JobAdmissionTotal       *prometheus.CounterVec
	JobEventsDropped        *prometheus.CounterVec
	JobEventDispatchSeconds *prometheus.HistogramVec
	JobSpecDrift            *prometheus.CounterVec

	JobsDurationSeconds *prometheus.HistogramVec
	JobsSucceeded       *prometheus.CounterVec
	JobsFailed          *prometheus.CounterVec

	SidecarRestartsTotal *prometheus.CounterVec

	HTTPRateLimitedTotal       *prometheus.CounterVec
	HTTPRequestsTotal          *prometheus.CounterVec
	HTTPRequestDurationSeconds *prometheus.HistogramVec

	ValidatingWebhookRequestsTotal      *prometheus.CounterVec
	ValidatingWebhookRequestsErrorTotal *prometheus.CounterVec
	MutatingWebhookRequestsErrorTotal   *prometheus.CounterVec

	WebhookDeliveryAttempts        *prometheus.CounterVec
	WebhookDeliveryAttemptDuration *prometheus.HistogramVec
	WebhookDeliveryFailed          *prometheus.CounterVec

	ActionExecutionUnknown *prometheus.CounterVec

	registry  *prometheus.Registry
	gatherers prometheus.Gatherers

	secretMetricsOnce sync.Once
	secretMetrics     *secretMetrics
}

// NewMetricsManager creates an isolated metrics manager with its own Prometheus registry
func NewMetricsManager() *MetricsManager {
	m := &MetricsManager{
		registry: prometheus.NewRegistry(),
	}
	m.init()

	return m
}

// metricsConfig reads the metrics settings from the global config
func metricsConfig() (includeGoMetrics, includeOperatorMetrics bool) {
	if conf.Config == nil {
		return false, false
	}

	return conf.Config.Metrics.IncludeGoMetrics, conf.Config.Metrics.IncludeOperatorMetrics
}

// init builds the collectors and registers them in the instance registry
func (m *MetricsManager) init() {
	m.TasksTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_tasks_total",
		Help: "Total number of tasks received from queue by action",
	}, []string{"action"})

	m.TasksCreated = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "kretto_tasks_created_total",
		Help: "Number of jobs created in k8s by any source (dispatcher worker, CronJob schedule, manual run)",
	})

	m.TasksMovedToDelayed = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_tasks_moved_to_delayed_total",
		Help: "Number of tasks moved to delayed queue",
	}, []string{"action"})

	m.TasksMoved = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_tasks_moved_total",
		Help: "Number of tasks moved from source queue to target queue",
	}, []string{"source", "target"})

	m.QueueProcessingStale = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_queue_processing_stale_total",
		Help: "Number of stale messages reclaimed for processing by outcome",
	}, []string{"queue_name", "outcome"})

	m.QueueLastPollTimestamp = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "kretto_queue_last_poll_timestamp_seconds",
		Help: "Unix timestamp of the last poll of a queue by this process",
	}, []string{"queue_name"})

	m.DLQRequeueSkipped = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_dlq_requeue_skipped_total",
		Help: "Number of DLQ messages that could not be requeued by machine-readable reason",
	}, []string{"reason"})

	m.DLQHintErrorsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_dlq_hint_errors_total",
		Help: "Number of DLQ hint key operation errors by operation (set, get, clear)",
	}, []string{"op"})

	m.DLQTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_dlq_total",
		Help: "Number by messages moved to the dead-letter queue by machine-readable reason and action",
	}, []string{"reason", "action"})

	m.CronJobTotalJobs = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_cronjob_jobs_total",
		Help: "Total number of jobs launched by the crownjob",
	}, []string{"name", "action", "trigger"})

	m.JobAdmissionTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_job_admission_total",
		Help: "Number of synchronous job admission checks by result",
	}, []string{"result"})

	m.JobEventsDropped = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_job_events_dropped_total",
		Help: "Number of job events lost instead of delivered, by event kind",
	}, []string{"kind"})

	m.JobEventDispatchSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:                           "kretto_job_event_dispatch_seconds",
		Help:                           "Time spent delivering one job event to one subscriber",
		NativeHistogramBucketFactor:    nativeHistogramBucketFactor,
		NativeHistogramMaxBucketNumber: nativeHistogramMaxBucketNumber,
	}, []string{"subscriber"})

	m.JobSpecDrift = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_jobs_spec_drift_total",
		Help: "Number of detected drifts between a running job mutable spec and its Action",
	}, []string{"action", "field"})

	m.JobsDurationSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:                           "kretto_jobs_duration_seconds",
		Help:                           "Job execution duration in seconds by action and state",
		NativeHistogramBucketFactor:    nativeHistogramBucketFactor,
		NativeHistogramMaxBucketNumber: nativeHistogramMaxBucketNumber,
	}, []string{"action", "status"})

	m.JobsSucceeded = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_jobs_succeeded_total",
		Help: "Number of jobs succeeded by action",
	}, []string{"action"})

	m.JobsFailed = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_jobs_failed_total",
		Help: "Number of jobs failed by action and reason",
	}, []string{"action", "reason"})

	m.SidecarRestartsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_jobs_sidecar_restarts_total",
		Help: "Total number of native sidecar restarts by action and sidecar",
	}, []string{"action", "sidecar"})

	m.HTTPRateLimitedTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_http_rate_limited_total",
		Help: "Total number of requests rejected by application rate limits by group and reason",
	}, []string{"group", "reason"})

	m.HTTPRequestsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_http_requests_total",
		Help: "Total number of http requests by route, method and response code",
	}, []string{"route", "method", "code"})

	m.HTTPRequestDurationSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:                           "kretto_http_request_duration_seconds",
		Help:                           "HTTP request duration in seconds by route and method",
		NativeHistogramBucketFactor:    nativeHistogramBucketFactor,
		NativeHistogramMaxBucketNumber: nativeHistogramMaxBucketNumber,
	}, []string{"route", "method"})

	m.ValidatingWebhookRequestsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_validating_webhook_requests_total",
		Help: "Total number of validatingwebhook admission requests by result and action",
	}, []string{"result", "action"})

	m.ValidatingWebhookRequestsErrorTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_validating_webhook_requests_error_total",
		Help: "Total number of validatingwebhook admission error requests",
	}, []string{"error"})

	m.MutatingWebhookRequestsErrorTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_mutating_webhook_requests_error_total",
		Help: "Total number of mutatingwebhook admission error requests",
	}, []string{"error"})

	m.WebhookDeliveryAttempts = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_webhook_delivery_attempts_total",
		Help: "Webhook delivery attempts by action and machine-readable result",
	}, []string{"action", "result"})

	m.WebhookDeliveryAttemptDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:                           "kretto_webhook_delivery_attempt_duration_seconds",
		Help:                           "Duration of a single webhook delivery attempt by action",
		NativeHistogramBucketFactor:    nativeHistogramBucketFactor,
		NativeHistogramMaxBucketNumber: nativeHistogramMaxBucketNumber,
	}, []string{"action"})

	m.WebhookDeliveryFailed = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_webhook_delivery_failed_total",
		Help: "Number of action executions whose webhook delivery ended in Failed, by action",
	}, []string{"action"})

	m.ActionExecutionUnknown = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kretto_actionexecutions_unknown_total",
		Help: "Number of ActionExecutions marked Unknown without a fixed outcome, by reason",
	}, []string{"reason"})

	m.QueueMode = prometheus.NewGauge(prometheus.GaugeOpts{
		Name:        "kretto_queue_mode",
		Help:        "Current Redis queue mode (1 for the configired type, list or stream)",
		ConstLabels: prometheus.Labels{"type": queueMode()},
	})
	m.QueueMode.Set(1)

	m.BuildInfo = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "kretto_build_info",
		Help: "Build information of the kretto (1 per build)",
		ConstLabels: prometheus.Labels{
			"version": version.Release,
			"release": version.Commit,
		},
	})
	m.BuildInfo.Set(1)

	if conf.Config != nil && conf.Config.Dispatcher.MaxTotalPods > 0 {
		m.PlatformCapacityPods = prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "kretto_platform_capacity_pods",
			Help: "Platform-wide pod ceiling (kretto-max-total-pods), series absent when not configured",
		})
		m.PlatformCapacityPods.Set(float64(conf.Config.Dispatcher.MaxTotalPods))
	}

	cs := []prometheus.Collector{
		m.TasksTotal,
		m.TasksCreated,
		m.TasksMovedToDelayed,
		m.TasksMoved,
		m.QueueProcessingStale,
		m.QueueLastPollTimestamp,
		m.DLQHintErrorsTotal,
		m.DLQRequeueSkipped,
		m.DLQTotal,
		m.CronJobTotalJobs,
		m.JobAdmissionTotal,
		m.JobEventsDropped,
		m.JobEventDispatchSeconds,
		m.JobSpecDrift,
		m.JobsDurationSeconds,
		m.JobsSucceeded,
		m.JobsFailed,
		m.SidecarRestartsTotal,
		m.HTTPRateLimitedTotal,
		m.HTTPRequestDurationSeconds,
		m.HTTPRequestsTotal,
		m.ValidatingWebhookRequestsTotal,
		m.ValidatingWebhookRequestsErrorTotal,
		m.MutatingWebhookRequestsErrorTotal,
		m.WebhookDeliveryAttempts,
		m.WebhookDeliveryAttemptDuration,
		m.WebhookDeliveryFailed,
		m.ActionExecutionUnknown,
		m.QueueMode,
		m.BuildInfo,
	}

	if m.PlatformCapacityPods != nil {
		cs = append(cs, m.PlatformCapacityPods)
	}

	includeGoMetrics, includeOperatorMetrics := metricsConfig()

	// The controller-runtime registry already carries the Go metrics
	if includeGoMetrics && !includeOperatorMetrics {
		cs = append(cs, collectors.NewGoCollector())
	}

	m.registry.MustRegister(cs...)
	m.gatherers = prometheus.Gatherers{m.registry}

	if includeOperatorMetrics {
		m.gatherers = append(m.gatherers, ctrlmetrics.Registry)
	}
}

// Registry returns the Prometheus registry of the instance
func (m *MetricsManager) Registry() *prometheus.Registry {
	return m.registry
}

// Handler returns the /metrics HTTP handler that gathers from the registry of this instance
func (m *MetricsManager) Handler() http.Handler {
	return promhttp.HandlerFor(m.gatherers, promhttp.HandlerOpts{
		EnableOpenMetrics: true,
	})
}

// ObserveTask counts a job taken from the queue, broken down by action
func (m *MetricsManager) ObserveTask(action string) {
	if m == nil || m.TasksTotal == nil {
		return
	}

	m.TasksTotal.WithLabelValues(action).Inc()
}

func (m *MetricsManager) ObserveSidecarRestart(action, sidecar string) {
	if m.SidecarRestartsTotal == nil {
		return
	}

	m.SidecarRestartsTotal.WithLabelValues(action, sidecar).Inc()
}

// ObserveJobCreated counts Jobs created in k8s. The source of truth is the Job informer, so
// the counter also sees Jobs created by a CronJob schedule or by hand with kubectl, not
// only those created by our worker.
func (m *MetricsManager) ObserveJobCreated() {
	if m == nil || m.TasksCreated == nil {
		return
	}

	m.TasksCreated.Inc()
}

func (m *MetricsManager) ObserveHTTPRateLimited(group, reason string) {
	if m.HTTPRateLimitedTotal != nil {
		m.HTTPRateLimitedTotal.WithLabelValues(group, reason).Inc()
	}
}

// ObserveProcessingStale counts a stale message re-delivery: outcome = reclaimed|dead_lettered
func (m *MetricsManager) ObserveProcessingStale(queue, outcome string) {
	if m == nil || m.QueueProcessingStale == nil {
		return
	}

	m.QueueProcessingStale.WithLabelValues(queue, outcome).Inc()
}

// ObserveHTTPRequest counts an HTTP request (route/method/code) and records its duration
func (m *MetricsManager) ObserveHTTPRequest(route, method, code string, seconds float64) {
	if m == nil || m.HTTPRequestsTotal == nil || m.HTTPRequestDurationSeconds == nil {
		return
	}

	m.HTTPRequestsTotal.WithLabelValues(route, method, code).Inc()
	m.HTTPRequestDurationSeconds.WithLabelValues(route, method).Observe(seconds)
}

// ObserveDeadLetter counts the reason a job entered the DLQ
func (m *MetricsManager) ObserveDeadLetter(reason, action string) {
	if m == nil || m.DLQTotal == nil {
		return
	}

	m.DLQTotal.WithLabelValues(reason, action).Inc()
}

// ObserveQueuePoll marks a queue poll
func (m *MetricsManager) ObserveQueuePoll(queue string) {
	if m == nil || m.QueueLastPollTimestamp == nil || queue == "" {
		return
	}

	m.QueueLastPollTimestamp.WithLabelValues(queue).Set(float64(time.Now().Unix()))
}

// ObserveWebhookDeliveryAttempt counts an attempt to deliver the result to the target system
func (m *MetricsManager) ObserveWebhookDeliveryAttempt(action, result string, seconds float64) {
	if m == nil || m.WebhookDeliveryAttempts == nil || m.WebhookDeliveryAttemptDuration == nil || action == "" {
		return
	}

	m.WebhookDeliveryAttempts.WithLabelValues(action, result).Inc()
	m.WebhookDeliveryAttemptDuration.WithLabelValues(action).Observe(seconds)
}

// ObserveWebhookDeliveryFailed records the transition of a record's delivery to terminal Failed
func (m *MetricsManager) ObserveWebhookDeliveryFailed(action string) {
	if m == nil || m.WebhookDeliveryFailed == nil || action == "" {
		return
	}

	m.WebhookDeliveryFailed.WithLabelValues(action).Inc()
}

// queueMode returns the queue mode from the config
func queueMode() string {
	if conf.Config == nil {
		return "stream"
	}

	mode := strings.ToLower(strings.TrimSpace(conf.Config.Dispatcher.TypeQueue))
	if mode == "" {
		return "stream"
	}

	return mode
}
