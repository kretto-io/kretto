package actionexecution

import (
	"context"
	"fmt"
	"sort"
	"time"

	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
)

const (
	// maxItemsEvictionBatchSize caps how many records one reconcile may delete
	maxItemsEvictionBatchSize = 50

	// maxItemsEvictionRequeue is how soon to repeat the pass while the limit is exceeded
	maxItemsEvictionRequeue = 15 * time.Second
)

type ttlCacheEntry struct {
	MaxAge   time.Duration
	MaxItems int32
	Exists   bool // false when the Action is gone
}

// EnqueueAllActionExecutions handles every existing ActionExecution on startup
func (r *Reconciler) EnqueueAllActionExecutions(ctx context.Context) error {
	execList := &actionv1.ActionExecutionList{}
	if err := r.List(ctx, execList, client.InNamespace(conf.Config.Kubernetes.Namespace)); err != nil {
		return fmt.Errorf("failed to list existing ActionExecutions: %w", err)
	}

	// Sent in the background so startup is not blocked with many records
	go func() {
		for i := range execList.Items {
			select {
			case r.startupEvents <- event.GenericEvent{Object: &execList.Items[i]}:
			case <-ctx.Done():
				return
			}
		}
	}()

	return nil
}

// extractTTLConfig extracts the TTL configuration from an Action
func extractTTLConfig(action *actionv1.Action) ttlCacheEntry {
	entry := ttlCacheEntry{Exists: true}
	if action.Spec.Params != nil {
		entry.MaxAge = action.Spec.Params.TTL.MaxAge.Duration
		entry.MaxItems = action.Spec.Params.TTL.MaxItems
	}

	return entry
}

// applyGlobalTTLDefaults fills the global TTL defaults where the Action sets none
func applyGlobalTTLDefaults(entry ttlCacheEntry) ttlCacheEntry {
	if entry.MaxAge <= 0 {
		entry.MaxAge = conf.Config.Kubernetes.TTLActionExecutionMaxAge
	}

	if entry.MaxItems <= 0 {
		entry.MaxItems = int32(conf.Config.Kubernetes.TTLActionExecutionMaxItems)
	}

	return entry
}

// getTTLConfig reads the TTL configuration from the parent Action
func (r *Reconciler) getTTLConfig(ctx context.Context, exec *actionv1.ActionExecution) (ttlCacheEntry, error) {
	parentAction := &actionv1.Action{}
	if err := r.Get(ctx, types.NamespacedName{
		Name:      exec.Spec.ParentRef.Name,
		Namespace: exec.Namespace,
	}, parentAction); err != nil {
		if k8s_errors.IsNotFound(err) {
			// The Action is gone: use the global defaults
			return applyGlobalTTLDefaults(ttlCacheEntry{Exists: false}), nil
		}

		return ttlCacheEntry{}, fmt.Errorf("error when get TTL config: %w", err)
	}

	return applyGlobalTTLDefaults(extractTTLConfig(parentAction)), nil
}

// enforceMaxItemsStrict applies the MaxItems limit: records are sorted by age and the surplus,
// the oldest ones, is deleted in a bounded batch (maxItemsEvictionBatchSize); the rest is left to
// follow-up passes (see maxItemsEvictionRequeue in Reconcile). Only records whose result was
// delivered, or for which no delivery was created, count (see isUndeliveredResult)
func enforceMaxItemsStrict(ctx context.Context, c client.Client, namespace, actionName string, maxItems int32) (int, error) {
	// Read every ActionExecution of this Action
	execList := &actionv1.ActionExecutionList{}
	if err := c.List(ctx, execList, client.InNamespace(namespace),
		client.MatchingFields{"spec.parentRef.name": actionName},
	); err != nil {
		return 0, fmt.Errorf("failed to list ActionExecutions for action %s: %w", actionName, err)
	}

	// Keep the active ActionExecutions only (not being deleted)
	activeExecutions := make([]actionv1.ActionExecution, 0, len(execList.Items))
	for _, item := range execList.Items {
		if item.DeletionTimestamp == nil {
			if isUndeliveredResult(item) {
				continue
			}

			// No recorded result: the record is still in flight
			if isResultUnresolved(&item) {
				continue
			}

			activeExecutions = append(activeExecutions, item)
		}
	}

	// Nothing to do while the limit is not exceeded
	if len(activeExecutions) <= int(maxItems) {
		return 0, nil
	}

	// Sort by age (oldest first) and by name when the timestamps tie.
	// creationTimestamp has second granularity, so a burst (cron tick, parallel triggers) gives
	// several records the same time; without a tie-break the order would come from the cache walk
	// (random) and the eviction victim would change from pass to pass
	sort.Slice(activeExecutions, func(i, j int) bool {
		left, right := &activeExecutions[i], &activeExecutions[j]

		if !left.CreationTimestamp.Equal(&right.CreationTimestamp) {
			return left.CreationTimestamp.Before(&right.CreationTimestamp)
		}

		return left.Name < right.Name
	})

	// Delete the surplus in a bounded batch, oldest first
	excess := len(activeExecutions) - int(maxItems)

	toDelete := excess
	if toDelete > maxItemsEvictionBatchSize {
		toDelete = maxItemsEvictionBatchSize
	}

	for i := 0; i < toDelete; i++ {
		if err := c.Delete(ctx, &activeExecutions[i]); err != nil && !k8s_errors.IsNotFound(err) {
			return 0, fmt.Errorf("failed to delete oldest execution %s: %w", activeExecutions[i].Name, err)
		}
	}

	return excess - toDelete, nil
}

// isUndeliveredResult reports that the receiver has not acknowledged the result
func isUndeliveredResult(exec actionv1.ActionExecution) bool {
	if exec.Status.Delivery == nil {
		return false
	}

	return exec.Status.Delivery.State != actionv1.DeliveryStateDelivered
}

// isResultUnresolved reports that the execution result is not recorded yet
func isResultUnresolved(exec *actionv1.ActionExecution) bool {
	return exec.Status.Outcome == nil && exec.Status.DeletedAt == nil
}
