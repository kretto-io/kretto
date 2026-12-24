package actionexecution

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	batchv1 "k8s.io/api/batch/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/source"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	aestatus "github.com/kretto-io/kretto/internal/actionexecutionstatus"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/certificates"
	"github.com/kretto-io/kretto/system/observability"
)

const (
	actionExecutionComponentName = "k8s_controller_action_execution"

	// ttlRecheckInterval is the upper bound of the record re-check period
	ttlRecheckInterval = 1 * time.Hour

	// ttlRequeueSlack is the slack added to the expiry time
	ttlRequeueSlack = 1 * time.Second

	// unresolvedRecheckInterval is how often a record without a recorded result is re-checked
	unresolvedRecheckInterval = 60 * time.Second

	// unresolvedRecheckMaxAge is up to which record age the frequent re-check is kept; beyond
	// that the regular retention interval applies
	unresolvedRecheckMaxAge = 10 * time.Minute
)

// Reconciler manages ActionExecution CRD lifecycle
type Reconciler struct {
	client.Client
	APIClient          client.Reader
	Scheme             *runtime.Scheme
	startupEvents      chan event.GenericEvent
	CertificateManager *certificates.Manager
	SecretRegistry     DeliveryCredentials
	logger             log.Logger
	Tracing            *observability.SpanHelper
	ReconcileTracing   *observability.SpanHelper
	Metrics            *observability.MetricsManager

	now func() time.Time
}

// SetupWithManager registers the controller with the manager
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager, logger log.Logger) error {
	r.logger = logger.WithComponent(actionExecutionComponentName)
	r.startupEvents = make(chan event.GenericEvent, 1024)

	return ctrl.NewControllerManagedBy(mgr).For(&actionv1.ActionExecution{}).WithOptions(controller.TypedOptions[ctrl.Request]{
		MaxConcurrentReconciles: 5,
	}).WithEventFilter(predicate.Funcs{
		CreateFunc: func(e event.TypedCreateEvent[client.Object]) bool {
			_, ok := e.Object.(*actionv1.ActionExecution)
			return ok
		},
		UpdateFunc: func(e event.TypedUpdateEvent[client.Object]) bool {
			// Allow updates so the webhook retry can be processed
			_, ok := e.ObjectNew.(*actionv1.ActionExecution)
			return ok
		},
		DeleteFunc: func(e event.TypedDeleteEvent[client.Object]) bool {
			return false
		},
	}).WatchesRawSource(source.Channel(r.startupEvents, &handler.EnqueueRequestForObject{})).Complete(r)
}

// Reconcile handles ActionExecution CRD reconciliation (mainly TTL cleanup)
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if r.ReconcileTracing != nil {
		var span trace.Span

		ctx, span = r.ReconcileTracing.StartSpan(ctx, "actionexecution.Reconcile", trace.WithSpanKind(trace.SpanKindInternal))
		defer r.ReconcileTracing.EndSpan(span)

		r.ReconcileTracing.SetSpanAttributes(span,
			attribute.String("actionexecution.name", req.Name),
			semconv.K8SNamespaceName(req.Namespace))
	}

	actionExec := &actionv1.ActionExecution{}
	if err := r.Get(ctx, req.NamespacedName, actionExec); err != nil {
		// The record is already gone
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if actionExec.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}

	// Restore the actual state from the Job
	if err := r.syncStateFromJob(ctx, actionExec); err != nil {
		if !errors.Is(err, aestatus.ErrConflict) {
			return ctrl.Result{}, err
		}
	}

	// Handle the webhook
	if result, err := r.handleWebhook(ctx, actionExec); err != nil {
		r.logger.ErrorwCtx(ctx, "", "Failed to handle webhook", "name", actionExec.Name, "error", err)

		// A one-off reconcile error must not be lost: without a requeue the delivery stalls until restart
		return r.retryOrFinalizeStuckDelivery(ctx, actionExec, err)
	} else if result != nil {
		return *result, nil
	}

	// Read the TTL configuration from the parent Action
	ttlConfig, err := r.getTTLConfig(ctx, actionExec)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("Failed reconcile for Action %s: %w", actionExec.Name, err)
	}

	now := r.clock()

	// Check MaxAge
	if ttlConfig.MaxAge > 0 {
		expirationTime := actionExec.CreationTimestamp.Add(ttlConfig.MaxAge)
		if now.After(expirationTime) && !isDeliveryUnfinalized(actionExec) && !isResultUnresolved(actionExec) {
			if err := r.Delete(ctx, actionExec); err != nil && !k8s_errors.IsNotFound(err) {
				return ctrl.Result{}, fmt.Errorf("failed to delete expired ActionExecution %s when reconcile: %w", actionExec.Name, err)
			}

			return ctrl.Result{}, nil
		}
	}

	return ctrl.Result{RequeueAfter: nextRequeue(now, actionExec.CreationTimestamp.Time, ttlConfig.MaxAge, isResultUnresolved(actionExec))}, nil
}

