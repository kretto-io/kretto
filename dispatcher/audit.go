package dispatcher

import (
	"context"

	v1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/actionrules"
	k8s "github.com/kretto-io/kretto/kubernetes"
)

// specDrift describes one mismatch of a mutable Job spec field against the Action reference
type specDrift struct {
	Field    string
	Expected any
	Actual   any
}

// auditJobSpecDrift checks the mutable spec fields of active Jobs against the Action reference
func (d *Dispatcher) auditJobSpecDrift(ctx context.Context) {
	jobs, err := d.k8sClient.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: k8s.OwnerLabelSelector,
	})
	if err != nil {
		d.logger.ErrorwCtx(ctx, "", "Failed to list jobs for spec drift audit", "error", err)
		return
	}

	for i := range jobs.Items {
		job := &jobs.Items[i]

		// Drift matters for active Jobs only: terminal ones will not change
		if k8s.IsTerminalJobStatus(k8s.GetJobStatus(job, "")) {
			continue
		}

		jobType := job.Labels["job_type"]
		if jobType == "" {
			continue
		}

		action, err := d.getActionForAudit(ctx, jobType)
		if err != nil {
			continue
		}

		for _, drift := range detectJobSpecDrift(job, action) {
			d.metrics.JobSpecDrift.WithLabelValues(jobType, drift.Field).Inc()

			d.logger.WarnwCtx(ctx, "", "Job spec drift detected", "job", job.Name, "action", jobType, "field", drift.Field, "expected", drift.Expected, "actual", drift.Actual)
		}
	}
}

// getActionForAudit reads the Action straight from the API (bypassing the cache) to be sure the
// values have the defaults applied (InitializeActionsDefaults)
func (d *Dispatcher) getActionForAudit(ctx context.Context, name string) (*v1alpha1.Action, error) {
	action := &v1alpha1.Action{}

	if err := d.mgrWithControllers.GetAPIReader().Get(ctx, client.ObjectKey{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      name,
	}, action); err != nil {
		return nil, err
	}

	return action, nil
}

// detectJobSpecDrift compares the mutable Job spec fields with the Action reference values
func detectJobSpecDrift(job *v1.Job, action *v1alpha1.Action) []specDrift {
	if job == nil || action == nil || action.Spec.Spec == nil {
		return nil
	}

	spec := action.Spec.Spec
	drifts := make([]specDrift, 0, 3)

	if job.Spec.BackoffLimit != nil && *job.Spec.BackoffLimit != *actionrules.BackoffLimitOrDefault(spec.BackoffLimit) {
		drifts = append(drifts, specDrift{
			Field:    "backoffLimit",
			Expected: *actionrules.BackoffLimitOrDefault(spec.BackoffLimit),
			Actual:   *job.Spec.BackoffLimit,
		})
	}

	if job.Spec.ActiveDeadlineSeconds != nil && *job.Spec.ActiveDeadlineSeconds != spec.ActiveDeadlineSeconds {
		drifts = append(drifts, specDrift{
			Field:    "activeDeadlineSeconds",
			Expected: spec.ActiveDeadlineSeconds,
			Actual:   *job.Spec.ActiveDeadlineSeconds,
		})
	}

	if job.Spec.TTLSecondsAfterFinished != nil && *job.Spec.TTLSecondsAfterFinished != spec.TTLSecondsAfterFinished {
		drifts = append(drifts, specDrift{
			Field:    "ttlSecondsAfterFinished",
			Expected: spec.TTLSecondsAfterFinished,
			Actual:   *job.Spec.TTLSecondsAfterFinished,
		})
	}

	return drifts
}
