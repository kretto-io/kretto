package controller

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	batchv1 "k8s.io/api/batch/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/health"
	"github.com/kretto-io/kretto/system/lifecycle"
	"github.com/kretto-io/kretto/system/observability"
)

const (
	// kubeCronJobComponentName is the component name in the health manager
	kubeCronJobComponentName = "k8s_controller_cronjob"
	cronJobFinalizer         = "kretto/cronjob-cleanup"

	// cronJobControllerName is the controller name in the manager
	cronJobControllerName = "k8s-cronjob"

	// cronJobNamePrefix: the CronJob name is built from the Action name: cronjob-<action>
	cronJobNamePrefix = "cronjob-"
)

// CronJobReconciler drives CronJobs to the state described in the Action
type CronJobReconciler struct {
	clientset kubernetes.Interface
	actions   contracts.ActionReader

	logger  log.Logger
	tracing *observability.SpanHelper

	ownerOnce     sync.Once
	ownerResolver *operatorOwnerResolver

	ready atomic.Bool
}

// NewCronJobReconciler assembles the CronJob reconciler
func NewCronJobReconciler(clientset kubernetes.Interface, actions contracts.ActionReader, tracingService *observability.TracingService, logger log.Logger) *CronJobReconciler {
	return &CronJobReconciler{
		clientset: clientset,
		actions:   actions,
		tracing:   observability.NewSpanHelper(tracingService, kubeCronJobComponentName, observability.TracingAlways),
		logger:    logger.WithComponent(kubeCronJobComponentName),
	}
}

// SetupCronJobController registers the CronJob controller with the manager
func SetupCronJobController(mgr ctrl.Manager, clientset kubernetes.Interface, actions contracts.ActionReader, tracingService *observability.TracingService, logger log.Logger) (*CronJobReconciler, error) {
	reconciler := NewCronJobReconciler(clientset, actions, tracingService, logger)

	if err := reconciler.SetupWithManager(mgr); err != nil {
		return nil, err
	}

	return reconciler, nil
}

