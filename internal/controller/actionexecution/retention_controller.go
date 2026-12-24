package actionexecution

import (
	"context"
	"sync"
	"time"

	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/ttlmap"
)

const (
	retentionControllerComponentName = "ae_retention_controller"

	// maxItemsRetentionInterval is how often the MaxItems cap is applied per Action
	maxItemsRetentionInterval = 30 * time.Second

	// retentionActionsCapacity caps the number of Actions in the throttling map
	retentionActionCapacity = 1024

	// retentionMinWait is the lower bound of the wait before the next pass
	retentionMinWait = 1 * time.Second
)

// RetentionReconciler runs the periodic MaxItems retention pass per Action
type RetentionReconciler struct {
	client.Client
	logger log.Logger

	now func() time.Time

	storeOnce sync.Once
	lastRun   *ttlmap.Map[string, time.Time]
}

// NewRetentionReconciler creates the periodic retention controller
func NewRetentionReconciler(c client.Client) *RetentionReconciler {
	return &RetentionReconciler{Client: c}
}

// SetupWithManager registers the controller with the manager
func (r *RetentionReconciler) SetupWithManager(mgr ctrl.Manager, logger log.Logger) error {
	r.logger = logger.WithComponent(retentionControllerComponentName)

	return ctrl.NewControllerManagedBy(mgr).For(&actionv1.Action{}).Named("action-retention").WithOptions(controller.TypedOptions[ctrl.Request]{
		MaxConcurrentReconciles: 1,
	}).Complete(r)
}

func (r *RetentionReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	action := &actionv1.Action{}

	if err := r.Get(ctx, req.NamespacedName, action); err != nil {
		if k8s_errors.IsNotFound(err) {
			r.forget(req.Name)

			return ctrl.Result{}, nil
		}

		r.logError(ctx, req.Name, err)

		return ctrl.Result{RequeueAfter: maxItemsRetentionInterval}, err
	}

	ttlConfig := applyGlobalTTLDefaults(extractTTLConfig(action))
	if ttlConfig.MaxItems <= 0 {
		r.forget(action.Name)

		return ctrl.Result{}, nil
	}

	now := r.clock()

	if wait := r.markPass(action.Name, now); wait > 0 {
		return ctrl.Result{RequeueAfter: wait}, nil
	}

	pending, err := enforceMaxItemsStrict(ctx, r.Client, action.Namespace, action.Name, ttlConfig.MaxItems)
	if err != nil {
		r.logError(ctx, action.Name, err)

		return ctrl.Result{RequeueAfter: maxItemsEvictionRequeue}, err
	}

	if pending > 0 {
		r.forget(action.Name)

		return ctrl.Result{RequeueAfter: maxItemsEvictionRequeue}, nil
	}

	return ctrl.Result{RequeueAfter: maxItemsRetentionInterval}, nil
}

// forget drops the marker so the follow-up batches do not wait for the window
func (r *RetentionReconciler) forget(actionName string) {
	r.markerStore().Delete(actionName)
}

// markerStore holds the pass markers: the value is when the pass ran
func (r *RetentionReconciler) markerStore() *ttlmap.Map[string, time.Time] {
	r.storeOnce.Do(func() {
		if r.lastRun == nil {
			r.lastRun = ttlmap.New[string, time.Time](ttlmap.Options[string, time.Time]{
				TTL:      maxItemsRetentionInterval,
				Capacity: retentionActionCapacity,
				Now:      r.clock,
			})
		}
	})

	return r.lastRun
}

// clock is the single time source of the controller
func (r *RetentionReconciler) clock() time.Time {
	if r.now == nil {
		return time.Now()
	}

	return r.now()
}

func (r *RetentionReconciler) logError(ctx context.Context, actionName string, err error) {
	if r.logger == nil {
		return
	}

	r.logger.ErrorwCtx(ctx, "", "Failed to apply maxItems retention", "action", actionName, "error", err)
}

// markPass records the start of a pass over an Action. 0 means "run the pass now"; a positive
// value is how long to wait until the throttling window ends
func (r *RetentionReconciler) markPass(actionName string, now time.Time) time.Duration {
	ranAt, alreadyRan := r.markerStore().LoadOrStore(actionName, now)
	if !alreadyRan {
		return 0
	}

	wait := maxItemsRetentionInterval - now.Sub(ranAt)
	if wait < retentionMinWait {
		return retentionMinWait
	}

	return wait
}
