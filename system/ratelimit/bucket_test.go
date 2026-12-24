package ratelimit

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBucketStoreAllow checks the token bucket: the burst passes entirely, the next request
// is rejected with Retry-After, a neighbouring key is not affected.
func TestBucketStoreAllow(t *testing.T) {
	store := newBucketStore(1, 2, time.Minute)
	require.NotNil(t, store)

	ok, retryAfter := store.allow("ip:10.0.0.1")
	assert.True(t, ok)
	assert.Zero(t, retryAfter)

	ok, _ = store.allow("ip:10.0.0.1")
	assert.True(t, ok)

	ok, retryAfter = store.allow("ip:10.0.0.1")
	assert.False(t, ok)
	assert.GreaterOrEqual(t, retryAfter, time.Second)

	ok, _ = store.allow("ip:10.0.0.2")
	assert.True(t, ok, "one key's limit does not affect another")
}

// TestBucketStoreRefill checks token refill over time.
func TestBucketStoreRefill(t *testing.T) {
	store := newBucketStore(10, 1, time.Minute)

	now := time.Now()
	store.now = func() time.Time { return now }

	ok, _ := store.allow("ip:10.0.0.1")
	require.True(t, ok)

	ok, _ = store.allow("ip:10.0.0.1")
	require.False(t, ok)

	now = now.Add(time.Second)

	ok, _ = store.allow("ip:10.0.0.1")
	assert.True(t, ok, "within a second at 10 rps the token must come back")
}

// TestBucketStoreRejectedRequestsDoNotPunish checks that a series of rejections does not shift
// the window: a rejected request does not spend a token (the reservation is cancelled).
func TestBucketStoreRejectedRequestsDoNotPunish(t *testing.T) {
	store := newBucketStore(1, 1, time.Minute)

	now := time.Now()
	store.now = func() time.Time { return now }

	ok, _ := store.allow("ip:10.0.0.1")
	require.True(t, ok)

	for i := 0; i < 5; i++ {
		ok, _ = store.allow("ip:10.0.0.1")
		require.False(t, ok)
	}

	now = now.Add(time.Second)

	ok, _ = store.allow("ip:10.0.0.1")
	assert.True(t, ok)
}

// TestBucketStoreExpiresIdleKeys checks that a bucket idle longer than idleTTL
// is no longer counted: expiry is handled by ttlmap, there is no separate gc() anymore.
func TestBucketStoreExpiresIdleKeys(t *testing.T) {
	store := newBucketStore(1, 1, time.Minute)

	now := time.Now()
	store.now = func() time.Time { return now }

	store.allow("ip:10.0.0.1")
	require.Equal(t, 1, store.size())

	now = now.Add(2 * time.Minute)

	assert.Zero(t, store.size())
}

// TestBucketStoreDisabled checks degenerate cases: rps=0 disables the bucket,
// a nil store lets everything through.
func TestBucketStoreDisabled(t *testing.T) {
	assert.Nil(t, newBucketStore(0, 5, time.Minute))
	assert.Nil(t, newBucketStore(-1, 5, time.Minute))

	var nilStore *bucketStore

	ok, retryAfter := nilStore.allow("ip:10.0.0.1")
	assert.True(t, ok)
	assert.Zero(t, retryAfter)
	assert.Zero(t, nilStore.size())
}

// TestBucketStoreConcurrent checks for absence of races (run with -race).
func TestBucketStoreConcurrent(t *testing.T) {
	store := newBucketStore(1000, 10, time.Minute)

	var wg sync.WaitGroup

	for i := 0; i < 50; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for j := 0; j < 100; j++ {
				store.allow("ip:10.0.0.1")
			}
		}()
	}

	wg.Wait()

	assert.NotZero(t, store.size())
}
