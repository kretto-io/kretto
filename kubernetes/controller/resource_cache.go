package controller

import (
	"sync"
	"time"
)

// resourceCache is a TTL snapshot of the k8s resource list for the metrics collectors
type resourceCache[T any] struct {
	mu       sync.Mutex
	ttl      time.Duration
	cachedAt time.Time
	items    []T
}

func newResourceCache[T any](ttl time.Duration) resourceCache[T] {
	return resourceCache[T]{ttl: ttl}
}

// get returns the snapshot, refreshing it when the TTL expires. On a fetch error the snapshot
// is neither overwritten nor marked fresh, so the next call retries the request.
func (c *resourceCache[T]) get(fetch func() ([]T, error)) ([]T, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if !c.cachedAt.IsZero() && time.Since(c.cachedAt) < c.ttl {
		return c.items, nil
	}

	listed, err := fetch()
	if err != nil {
		return nil, err
	}

	c.items = listed
	c.cachedAt = time.Now()

	return listed, nil
}
