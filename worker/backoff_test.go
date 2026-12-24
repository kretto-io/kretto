package worker

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestWorkerBackoffPolicy pins the worker backoff policy: exponential 2^n seconds with a cap
// workerMaxBackoff = 60 s. The cap defines the window the worker waits out without a pod restart
// (Sentinel failover 5–20 s), so it is part of the Redis availability policy.
//
// If you change the values — keep them consistent with the Redis availability policy.
func TestWorkerBackoffPolicy(t *testing.T) {
	assert.Equal(t, 60*time.Second, workerMaxBackoff,
		"worker backoff cap = 60 s")

	b := &backoff{maxDelay: workerMaxBackoff}

	// nextDelay() does not change attempts itself (the increment is in wait()), so the position is set explicitly
	for _, tc := range []struct {
		attempts int
		want     time.Duration
	}{
		{attempts: 0, want: 1 * time.Second},
		{attempts: 1, want: 2 * time.Second},
		{attempts: 2, want: 4 * time.Second},
		{attempts: 3, want: 8 * time.Second},
		{attempts: 5, want: 32 * time.Second},
		{attempts: 6, want: 60 * time.Second}, // 2^6 = 64 s hits the cap
		{attempts: 20, want: 60 * time.Second},
	} {
		b.attempts = tc.attempts

		assert.Equalf(t, tc.want, b.nextDelay(), "attempts=%d", tc.attempts)
	}
}
