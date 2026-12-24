package observability

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
)

// TestMetricsManagerHandlerServesRegistry checks that /metrics serves the metrics from the instance
// registry — both in the default mode and with operator metrics enabled.
// Regression: m.gatherers was not initialized with its own registry, so Handler()
// returned an empty response body.
//
// Route: NewMetricsManager -> Set a metric -> Handler().ServeHTTP -> the body contains the metric
func TestMetricsManagerHandlerServesRegistry(t *testing.T) {
	testCases := []struct {
		name                   string
		includeOperatorMetrics bool
	}{
		{"default (without operator metrics)", false},
		{"with operator metrics", true},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			config := testutil.NewTestConfig(t)
			config.Setup()
			t.Cleanup(func() {
				config.Cleanup()
			})

			conf.Config.Metrics.IncludeOperatorMetrics = tc.includeOperatorMetrics

			metrics := NewMetricsManager()

			metrics.JobsFailed.WithLabelValues("test-action", "Error").Inc()
			metrics.TasksTotal.WithLabelValues("test-action").Inc()

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/metrics", nil)

			metrics.Handler().ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code, "the /metrics response must be 200")

			body := rec.Body.String()
			assert.Contains(t, body, `kretto_jobs_failed_total{action="test-action",reason="Error"} 1`, "/metrics must serve the metrics from the instance registry")
			assert.Contains(t, body, `kretto_tasks_total{action="test-action"} 1`, "/metrics must serve the metrics from the instance registry")
		})
	}
}

// TestMetricsManagerTasksMovedToDelayedName checks the naming of the metric for moving tasks to the delayed
// queue: the name is consistent with kretto_tasks_moved_total (the "moved_to_*" scheme), the old
// kretto_tasks_move_to_delayed_total is no longer exported.
//
// Route: NewMetricsManager -> TasksMovedToDelayed.Inc -> Handler().ServeHTTP -> response body
func TestMetricsManagerTasksMovedToDelayedName(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(func() {
		config.Cleanup()
	})

	metrics := NewMetricsManager()
	metrics.TasksMovedToDelayed.WithLabelValues("video-processing").Inc()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)

	metrics.Handler().ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	body := rec.Body.String()
	assert.Contains(t, body, `kretto_tasks_moved_to_delayed_total{action="video-processing"} 1`)
	assert.NotContains(t, body, "kretto_tasks_move_to_delayed_total", "the old metric name must not be exported")
}

// TestMetricsManagerJobMetricsNames checks the naming of the spec drift and sidecar restart job metrics:
// the kretto_jobs_* prefix is consistent with the other job metrics (previously it was
// kretto_spec_drift_total and kretto_job_sidecar_restarts_total).
//
// Route: NewMetricsManager -> Inc metrics -> Handler().ServeHTTP -> names in the response body
func TestMetricsManagerJobMetricsNames(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(func() {
		config.Cleanup()
	})

	metrics := NewMetricsManager()
	metrics.JobSpecDrift.WithLabelValues("video-processing", "backoffLimit").Inc()
	metrics.SidecarRestartsTotal.WithLabelValues("video-processing", "sidecar-1").Inc()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)

	metrics.Handler().ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	body := rec.Body.String()
	assert.Contains(t, body, `kretto_jobs_spec_drift_total{action="video-processing",field="backoffLimit"} 1`)
	assert.Contains(t, body, `kretto_jobs_sidecar_restarts_total{action="video-processing",sidecar="sidecar-1"} 1`)
	assert.NotContains(t, body, "kretto_spec_drift_total", "the old metric name must not be exported")
	assert.NotContains(t, body, "kretto_job_sidecar_restarts_total", "the old metric name must not be exported")
}

// TestMetricsManagerObserveJobCreated checks the created Jobs counter: the increment is visible
// in the /metrics exposition, while a call on a nil receiver (in tests the job controller is created without metrics)
// does not panic.
//
// Route: ObserveJobCreated -> Handler().ServeHTTP -> kretto_tasks_created_total
func TestMetricsManagerObserveJobCreated(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(func() {
		config.Cleanup()
	})

	var nilMetrics *MetricsManager
	require.NotPanics(t, nilMetrics.ObserveJobCreated, "a nil receiver must not panic")

	metrics := NewMetricsManager()
	metrics.ObserveJobCreated()
	metrics.ObserveJobCreated()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)

	metrics.Handler().ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "kretto_tasks_created_total 2", "the created Jobs counter must be in the exposition")
}