// syncStateFromJob restores the terminal ActionExecution status from the actual Kubernetes Job state
func (r *Reconciler) syncStateFromJob(ctx context.Context, actionExec *actionv1.ActionExecution) error {
	if actionExec.Status.Outcome != nil {
		return nil
	}

	jobName := executionJobName(actionExec)

	job := &batchv1.Job{}
	err := getCachedOrAPI(ctx, r.Client, r.APIClient, types.NamespacedName{
		Name:      jobName,
		Namespace: actionExec.Namespace,
	}, job)

	if err != nil {
		if k8s_errors.IsNotFound(err) {
			// The result is unknown: the Job was deleted before the terminal state was seen
			if actionExec.Status.State == actionv1.ExecutionUnknown {
				return nil
			}

			changed, patchErr := aestatus.Apply(ctx, r.APIClient, r.Client, actionExec, aestatus.Intent{
				Writer: aestatus.WriterReconcileUnknown,
				Mutate: func(exec *actionv1.ActionExecution) {
					// The outcome is already recorded
					if exec.Status.Outcome != nil {
						return
					}

					exec.Status.State = actionv1.ExecutionUnknown

					now := metav1.Now()
					exec.Status.DeletedAt = &now
				},
			})
			if patchErr != nil {
				return fmt.Errorf("failed to mark ActionExecution %s as Unknown: %w", actionExec.Name, patchErr)
			}

			// The record got its outcome between the read and the patch
			if !changed {
				return nil
			}

			r.observeUnknown("job_missing")

			r.logger.WarnwCtx(ctx, "", "Job not found, marking ActionExecution as Unknown", "name", actionExec.Name, "job", jobName)

			return nil
		}

		r.logger.ErrorwCtx(ctx, "", "Failed to get Job for state sync", "name", actionExec.Name, "job", jobName, "error", err)

		return nil
	}

	jobState := kube.GetJobStatus(job, "")
	if !kube.IsTerminalJobStatus(jobState) {
		// The Job is still active: leave the ActionExecution state alone
		return r.restoreAttemptNumber(ctx, actionExec, job.Status.Failed+1)
	}

	newState := resultStateForJobStatus(jobState)

	if newState == actionv1.ExecutionFailed {
		backoffLimit := int32(0)
		if job.Spec.BackoffLimit != nil {
			backoffLimit = *job.Spec.BackoffLimit
		}

		if !isFinalFailedJob(backoffLimit, job.Status.Failed) {
			// The retry budget is not exhausted: the result is not recorded
			newState = actionv1.ExecutionInProgress
		}
	}

	final := isResultState(newState)
	needsDeletedAt := newState == actionv1.ExecutionUnknown && actionExec.Status.DeletedAt == nil

	// Schedule an update only when there is something to change
	if newState == actionExec.Status.State && !final && !needsDeletedAt {
		return nil
	}

	attempts := kube.AttemptsJob(job, jobState)

	if _, err := aestatus.Apply(ctx, r.APIClient, r.Client, actionExec, aestatus.Intent{
		Writer: aestatus.WriterReconcileState,
		Mutate: func(exec *actionv1.ActionExecution) {
			// The outcome is already recorded
			if exec.Status.Outcome != nil {
				return
			}

			exec.Status.State = newState

			if newState == actionv1.ExecutionUnknown && exec.Status.DeletedAt == nil {
				now := metav1.Now()
				exec.Status.DeletedAt = &now
			}

			if final {
				exec.Status.Outcome = newExecutionOutcomeFromJob(job, jobState, actionExec.Spec.StartTime)
			}

			if actionExec.Status.AttemptNumber == nil || attempts > *actionExec.Status.AttemptNumber {
				actionExec.Status.AttemptNumber = ptr.To(attempts)
			}
		},
	}); err != nil {
		return fmt.Errorf("failed to sync ActionExecution %s state from Job: %w", actionExec.Name, err)
	}

	return nil
}

