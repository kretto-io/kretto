package actionexecution

import (
	"context"

	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// getCachedOrAPI reads the object from the manager cache and, on NotFound, verifies through APIReader
func getCachedOrAPI[T client.Object](ctx context.Context, cache client.Reader, api client.Reader, key client.ObjectKey, obj T) error {
	err := cache.Get(ctx, key, obj)
	if err == nil || !k8s_errors.IsNotFound(err) {
		return err
	}

	return api.Get(ctx, key, obj)
}