// TestMetricsManagerWorksWithoutInitializedConfig checks that the metrics manager can be created
// before conf.InitConfig(): conf.Config == nil no longer causes a panic when reading
// IncludeGoMetrics/IncludeOperatorMetrics, and the base kretto_* set keeps working.
//
// Route: conf.Config = nil -> NewMetricsManager -> ObserveJobCreated -> Handler().ServeHTTP
func TestMetricsManagerWorksWithoutInitializedConfig(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(func() {
		config.Cleanup()
	})

	// emulation of an early call — before conf.InitConfig()
	conf.Config = nil

	var metrics *MetricsManager

	require.NotPanics(t, func() { metrics = NewMetricsManager() },
		"creating the manager without an initialized config must not panic")

	metrics.ObserveJobCreated()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)

	metrics.Handler().ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "the /metrics response must be 200")
	assert.Contains(t, rec.Body.String(), "kretto_tasks_created_total 1",
		"base metrics must work without an initialized config too")
}

// metricFamilies indexes the gathered families by name. We check the name itself,
// not a substring occurrence: a broken name (Namespace instead of Help) would pass Contains
func metricFamilies(t *testing.T, m *MetricsManager) map[string]*dto.MetricFamily {
	t.Helper()

	families, err := m.Registry().Gather()
	require.NoError(t, err)

	index := make(map[string]*dto.MetricFamily, len(families))

	for _, family := range families {
		index[family.GetName()] = family
	}

	return index
}

// metricWithLabels looks in the family for a series where all expected labels match
func metricWithLabels(family *dto.MetricFamily, labels map[string]string) *dto.Metric {
	for _, metric := range family.GetMetric() {
		matched := true

		for name, want := range labels {
			found := false

			for _, pair := range metric.GetLabel() {
				if pair.GetName() == name && pair.GetValue() == want {
					found = true

					break
				}
			}

			if !found {
				matched = false

				break
			}
		}

		if matched {
			return metric
		}
	}

	return nil
}

// TestMetricsManagerCoreMetricNames checks the names, labels and values of the core metrics in the registry.
// The name is a contract: Namespace instead of Help makes the name invalid and breaks scraping,
// a typo in the name renames the metric forever
//
// Route: NewMetricsManager -> Observe* -> Registry().Gather
func TestMetricsManagerCoreMetricNames(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(func() {
		config.Cleanup()
	})

	metrics := NewMetricsManager()
	metrics.ObserveHTTPRequest("/api/v1/jobs/{id}", "GET", "200", 0.042)
	metrics.ObserveDeadLetter("validation_failed", "video-processing")
	metrics.ObserveQueuePoll("jobs:queued")

	families := metricFamilies(t, metrics)

	requests, ok := families["kretto_http_requests_total"]
	require.True(t, ok, "the HTTP counter must be exported as kretto_http_requests_total")

	requestsMetric := metricWithLabels(requests, map[string]string{
		"route":  "/api/v1/jobs/{id}",
		"method": "GET",
		"code":   "200",
	})
	require.NotNil(t, requestsMetric, "the series must be broken down by route/method/code")
	assert.Equal(t, 1.0, requestsMetric.GetCounter().GetValue())

	assert.Contains(t, families, "kretto_http_request_duration_seconds",
		"the duration histogram must be exported")

	dlq, ok := families["kretto_dlq_total"]
	require.True(t, ok, "the DLQ reason counter must be exported as kretto_dlq_total")

	dlqMetric := metricWithLabels(dlq, map[string]string{"reason": "validation_failed", "action": "video-processing"})
	require.NotNil(t, dlqMetric, "the series must be broken down by reason/action")
	assert.Equal(t, 1.0, dlqMetric.GetCounter().GetValue())

	lastPoll, ok := families["kretto_queue_last_poll_timestamp_seconds"]
	require.True(t, ok,
		"the poll mark must be exported as kretto_queue_last_poll_timestamp_seconds")

	lastPollMetric := metricWithLabels(lastPoll, map[string]string{"queue_name": "jobs:queued"})
	require.NotNil(t, lastPollMetric)
	assert.InDelta(t, float64(time.Now().Unix()), lastPollMetric.GetGauge().GetValue(), 5)
}

