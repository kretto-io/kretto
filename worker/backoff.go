package worker

import (
	"context"
	"math"
	"time"
)

type backoff struct {
	attempts int

	maxDelay time.Duration
}

const (
	// workerMaxBackoff caps the exponential worker backoff (2^n seconds, no more). The value is
	// part of the Redis availability policy (a 5–20 s failover window is survived without a pod
	// restart): keep it in line with TestWorkerBackoffPolicy.
	workerMaxBackoff = 60 * time.Second
)

func (b *backoff) nextDelay() time.Duration {
	delay := time.Duration(math.Pow(2, float64(b.attempts))) * time.Second
	if delay > b.maxDelay {
		delay = b.maxDelay
	}

	return delay
}

func (b *backoff) wait(ctx context.Context, delay time.Duration) {
	select {
	case <-ctx.Done():
		return

	case <-time.After(delay):
		b.attempts++
		return
	}
}

func (b *backoff) reset() {
	b.attempts = 0
}
