package controller

import (
	"context"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// ActionExecutionsListerTTL is the TTL of the execution record snapshot for the metrics collectors
const ActionExecutionsListerTTL = 30 * time.Second

// ActionExecutionsLister is the shared TTL cache of the ActionExecution LIST
type ActionExecutionsLister struct {
	cache resourceCache[actionv1.ActionExecution]
}

// NewActionExecutionsLister creates the shared lister
func NewActionExecutionsLister(ttl time.Duration) *ActionExecutionsLister {
	if ttl <= 0 {
		ttl = ActionExecutionsListerTTL
	}

	return &ActionExecutionsLister{
		cache: newResourceCache[actionv1.ActionExecution](ttl),
	}
}

// List returns the execution records from the snapshot, refreshing it when the TTL expires
func (l *ActionExecutionsLister) List(ctx context.Context, c client.Client, namespace string) ([]actionv1.ActionExecution, error) {
	return l.cache.get(func() ([]actionv1.ActionExecution, error) {
		list := &actionv1.ActionExecutionList{}
		if err := c.List(ctx, list, client.InNamespace(namespace)); err != nil {
			return nil, err
		}

		return list.Items, nil
	})
}