// SetupWithManager registers the watches
func (r *CronJobReconciler) SetupWithManager(mgr manager.Manager) error {
	err := ctrl.NewControllerManagedBy(mgr).
		Named(cronJobControllerName).
		For(&batchv1.CronJob{}, builder.WithPredicates(cronJobOwnedPredicate())).
		Watches(&actionv1.Action{}, handler.EnqueueRequestsFromMapFunc(actionToCronJob)).
		WithOptions(controller.Options{NeedLeaderElection: ptr.To(true)}).
		Complete(r)

	if err != nil {
		return fmt.Errorf("unable to create cronjob controller: %w", err)
	}

	return mgr.Add(lifecycle.LeaderFunc(func(ctx context.Context) error {
		healthManager := health.GetHealthManager()
		if healthManager != nil {
			if err := healthManager.RegisterComponent(r); err != nil {
				r.logger.ErrorwCtx(ctx, "", "Failed to register cronjob controller in health manager", "error", err)
			}
		}

		if !mgr.GetCache().WaitForCacheSync(ctx) {
			r.logger.WarnwCtx(ctx, "", "CronJob cache sync interrupted by shutdown")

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

// cronJobOwnedPredicate lets only the CronJobs of our service through
func cronJobOwnedPredicate() predicate.Predicate {
	return predicate.NewPredicateFuncs(func(obj client.Object) bool {
		cronJob, ok := obj.(*batchv1.CronJob)
		if !ok {
			return false
		}

		return kube.IsOwner(cronJob.Labels)
	})
}

// actionToCronJob maps an Action to a request for its CronJob (cronjob-<action>)
func actionToCronJob(_ context.Context, obj client.Object) []reconcile.Request {
	action, ok := obj.(*actionv1.Action)
	if !ok {
		return nil
	}

	return []reconcile.Request{{
		NamespacedName: types.NamespacedName{
			Namespace: action.Namespace,
			Name:      cronJobNamePrefix + action.Name,
		},
	}}
}

// Reconcile handles one CronJob: the key is always namespace/cronjob-<action>
func (r *CronJobReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	key := req.NamespacedName.Namespace + "/" + req.NamespacedName.Name

	if err := r.ensureCronJob(ctx, key); err != nil {
		r.logger.ErrorwCtx(ctx, "", "Failed to reconcile cronjob", "name", key, "error", err)

		return reconcile.Result{}, err
	}

	return reconcile.Result{}, nil
}

// ownerResolverInstance creates the owner resolver once
func (r *CronJobReconciler) ownerResolverInstance(cs kubernetes.Interface) *operatorOwnerResolver {
	r.ownerOnce.Do(func() {
		r.ownerResolver = newOperatorOwnerResolver(cs, conf.Config.Kubernetes.Namespace, r.logger)
	})

	return r.ownerResolver
}

// getDesiredCronJob returns the reference CronJob by name (cronjob-<action>)
func (r *CronJobReconciler) getDesiredCronJob(ctx context.Context, name string) (*batchv1.CronJob, error) {
	actionName := strings.TrimPrefix(name, cronJobNamePrefix)

	action, err := r.actions.GetAction(ctx, actionName)
	if err != nil {
		if k8s_errors.IsNotFound(err) {
			return nil, nil
		}

		return nil, fmt.Errorf("failed to get action %s: %w", actionName, err)
	}

	if action.Spec.Cron == nil || action.Spec.Cron.Schedule == "" {
		return nil, nil
	}

	ownerReference, _ := r.ownerResolverInstance(r.clientset).Resolve(ctx)

	cronJob, err := kube.PrepareCronJob(ctx, action.Name, action.Spec, ownerReference)
	if err != nil {
		return nil, fmt.Errorf("failed to prepare cronjob for action %s: %w", action.Name, err)
	}

	return cronJob, nil
}

// ensureCronJob drives one CronJob to the reference state of the configuration
func (r *CronJobReconciler) ensureCronJob(ctx context.Context, key string) error {
	_, name, err := splitCronJobKey(key)
	if err != nil {
		return err
	}

	ctx, span := r.tracing.StartSpan(ctx, "Kubernetes reconcile cronjob", trace.WithSpanKind(trace.SpanKindInternal))
	defer r.tracing.EndSpan(span)
	r.tracing.SetSpanAttributes(span,
		semconv.K8SCronJobName(name),
		semconv.K8SNamespaceName(conf.Config.Kubernetes.Namespace))

	// Read the reference CronJob configuration
	desiredCronJob, err := r.getDesiredCronJob(ctx, name)
	if err != nil {
		return fmt.Errorf("failed to get desired cronjob config for %s: %w", name, err)
	}

	// Read the enabled status of this action
	actionName := strings.TrimPrefix(name, cronJobNamePrefix)

	actionConfig, err := r.actions.GetAction(ctx, actionName)
	if err != nil {
		if k8s_errors.IsNotFound(err) {
			return r.deleteCronJob(ctx, name)
		}

		return fmt.Errorf("error when get action: %w", err)
	}

	// Decide the desired Suspend state
	desiredSuspend := false
	if actionConfig.Spec.Params != nil {
		desiredSuspend = !actionConfig.Spec.Params.Enabled
	}

	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		currentCronJob, err := r.getCurrentCronJob(ctx, name)
		if err != nil {
			return fmt.Errorf("failed to get current cronjob %s: %w", name, err)
		}

		// No such CronJob in the configuration means it must not exist
		if desiredCronJob == nil {
			if currentCronJob == nil {
				r.logger.DebugwCtx(ctx, "", "CronJob already deleted, skipping", "name", name)

				return nil
			}
			r.logger.WarnwCtx(ctx, "", "CronJob not found in metadata config, ensuring deletion", "name", name)

			return r.deleteCronJob(ctx, name)
		}

		// When the CronJob does not exist, create it
		if currentCronJob == nil {
			desiredCronJob.Name = name
			desiredCronJob.Namespace = conf.Config.Kubernetes.Namespace
			desiredCronJob.Spec.Suspend = &desiredSuspend

			_, err = r.clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Create(ctx, desiredCronJob, metav1.CreateOptions{})
			if err != nil {
				return fmt.Errorf("failed to create cronjob %s: %w", name, err)
			}
			r.logger.InfowCtx(ctx, "", "CronJob created successfully", "name", name)

			return nil
		}

		// Check whether the suspend state changed
		currentSuspend := false
		if currentCronJob.Spec.Suspend != nil {
			currentSuspend = *currentCronJob.Spec.Suspend
		}
		suspendChanged := currentSuspend != desiredSuspend

		updatedCronJob := currentCronJob.DeepCopy()
		updatedCronJob.Spec = desiredCronJob.Spec
		updatedCronJob.Spec.Suspend = &desiredSuspend

		_, err = r.clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Update(ctx, updatedCronJob, metav1.UpdateOptions{})
		if err != nil {
			return fmt.Errorf("failed to update cronjob %s: %w", name, err)
		}

		if suspendChanged {
			if desiredSuspend {
				r.logger.InfowCtx(ctx, "", "CronJob suspended because action disabled", "name", name)
			} else {
				r.logger.InfowCtx(ctx, "", "CronJob resumed because action enabled", "name", name)
			}
		}

		return nil
	})
}

// deleteCronJob deletes the CronJob from the cluster (dropping a finalizer if one is left)
func (r *CronJobReconciler) deleteCronJob(ctx context.Context, name string) error {
	cronJob, err := r.getCurrentCronJob(ctx, name)
	if err != nil {
		return err
	}

	if cronJob != nil {
		// Drop our finalizer
		newFinalizers := make([]string, 0, len(cronJob.Finalizers))
		for _, f := range cronJob.Finalizers {
			if f != cronJobFinalizer {
				newFinalizers = append(newFinalizers, f)
			}
		}

		if len(newFinalizers) != len(cronJob.Finalizers) {
			cronJob.Finalizers = newFinalizers

			if _, err = r.clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Update(ctx, cronJob, metav1.UpdateOptions{}); err != nil {
				return fmt.Errorf("failed to remove finalizer from cronjob %s: %w", name, err)
			}
		}
	}

	if err = r.clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Delete(ctx, name, metav1.DeleteOptions{}); err != nil {
		if k8s_errors.IsNotFound(err) {
			return nil
		}

		return fmt.Errorf("failed to delete cronjob %s: %w", name, err)
	}

	r.logger.InfowCtx(ctx, "", "CronJob deleted successfully", "name", name)

	return nil
}

// getCurrentCronJob reads the current CronJob from the cluster
func (r *CronJobReconciler) getCurrentCronJob(ctx context.Context, name string) (*batchv1.CronJob, error) {
	cronJob, err := r.clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if k8s_errors.IsNotFound(err) {
			return nil, nil
		}

		return nil, err
	}

	return cronJob, nil
}

// Name returns the component name used by the health checks
func (r *CronJobReconciler) Name() string {
	return kubeCronJobComponentName
}

// CheckHealth checks the component health
func (r *CronJobReconciler) CheckHealth(ctx context.Context) health.Status {
	if !r.ready.Load() {
		return health.StatusUnhealthy
	}

	return health.StatusHealthy
}

// splitCronJobKey parses the namespace/name key
func splitCronJobKey(key string) (string, string, error) {
	namespace, name, ok := strings.Cut(key, "/")
	if !ok || namespace == "" || name == "" {
		return "", "", fmt.Errorf("invalid key %s: expected namespace/name", key)
	}

	return namespace, name, nil
}
