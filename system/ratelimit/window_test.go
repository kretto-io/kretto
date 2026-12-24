package ratelimit

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWindowStoreThreshold checks the window threshold: the first attempts-1 failures do not reject,
// the attempts-th one rejects, and repeated attempts do not shift the unblock time.
func TestWindowStoreThreshold(t *testing.T) {
	store := newWindowStore(3, 5*time.Minute, time.Hour)

	now := time.Now()
	store.now = func() time.Time { return now }

	blocked, retryAfter := store.failed("user:ivanov")
	assert.False(t, blocked)
	assert.Zero(t, retryAfter)

	blocked, _ = store.failed("user:ivanov")
	assert.False(t, blocked)

	blocked, retryAfter = store.failed("user:ivanov")
	assert.True(t, blocked, "the 3rd failure exhausts the window")
	assert.Equal(t, 5*time.Minute, retryAfter)

	// Repeated attempts do not extend the rejection: the window moves only with time
	now = now.Add(time.Minute)
	blocked, retryAfter = store.failed("user:ivanov")
	assert.True(t, blocked)
	assert.Equal(t, 4*time.Minute, retryAfter)
}

// TestWindowStoreSliding checks that attempts that left the window are not counted.
func TestWindowStoreSliding(t *testing.T) {
	store := newWindowStore(2, time.Minute, time.Hour)

	now := time.Now()
	store.now = func() time.Time { return now }

	store.failed("user:ivanov")
	now = now.Add(30 * time.Second)
	store.failed("user:ivanov")

	blocked, _ := store.blocked("user:ivanov")
	require.True(t, blocked)

	now = now.Add(31 * time.Second) // the first attempt left the window

	blocked, _ = store.blocked("user:ivanov")
	assert.False(t, blocked, "after old attempts leave the window, attempts are counted again")
}

// TestWindowStoreReset checks resetting the window (a successful login by username).
func TestWindowStoreReset(t *testing.T) {
	store := newWindowStore(2, time.Minute, time.Hour)

	store.failed("user:ivanov")
	store.failed("user:ivanov")

	blocked, _ := store.blocked("user:ivanov")
	require.True(t, blocked)

	store.reset("user:ivanov")

	blocked, _ = store.blocked("user:ivanov")
	assert.False(t, blocked, "reset clears the window")
	assert.Zero(t, store.size())
}

// TestWindowStoreKeysIndependent checks key independence.
func TestWindowStoreKeysIndependent(t *testing.T) {
	store := newWindowStore(1, time.Minute, time.Hour)

	store.failed("user:ivanov")

	assert.True(t, mustBlocked(t, store, "user:ivanov"))
	assert.False(t, mustBlocked(t, store, "user:petrov"), "another key is not affected")
}

// TestWindowStoreExpiresIdleKeys checks that a key idle longer than idleTTL
// is no longer counted: expiry is handled by ttlmap, there is no separate gc() anymore.
func TestWindowStoreExpiresIdleKeys(t *testing.T) {
	store := newWindowStore(2, time.Minute, time.Minute)

	now := time.Now()
	store.now = func() time.Time { return now }

	store.failed("user:ivanov")
	require.Equal(t, 1, store.size())

	now = now.Add(2 * time.Minute)

	assert.Zero(t, store.size())
}

// TestWindowStoreNilSafe checks nil store safety.
func TestWindowStoreNilSafe(t *testing.T) {
	var store *windowStore

	blocked, retryAfter := store.failed("user:ivanov")
	assert.False(t, blocked)
	assert.Zero(t, retryAfter)

	blocked, retryAfter = store.blocked("user:ivanov")
	assert.False(t, blocked)
	assert.Zero(t, retryAfter)

	store.reset("user:ivanov")

	assert.Zero(t, store.size())
}

// TestWindowStoreConcurrent checks for absence of races (run with -race).
func TestWindowStoreConcurrent(t *testing.T) {
	store := newWindowStore(1000, time.Minute, time.Hour)

	var wg sync.WaitGroup

	for i := 0; i < 20; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for j := 0; j < 50; j++ {
				store.failed("user:ivanov")
				store.blocked("user:ivanov")
				store.reset("user:petrov")
			}
		}()
	}

	wg.Wait()

	assert.NotZero(t, store.size())
}

func mustBlocked(t *testing.T, store *windowStore, key string) bool {
	t.Helper()

	blocked, _ := store.blocked(key)

	return blocked
}

// TestWindowStoreBlockedRefreshesIdleTTL checks that the "blocked?" check
// counts as activity and extends idleTTL. Otherwise the entry expires under an active
// brute force, the counter is reset, and the attacker gets new attempts.
//
// Route: failed(t0) -> +40s blocked() -> +30s (t0+70s) -> the key is still alive with idleTTL=1m
func TestWindowStoreBlockedRefreshesIdleTTL(t *testing.T) {
	store := newWindowStore(2, time.Minute, time.Minute)

	now := time.Now()
	store.now = func() time.Time { return now }

	store.failed("user:ivanov")
	require.Equal(t, 1, store.size())

	now = now.Add(40 * time.Second)
	store.blocked("user:ivanov")

	now = now.Add(30 * time.Second) // t0+70s: without the extension the key would have expired already

	assert.Equal(t, 1, store.size(), "an access must extend idleTTL")
}
