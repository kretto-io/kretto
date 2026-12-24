package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/system/observability"
)

// scrapeMetrics scrapes /metrics of a metrics manager instance.
func scrapeMetrics(t *testing.T, metrics *observability.MetricsManager) string {
	t.Helper()

	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))

	require.Equal(t, http.StatusOK, rec.Code)

	return rec.Body.String()
}

// TestJobStatusMetricsHandler_CountsInfraOnce checks that one Job whose pod was not created
// gives exactly one increment of kretto_jobs_failed_total — on the final FailedInfra, not on
// the intermediate FailedCreate (otherwise an infra failure would be counted twice).
func TestJobStatusMetricsHandler_CountsInfraOnce(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	metrics := observability.NewMetricsManager()
	handler := NewJobStatusMetricsHandler(metrics)

	const failedMetric = `kretto_jobs_failed_total{action="video",reason="ServiceAccountNotFound"}`

	handler.HandleJobEvent(&contracts.JobStatusChange{
		OldStatus: kube.JobCreated,
		NewStatus: kube.JobFailedCreate,
		JobType:   "video",
		NewReason: "ServiceAccountNotFound",
	})

	assert.NotContains(t, scrapeMetrics(t, metrics), failedMetric,
		"FailedCreate is an intermediate status: there is no outcome for the IS yet, do not touch the counter")

	handler.HandleJobEvent(&contracts.JobStatusChange{
		OldStatus: kube.JobFailedCreate,
		NewStatus: kube.JobFailedInfra,
		JobType:   "video",
		NewReason: "ServiceAccountNotFound",
	})

	assert.Contains(t, scrapeMetrics(t, metrics), failedMetric+" 1",
		"the final infra outcome is counted once")

	// Deleting the object after the outcome (GC, TTL) does not increase the counter
	handler.HandleJobEvent(&contracts.JobStatusChange{
		OldStatus: kube.JobFailedInfra,
		NewStatus: kube.JobDeleted,
		JobType:   "video",
	})

	assert.Contains(t, scrapeMetrics(t, metrics), failedMetric+" 1")
}

// TestJobStatusMetricsHandler_CountsDeadline checks that the watchdog decision on a non-infra
// timeout (FailedDeadline) still gets into the failures counter with the reason.
func TestJobStatusMetricsHandler_CountsDeadline(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	metrics := observability.NewMetricsManager()
	handler := NewJobStatusMetricsHandler(metrics)

	handler.HandleJobEvent(&contracts.JobStatusChange{
		OldStatus: kube.JobCreated,
		NewStatus: kube.JobFailedDeadline,
		JobType:   "video",
		NewReason: "DeadlineExceeded",
	})

	assert.Contains(t, scrapeMetrics(t, metrics),
		`kretto_jobs_failed_total{action="video",reason="DeadlineExceeded"} 1`)
}

// TestJobStatusMetricsHandler_SkipsAttemptFailed — guard: an attempt failure
// comes as a separate `Failed` event but is not an outcome. Before the fix one execution
// with backoffLimit=2 produced 3 increments of kretto_jobs_failed_total and 3 observations of
// kretto_jobs_duration_seconds.
func TestJobStatusMetricsHandler_SkipsAttemptFailed(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	metrics := observability.NewMetricsManager()
	handler := NewJobStatusMetricsHandler(metrics)

	const failedMetric = `kretto_jobs_failed_total{action="video",reason="BackoffLimitExceeded"}`
	const durationCount = `kretto_jobs_duration_seconds_count{action="video",status="failed"}`

	// An attempt failed, the retry budget (2) is not exhausted: neither the counter nor the histogram moves
	handler.HandleJobEvent(&contracts.JobStatusChange{
		OldStatus:    kube.JobRunning,
		NewStatus:    kube.JobFailed,
		JobType:      "video",
		FailedCount:  1,
		FailedPods:   1,
		BackoffLimit: 2,
		Duration:     15 * time.Second,
	})

	body := scrapeMetrics(t, metrics)
	assert.NotContains(t, body, failedMetric, "an attempt failure is not a completed execution")
	assert.NotContains(t, body, durationCount, "the attempt duration does not get into the completions histogram")

	// The budget is exhausted: the final failure is counted once.
	//
	// Numbers as in a real event at the boundary: the `Failed` condition is published before k8s
	// increases `status.failed`, so the raw FailedCount (2) does not exceed the budget yet, while
	// FailedPods (2 + 1 uncounted) already does. Finality must be computed from FailedPods,
	// otherwise the event is not final and the next one may never come (dedup of `Failed`).
	handler.HandleJobEvent(&contracts.JobStatusChange{
		OldStatus:    kube.JobRunning,
		NewStatus:    kube.JobFailed,
		JobType:      "video",
		FailedCount:  2,
		FailedPods:   3,
		BackoffLimit: 2,
		NewReason:    "BackoffLimitExceeded",
		Duration:     45 * time.Second,
	})

	body = scrapeMetrics(t, metrics)
	assert.Contains(t, body, failedMetric+" 1")
	assert.Contains(t, body, durationCount+" 1")
}

// TestJobStatusMetricsHandler_CountsExecutionOnce — stateful guard (layer 2): an execution with
// backoffLimit=2 goes through three failures; between attempts the Job returns to work (`Failed → Running`).
// The counter and the histogram must be incremented exactly once — on the failure after which
// failed pods EXCEED the budget (the k8s rule), not on the second failure.
//
// Regression (threshold `>=`): finality was declared at `failed=2` → +2 per execution, and the histogram
// received the duration of the penultimate attempt as the execution duration.
func TestJobStatusMetricsHandler_CountsExecutionOnce(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	metrics := observability.NewMetricsManager()
	handler := NewJobStatusMetricsHandler(metrics)

	const failedMetric = `kretto_jobs_failed_total{action="video",reason="BackoffLimitExceeded"}`
	const durationCount = `kretto_jobs_duration_seconds_count{action="video",status="failed"}`

	steps := []struct {
		name     string
		from, to contracts.JobStatus
		failed   int32
		// wantCount — how many increments are expected after the step (0 or 1)
		wantCount int
	}{
		{name: "add: first attempt", from: "", to: kube.JobCreated},
		{name: "failure 1 of 3", from: kube.JobRunning, to: kube.JobFailed, failed: 1},
		{name: "retry: Job is running again", from: kube.JobFailed, to: kube.JobRunning},
		{name: "failure 2 of 3 (exactly the budget)", from: kube.JobRunning, to: kube.JobFailed, failed: 2},
		{name: "retry: Job is running again", from: kube.JobFailed, to: kube.JobRunning},
		{name: "failure 3 of 3 (budget exceeded)", from: kube.JobRunning, to: kube.JobFailed, failed: 3, wantCount: 1},
	}

	for _, step := range steps {
		handler.HandleJobEvent(&contracts.JobStatusChange{
			OldStatus:    step.from,
			NewStatus:    step.to,
			JobType:      "video",
			FailedCount:  step.failed,
			FailedPods:   step.failed,
			BackoffLimit: 2,
			NewReason:    "BackoffLimitExceeded",
			Duration:     time.Duration(step.failed) * 15 * time.Second,
		})

		body := scrapeMetrics(t, metrics)

		switch step.wantCount {
		case 0:
			assert.NotContains(t, body, failedMetric, "%s: the counter does not move", step.name)
			assert.NotContains(t, body, durationCount, "%s: the histogram does not move", step.name)
		default:
			assert.Contains(t, body, failedMetric+" 1", "%s: the execution is counted once", step.name)
			assert.Contains(t, body, durationCount+" 1", "%s: one observation per execution", step.name)
		}
	}
}
