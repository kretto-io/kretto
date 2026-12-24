package ratelimit

import (
	"math"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/kretto-io/kretto/system/ttlmap"
)

// bucketStore holds the token buckets per key (client IP)
type bucketStore struct {
	mu      sync.Mutex
	buckets *ttlmap.Map[string, bucketEntry]

	rps   rate.Limit
	burst int
	now   func() time.Time
}

type bucketEntry struct {
	limiter *rate.Limiter
}

func newBucketStore(rps float64, burst int, idleTTL time.Duration) *bucketStore {
	if rps <= 0 {
		return nil
	}

	if burst < 1 {
		burst = DefaultBurst
	}

	if idleTTL <= 0 {
		idleTTL = defaultIdleTTL
	}

	b := &bucketStore{
		rps:   rate.Limit(rps),
		burst: burst,
		now:   time.Now,
	}

	b.buckets = ttlmap.New[string, bucketEntry](ttlmap.Options[string, bucketEntry]{
		TTL:      idleTTL,
		Capacity: storeCapacity,
		Now: func() time.Time {
			return b.now()
		},
	})

	return b
}

// allow reports whether the request is allowed for the key and how long to wait
func (b *bucketStore) allow(key string) (bool, time.Duration) {
	if b == nil {
		return true, 0
	}

	now := b.now()

	b.mu.Lock()
	entry, ok := b.buckets.Get(key)
	if !ok {
		entry = bucketEntry{limiter: rate.NewLimiter(b.rps, b.burst)}
	}
	b.buckets.Set(key, entry)
	b.mu.Unlock()

	reservation := entry.limiter.ReserveN(now, 1)
	if !reservation.OK() {
		return false, retryAfterCell(time.Second)
	}

	if delay := reservation.DelayFrom(now); delay > 0 {
		reservation.CancelAt(now)

		return false, retryAfterCell(delay)
	}

	return true, 0
}

// size is the number of active buckets
func (b *bucketStore) size() int {
	if b == nil {
		return 0
	}

	return b.buckets.Len()
}

// retryAfterCeil rounds the pause up to whole seconds (minimum 1), the Retry-After format
func retryAfterCell(d time.Duration) time.Duration {
	seconds := math.Ceil(d.Seconds())
	if seconds < 1 {
		seconds = 1
	}

	return time.Duration(seconds) * time.Second
}
