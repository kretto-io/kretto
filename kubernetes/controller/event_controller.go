package controller

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/cache"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/statusengine"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/health"
	"github.com/kretto-io/kretto/system/lifecycle"
	"github.com/kretto-io/kretto/system/observability"
	"github.com/kretto-io/kretto/system/ttlmap"
)

const (
	kubeEventComponentName = "k8s_controller_event"

	failedCreateReason = "FailedCreate"

	// eventControllerName is the controller name in the manager
	eventControllerName = "k8s-event-failedcreate"

	// eventReportTTL is how long a processed event UID is remembered
	eventReportTTL = 30 * time.Minute

	// eventReportCapacity caps the deduplication memory
	eventReportCapacity = 4096
)

// EventReconciler turns events describing a pod creation failure (FailedCreate, a missing
// ServiceAccount for example) into the JobFailedCreate status
type EventReconciler struct {
	// client reads objects from the manager cache
	client client.Client

	// apiReader reads the Job straight from the apiserver
	apiReader client.Reader

	engine  *statusengine.Engine
	tracing *observability.SpanHelper
	logger  log.Logger

	reported *ttlmap.Map[string, struct{}]

	ready atomic.Bool
}

// NewEventReconciler assembles the FailedCreate event reconciler
func NewEventReconciler(client client.Client, apiReader client.Reader, engine *statusengine.Engine, tracingService *observability.TracingService, logger log.Logger) *EventReconciler {
	return &EventReconciler{
		client:    client,
		apiReader: apiReader,
		engine:    engine,
		tracing:   observability.NewSpanHelper(tracingService, kubeEventComponentName, observability.TracingOnlyWithParent),
		logger:    logger.WithComponent(kubeEventComponentName),
		reported:  ttlmap.New[string, struct{}](ttlmap.Options[string, struct{}]{TTL: eventReportTTL, Capacity: eventReportCapacity}),
	}
}

// SetupEventController registers the event controller with the manager
func SetupEventController(mgr ctrl.Manager, engine *statusengine.Engine, tracingService *observability.TracingService, logger log.Logger) (*EventReconciler, error) {
	reconciler := NewEventReconciler(mgr.GetClient(), mgr.GetAPIReader(), engine, tracingService, logger)

	if err := reconciler.SetupWithManager(mgr); err != nil {
		return nil, err
	}

	return reconciler, nil
}

// SetupWithManager registers the controller
func (r *EventReconciler) SetupWithManager(mgr manager.Manager) error {
	err := ctrl.NewControllerManagedBy(mgr).
		Named(eventControllerName).
		For(&corev1.Event{}, builder.WithPredicates(failedCreatePredicate())).
		WithOptions(controller.Options{NeedLeaderElection: ptr.To(true)}).
		Complete(r)
	if err != nil {
		return fmt.Errorf("unable to create event controller: %w", err)
	}

	// Readiness is announced after the cache sync and by the leader only
	return mgr.Add(lifecycle.LeaderFunc(func(ctx context.Context) error {
		healthManager := health.GetHealthManager()
		if healthManager != nil {
			if err := healthManager.RegisterComponent(r); err != nil {
				r.logger.ErrorwCtx(ctx, "", "Failed to register event controller in health manager", "error", err)
			}
		}

		informer, err := mgr.GetCache().GetInformer(ctx, &corev1.Event{})
		if err != nil {
			r.logger.ErrorwCtx(ctx, "", "Failed to get events informer", "error", err)

			return nil
		}

		if !cache.WaitForCacheSync(ctx.Done(), informer.HasSynced) {
			r.logger.WarnwCtx(ctx, "", "Events cache sync interrupted by shutdown")

			return nil
		}

		r.ready.Store(true)

		if healthManager != nil {
			healthManager.SetReady(r.Name())
		}

		<-ctx.Done()

		return nil
	}))
}