// restoreAttemptNumber sets the current attempt number when an active Job is restored
func (r *Reconciler) restoreAttemptNumber(ctx context.Context, actionExec *actionv1.ActionExecution, attempts int32) error {
	if attempts < 1 || actionExec.Status.AttemptNumber != nil {
		return nil
	}

	_, err := aestatus.Apply(ctx, r.APIClient, r.Client, actionExec, aestatus.Intent{
		Writer: aestatus.WriterReconcileAttempt,
		Mutate: func(exec *actionv1.ActionExecution) {
			if exec.Status.AttemptNumber != nil || exec.Status.State == "" || exec.Status.Outcome != nil {
				return
			}

			exec.Status.AttemptNumber = ptr.To(attempts)
		},
	})
	if err != nil {
		if errors.Is(err, aestatus.ErrConflict) {
			return nil
		}

		return fmt.Errorf("failed to restore ActionExecution %s attemptNumber: %w", actionExec.Name, err)
	}

	return nil
}

// clock is the reconcile time source
func (r *Reconciler) clock() time.Time {
	if r.now == nil {
		return time.Now()
	}

	return r.now()
}

// observeUnknown counts records without a recorded outcome
func (r *Reconciler) observeUnknown(reason string) {
	if r.Metrics == nil || r.Metrics.ActionExecutionUnknown == nil {
		return
	}

	r.Metrics.ActionExecutionUnknown.WithLabelValues(reason).Inc()
}

// executionJobName returns the name of the Job the result was restored from: spec.jobName, and
// for records that predate it, the ActionExecution name itself.
func executionJobName(actionExec *actionv1.ActionExecution) string {
	if actionExec.Spec.JobName != "" {
		return actionExec.Spec.JobName
	}

	return actionExec.Name
}

// isDeliveryUnfinalized reports that the webhook delivery is not finished yet
func isDeliveryUnfinalized(exec *actionv1.ActionExecution) bool {
	if exec.Status.Delivery == nil {
		return false
	}

	return exec.Status.Delivery.State == actionv1.DeliveryStatePending || exec.Status.Delivery.State == actionv1.DeliveryStateRetrying
}

// nextTTLRequeue computes when to return to the record for the retention check: no later than
// the expiry time (creationTimestamp + maxAge) and no rarer than ttlRecheckInterval
func nextTTLRequeue(now, created time.Time, maxAge time.Duration) time.Duration {
	if maxAge <= 0 {
		return ttlRecheckInterval
	}

	untilExpiry := created.Add(maxAge).Sub(now)
	if untilExpiry <= 0 {
		return ttlRecheckInterval
	}

	if requeue := untilExpiry + ttlRequeueSlack; requeue < ttlRecheckInterval {
		return requeue
	}

	return ttlRecheckInterval
}

// nextRequeue is when to return to the record: unfinished ones are checked more often (a bus
// event may be lost and the outcome would stay unknown for an hour); the rest follow retention
func nextRequeue(now, created time.Time, maxAge time.Duration, unresolved bool) time.Duration {
	requeue := nextTTLRequeue(now, created, maxAge)
	if !unresolved {
		return requeue
	}

	if fast := nextUnresolvedRequeue(now, created); fast < requeue {
		return fast
	}

	return requeue
}

// nextUnresolvedRequeue is the accelerated re-check of unfinished records: young ones are
// checked often (a lost event is likelier right after start), old ones at the regular interval
func nextUnresolvedRequeue(now, created time.Time) time.Duration {
	if now.Sub(created) < unresolvedRecheckMaxAge {
		return unresolvedRecheckInterval
	}

	return ttlRecheckInterval
}