// TestMetricsManagerNewMetricsNilSafe checks the nil receiver: the new methods must not
// panic (components may receive a nil manager)
//
// Route: nil *MetricsManager -> ObserveHTTPRequest/ObserveDeadLetter/ObserveQueuePoll
func TestMetricsManagerNewMetricsNilSafe(t *testing.T) {
	var nilMetrics *MetricsManager

	require.NotPanics(t, func() {
		nilMetrics.ObserveHTTPRequest("/api/v1/jobs", "POST", "201", 0.01)
		nilMetrics.ObserveDeadLetter("unknown", "")
		nilMetrics.ObserveQueuePoll("jobs:queued")
	}, "a nil manager must not panic")
}

// TestMetricsManagerWebhookDeliveryMetrics checks the delivery attempt metrics: names,
// action/result labels, the counter value and nil safety
//
// Route: NewMetricsManager -> ObserveWebhookDeliveryAttempt -> Registry().Gather
func TestMetricsManagerWebhookDeliveryMetrics(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(func() {
		config.Cleanup()
	})

	metrics := NewMetricsManager()
	metrics.ObserveWebhookDeliveryAttempt("video-processing", "auth", 0.25)

	families := metricFamilies(t, metrics)

	attempts, ok := families["kretto_webhook_delivery_attempts_total"]
	require.True(t, ok, "the attempt counter must be exported")

	row := metricWithLabels(attempts, map[string]string{"action": "video-processing", "result": "auth"})
	require.NotNil(t, row, "the series must be broken down by action/result")
	assert.Equal(t, 1.0, row.GetCounter().GetValue())

	assert.Contains(t, families, "kretto_webhook_delivery_attempt_duration_seconds",
		"the attempt duration histogram must be exported")

	var nilMetrics *MetricsManager

	require.NotPanics(t, func() {
		nilMetrics.ObserveWebhookDeliveryAttempt("video-processing", "ok", 0.1)
	}, "a nil manager must not panic")
}

// TestMetricsManagerWebhookDeliveryFailedMetric checks the exported contract of the record-level
// Failed counter: counter (not gauge), action label only, and one increment per transition.
// If the name, type or labels drift, the dashboard loses the cumulative history of undelivered
// results and increase()-based alerts read the wrong series; a nil manager must stay safe for
// the delivery path.
//
// Route: NewMetricsManager -> ObserveWebhookDeliveryFailed -> Registry().Gather
func TestMetricsManagerWebhookDeliveryFailedMetric(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(func() {
		config.Cleanup()
	})

	metrics := NewMetricsManager()
	metrics.ObserveWebhookDeliveryFailed("video-processing")
	metrics.ObserveWebhookDeliveryFailed("video-processing")
	metrics.ObserveWebhookDeliveryFailed("video-processing")

	families := metricFamilies(t, metrics)

	failed, ok := families["kretto_webhook_delivery_failed_total"]
	require.True(t, ok, "the counter of records that ended in Failed must be exported")
	assert.Equal(t, dto.MetricType_COUNTER, failed.GetType())

	row := metricWithLabels(failed, map[string]string{"action": "video-processing"})
	require.NotNil(t, row, "the series must carry the action label")
	assert.Equal(t, 3.0, row.GetCounter().GetValue())

	for _, pair := range row.GetLabel() {
		assert.Equal(t, "action", pair.GetName(), "the only label is action: neither state nor reason")
	}

	metrics.ObserveWebhookDeliveryFailed("")
	assert.Nil(t, metricWithLabels(failed, map[string]string{"action": ""}), "an empty action must not create a series")

	var nilMetrics *MetricsManager

	require.NotPanics(t, func() {
		nilMetrics.ObserveWebhookDeliveryFailed("video-processing")
	}, "a nil manager must not panic")
}