// Reconcile handles one event: FailedCreate for a Job of our service becomes the
// JobFailedCreate status. Everything else (foreign objects, terminal Jobs, repeated delivery)
// is ignored silently
func (r *EventReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	var event corev1.Event

	if err := r.client.Get(ctx, req.NamespacedName, &event); err != nil {
		if k8s_errors.IsNotFound(err) {
			return reconcile.Result{}, nil
		}

		return reconcile.Result{}, fmt.Errorf("error fetching event %s: %w", req.NamespacedName, err)
	}

	if !isFailedCreateEvent(&event) {
		return reconcile.Result{}, nil
	}

	// Deduplication: the count of an aggregated event grows while its UID stays stable
	uid := string(event.UID)
	_, alreadyReported := r.reported.Get(uid)

	if alreadyReported {
		return reconcile.Result{}, nil
	}

	var job batchv1.Job
	if err := r.apiReader.Get(ctx, types.NamespacedName{Namespace: event.Namespace, Name: event.InvolvedObject.Name}, &job); err != nil {
		// The Job may be gone: not an event handling error
		if k8s_errors.IsNotFound(err) {
			return reconcile.Result{}, nil
		}

		return reconcile.Result{}, fmt.Errorf("failed to get job %s: %w", event.InvolvedObject.Name, err)
	}

	if !kube.IsOwner(job.Labels) {
		return reconcile.Result{}, nil
	}

	// Stale FailedCreate events (an informer restart re-reads old Events, for example) must
	// not change the status of a finished Job.
	switch kube.GetJobStatus(&job, "") {
	case kube.JobSucceeded, kube.JobFailed, kube.JobFailedDeadline, kube.JobFailedInfra, kube.JobDeleted, kube.JobDeletedTTL:
		return reconcile.Result{}, nil
	}

	cronJobName, _ := kube.IsOwnedByCronJob(&job)

	parentCtx := observability.ExtractTracingFields(ctx, job.Annotations)

	obs := statusengine.Observation{
		Key:         job.Namespace + "/" + job.Name,
		Source:      statusengine.SourceEvent,
		EventType:   contracts.EventTypeUpdate,
		Name:        job.Name,
		TaskID:      job.Labels["job_id"],
		JobType:     job.Labels["job_type"],
		Replaced:    job.Annotations[kube.ReplaceByManualRunAnnotation] == "true",
		CronJobName: cronJobName,
		StartTime:   job.CreationTimestamp.Time,
		TraceState:  observability.ExtractTraceState(parentCtx),
		Event:       &event,
	}

	change := r.engine.Observe(obs)

	if change != nil {
		_, span := r.tracing.StartSpan(parentCtx, "kubernetes event: failed_create", trace.WithSpanKind(trace.SpanKindConsumer))
		defer r.tracing.EndSpan(span)

		if span != nil {
			r.tracing.SetSpanAttributes(span,
				semconv.K8SJobName(job.Name),
				semconv.K8SNamespaceName(job.Namespace),
				attribute.String("job.status", string(kube.JobFailedCreate)),
				attribute.String("event.reason", event.Reason),
				attribute.String("event.category", change.NewReason),
			)
			r.tracing.RecordError(span, errors.New(change.NewReason))
		}
	}

	r.reported.Set(uid, struct{}{})

	r.logger.WarnwCtx(ctx, "", "Detected pod creation failure for job", "job", job.Name, "reason", event.Reason, "message", event.Message)

	return reconcile.Result{}, nil
}

// failedCreatePredicate drops the events that cannot affect the Job status
func failedCreatePredicate() predicate.Predicate {
	return predicate.NewPredicateFuncs(func(obj client.Object) bool {
		event, ok := obj.(*corev1.Event)

		return ok && isFailedCreateEvent(event)
	})
}

// isFailedCreateEvent reports whether the Event is a relevant FailedCreate for a Job
func isFailedCreateEvent(event *corev1.Event) bool {
	return event != nil && event.Reason == failedCreateReason && event.InvolvedObject.Kind == "Job"
}

// Name returns the component name used by the health checks
func (r *EventReconciler) Name() string {
	return kubeEventComponentName
}

// CheckHealth checks the component health
func (r *EventReconciler) CheckHealth(ctx context.Context) health.Status {
	if !r.ready.Load() {
		return health.StatusUnhealthy
	}

	return health.StatusHealthy
}
