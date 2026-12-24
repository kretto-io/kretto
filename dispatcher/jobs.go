package dispatcher

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	v1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	k8s "github.com/kretto-io/kretto/kubernetes"
)

// GetAllJobs returns a page of Jobs labeled with the owner label (k8s.OwnerLabelSelector),
// filtered and paginated. PageSize <= 0 means "return everything" (for internal consumers).
func (d *Dispatcher) GetAllJobs(ctx context.Context, filter contracts.JobListFilter) (contracts.JobPage, error) {
	ctx, span := d.tracing.StartSpan(ctx, "dispatcher.GetAllJobs", trace.WithSpanKind(trace.SpanKindClient))
	defer d.tracing.EndSpan(span)

	labelSelector := k8s.OwnerLabelSelector
	if filter.Action != "" {
		labelSelector += ",job_type=" + filter.Action
	}

	if filter.ID != "" {
		labelSelector += ",job_id=" + filter.ID
	}

	if filter.Trigger != "" {
		if strings.Contains(filter.Trigger, ",") {
			labelSelector += ",trigger-by in (" + filter.Trigger + ")"
		} else {
			labelSelector += ",trigger-by=" + filter.Trigger
		}
	}

	opt := metav1.ListOptions{
		LabelSelector: labelSelector,
		// "0" reads from the apiserver watch cache instead of a quorum etcd read
		ResourceVersion: "0",
	}

	jobs, err := d.k8sClient.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, opt)
	if err != nil {
		d.tracing.RecordErrorWithContext(ctx, span, err)

		return contracts.JobPage{}, err
	}

	result := make([]contracts.JobResponse, 0, len(jobs.Items))
	for _, job := range jobs.Items {
		resp := d.ConvertJobToResponse(job)

		if filter.State != "" && string(resp.State) != filter.State {
			continue
		}

		result = append(result, resp)
	}

	d.tracing.SetSpanAttributes(span, attribute.Int("jobs.count", len(jobs.Items)))

	return paginateJobs(result, filter.Page, filter.PageSize), nil
}

// GetJob retrieves a specific Kubernetes job by id from the configured namespace
// and returns its current status, duration, and state information.
func (d *Dispatcher) GetJob(ctx context.Context, id string) (contracts.JobResponse, error) {
	ctx, span := d.tracing.StartSpan(ctx, "dispatcher.GetJob", trace.WithSpanKind(trace.SpanKindInternal))
	defer d.tracing.EndSpan(span)

	d.tracing.SetSpanAttributes(span, semconv.K8SJobName(id))

	job, err := d.k8sClient.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Get(ctx, id, metav1.GetOptions{})
	if err != nil {
		d.tracing.RecordErrorWithContext(ctx, span, err)

		return contracts.JobResponse{}, err
	}

	response := d.ConvertJobToResponse(*job)

	d.tracing.SetSpanAttributes(span,
		attribute.String("job.state", string(response.State)),
		attribute.String("job.state_kube", string(response.StateKube)),
		attribute.Int64("job.duration_ms", response.Duration.Milliseconds()),
	)

	return response, nil
}

// DeleteJob removes a Kubernetes job by name from the configured namespace
// using background propagation policy to delete child pods asynchronously.
func (d *Dispatcher) DeleteJob(ctx context.Context, id string) error {
	ctx, span := d.tracing.StartSpan(ctx, "dispatcher.DeleteJob", trace.WithSpanKind(trace.SpanKindInternal))
	defer d.tracing.EndSpan(span)

	d.tracing.SetSpanAttributes(span, semconv.K8SJobName(id))

	// [warnings.go:107] "Warning: child pods are preserved by default when jobs are deleted; set propagationPolicy=Background to remove them or set propagationPolicy=Orphan to suppress this warning"
	// Background: the job goes first, its pods follow in the background
	opt := metav1.DeleteOptions{
		PropagationPolicy: func() *metav1.DeletionPropagation {
			policy := metav1.DeletePropagationBackground

			return &policy
		}(),
	}

	err := d.k8sClient.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Delete(ctx, id, opt)
	if err != nil {
		d.tracing.RecordErrorWithContext(ctx, span, err)

		return err
	}

	return nil
}

// SuspendJob suspends a Kubernetes Job by name (spec.suspend = true)
func (d *Dispatcher) SuspendJob(ctx context.Context, name string) error {
	return d.setJobSuspend(ctx, name, true)
}

// ResumeJob resumes a previously suspended Kubernetes Job (spec.suspend = false)
func (d *Dispatcher) ResumeJob(ctx context.Context, name string) error {
	return d.setJobSuspend(ctx, name, false)
}

// setJobSuspend sets spec.suspend on the Job through a merge patch
func (d *Dispatcher) setJobSuspend(ctx context.Context, name string, suspend bool) error {
	ctx, span := d.tracing.StartSpan(ctx, "dispatcher.setJobSuspend", trace.WithSpanKind(trace.SpanKindInternal))
	defer d.tracing.EndSpan(span)

	d.tracing.SetSpanAttributes(span,
		semconv.K8SJobName(name),
		attribute.Bool("job.suspend", suspend))

	job, err := d.k8sClient.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		d.tracing.RecordErrorWithContext(ctx, span, err)
		return err
	}

	if k8s.IsFinalJobResult(k8s.GetJobStatus(job, ""), k8s.JobFailedCount(job), k8s.BackoffLimitOf(job)) {
		err := fmt.Errorf("%w: %s", contracts.ErrJobTerminal, name)
		d.tracing.RecordErrorWithContext(ctx, span, err)

		return err
	}

	patch := fmt.Appendf(nil, `{"spec":{"suspend":%t}}`, suspend)

	_, err = d.k8sClient.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})
	if err != nil {
		d.tracing.RecordErrorWithContext(ctx, span, err)

		return err
	}

	return nil
}

// ConvertJobToResponse converts a Job into the API response
func (d *Dispatcher) ConvertJobToResponse(job v1.Job) contracts.JobResponse {
	stateKube := k8s.GetJobStatus(&job, "")
	duration := k8s.DurationJob(&job, stateKube)

	key := job.Namespace + "/" + job.Name
	state, _ := d.k8sController.GetJobStatus(key)
	reason, _ := d.k8sController.GetJobReason(key)

	jobType, _ := job.Labels["job_type"]

	suspend := false
	if job.Spec.Suspend != nil {
		suspend = *job.Spec.Suspend
	}

	return contracts.JobResponse{
		Name:        job.Name,
		ID:          job.Labels["job_id"],
		Action:      jobType,
		State:       state,
		StateKube:   stateKube,
		Terminal:    jobTerminal(state, stateKube, &job),
		Parallelism: k8s.JobParallelism(&job),
		Reason:      reason,
		Suspend:     suspend,
		StartedAt:   jobStartedAt(job),
		Duration:    duration,
	}.WithDurationText()
}

// jobTerminal reports that the execution finished and the result is final
func jobTerminal(state, stateKube contracts.JobStatus, job *v1.Job) bool {
	if state == "" {
		state = stateKube
	}

	return k8s.IsFinalJobResult(state, k8s.JobFailedCount(job), k8s.BackoffLimitOf(job))
}

// jobStartedAt returns when the Job started; nil means the Job was created but not started yet
func jobStartedAt(job v1.Job) *time.Time {
	if job.Status.StartTime == nil || job.Status.StartTime.IsZero() {
		return nil
	}

	started := job.Status.StartTime.Time

	return &started
}