// TestMetricsManagerTaskMetricsByAction checks the shape of the task metric: the single label is
// action, and there is no per-user breakdown (the user value comes from the payload and is unbounded)
//
// Route: NewMetricsManager -> ObserveTask -> Registry().Gather
func TestMetricsManagerTaskMetricsByAction(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(func() {
		config.Cleanup()
	})

	metrics := NewMetricsManager()
	metrics.ObserveTask("video-processing")

	families := metricFamilies(t, metrics)

	total, ok := families["kretto_tasks_total"]
	require.True(t, ok, "the task metric must be exported")
	require.Len(t, total.GetMetric(), 1)

	labels := make(map[string]string)
	for _, pair := range total.GetMetric()[0].GetLabel() {
		labels[pair.GetName()] = pair.GetValue()
	}

	assert.Equal(t, map[string]string{"action": "video-processing"}, labels,
		"the single label is action: user/id from the external payload is not put into labels")

	assert.NotContains(t, families, "kretto_tasks_detailed_total",
		"there must be no separate metric broken down by user")
}

// TestMetricsManagerNativeHistograms checks that all histograms are served **natively only**:
// schema is set, there are no classic buckets (`_bucket`/`le`) — a break without backward compatibility.
// Quantiles are computed directly from the native series: histogram_quantile(φ, sum by (...) (rate(metric[5m])))
//
// Route: Observe -> Registry().Gather -> Histogram{Schema, Bucket}
func TestMetricsManagerNativeHistograms(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(func() {
		config.Cleanup()
	})

	metrics := NewMetricsManager()
	metrics.JobsDurationSeconds.WithLabelValues("video-processing", "succeeded").Observe(45 * 60)
	metrics.JobEventDispatchSeconds.WithLabelValues("actionexecution.JobEventHandler").Observe(0.012)
	metrics.HTTPRequestDurationSeconds.WithLabelValues("/api/v1/jobs", "GET").Observe(0.2)
	metrics.WebhookDeliveryAttemptDuration.WithLabelValues("video-processing").Observe(0.3)

	families := metricFamilies(t, metrics)

	testCases := []struct {
		name   string
		labels map[string]string
	}{
		{"kretto_jobs_duration_seconds", map[string]string{"action": "video-processing", "status": "succeeded"}},
		{"kretto_job_event_dispatch_seconds", map[string]string{"subscriber": "actionexecution.JobEventHandler"}},
		{"kretto_http_request_duration_seconds", map[string]string{"route": "/api/v1/jobs", "method": "GET"}},
		{"kretto_webhook_delivery_attempt_duration_seconds", map[string]string{"action": "video-processing"}},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			family, ok := families[tc.name]
			require.True(t, ok, "the histogram must be exported")

			row := metricWithLabels(family, tc.labels)
			require.NotNil(t, row, "the series must be present")

			histogram := row.GetHistogram()
			require.Equal(t, uint64(1), histogram.GetSampleCount())
			require.NotNil(t, histogram.Schema, "the histogram must be native (schema)")
			assert.Empty(t, histogram.GetBucket(),
				"there are no classic buckets: *_bucket series do not exist, quantiles are computed from the native series")
		})
	}
}

// TestMetricsManagerTotalSuffixIsCounter — the `_total` suffix is reserved by Prometheus/OpenMetrics for
// counters. A gauge with such a name looks functional, but `rate()`/`increase()` on it give nonsense
// (0 or a jump on every snapshot update), and the error is not diagnosed: the series exists, the values
// are "plausible", the alert simply never fires.
//
// The MetricsManager families are covered; other collectors (queues, jobs, cronjob, webhook,
// actionexecutions) live in separate packages and are not covered by this test.
//
// Route: NewMetricsManager -> Registry().Gather -> every name with `_total` has type COUNTER
func TestMetricsManagerTotalSuffixIsCounter(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	families := metricFamilies(t, NewMetricsManager())

	var wrong []string

	for name, family := range families {
		if strings.HasSuffix(name, "_total") && family.GetType() != dto.MetricType_COUNTER {
			wrong = append(wrong, name+" = "+family.GetType().String())
		}
	}

	assert.Empty(t, wrong, "the _total suffix is allowed only on a counter")
}
