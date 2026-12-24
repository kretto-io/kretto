package controller

import (
	"strings"

	"github.com/kretto-io/kretto/internal/contracts"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/system/observability"
)

type JobStatusMetricsHandler struct {
	metrics *observability.MetricsManager
}

func NewJobStatusMetricsHandler(metrics *observability.MetricsManager) *JobStatusMetricsHandler {
	return &JobStatusMetricsHandler{metrics: metrics}
}

// HandleJobEvent updates the push metrics from the canonical Job status change. State metrics
// (kretto_jobs{state} / kretto_jobs_waiting, cronjob_*) are computed by the collectors on scrape
// (WorkloadMetricsCollector, CronJobMetricsCollector) and are not touched here
func (h *JobStatusMetricsHandler) HandleJobEvent(change *contracts.JobStatusChange) {
	if h.metrics == nil {
		return
	}

	if change.OldStatus == change.NewStatus {
		return
	}

	switch change.NewStatus {
	case kube.JobSucceeded:
		h.metrics.JobsSucceeded.WithLabelValues(change.JobType).Inc()

		if change.Duration > 0 {
			h.metrics.JobsDurationSeconds.WithLabelValues(change.JobType, strings.ToLower(string(change.NewStatus))).Observe(change.Duration.Seconds())
		}

	// FailedCreate is an intermediate status: for a Job with an unfixable configuration it turns
	// into FailedInfra within the window (finalizeFailedCreate). Count it once, by the final
	// status, otherwise one Job would give two increments of kretto_jobs_failed_total
	case kube.JobFailed:
		if !contracts.IsFinalJobResult(change.NewStatus, change.FailedPods, change.BackoffLimit) {
			return
		}

		h.metrics.JobsFailed.WithLabelValues(change.JobType, change.NewReason).Inc()

		if change.Duration > 0 {
			h.metrics.JobsDurationSeconds.WithLabelValues(change.JobType, strings.ToLower(string(change.NewStatus))).Observe(change.Duration.Seconds())
		}

	case kube.JobFailedDeadline, kube.JobFailedInit, kube.JobFailedInfra:
		h.metrics.JobsFailed.WithLabelValues(change.JobType, change.NewReason).Inc()

		if change.Duration > 0 {
			h.metrics.JobsDurationSeconds.WithLabelValues(change.JobType, strings.ToLower(string(change.NewStatus))).Observe(change.Duration.Seconds())
		}

	case kube.JobCompleting:
		// Completing is an intermediate status: the counters stay
	}
}
