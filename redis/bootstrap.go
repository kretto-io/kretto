package redisclient

import (
	"context"
	"fmt"
	"time"
)

const (
	bootstrapBaseDelay = 1 * time.Second
	bootstrapMaxDelay  = 60 * time.Second
)

// Bootstrap performs the Redis-dependent init: connection check (PING), version,
// return of the stale messages
func (r *RedisClient) Bootstrap(ctx context.Context) error {
	if err := r.Ping(ctx); err != nil {
		return fmt.Errorf("failed to connect to Redis: %w", err)
	}

	version, err := r.getRedisVersion(ctx)
	if err != nil {
		r.logger.WarnwCtx(ctx, "", "Failed to get Redis version", "error", err)
	}

	r.logger.InfowCtx(ctx, "", "Redis connection established", "version", version, "address", r.addr, "db", r.db)

	r.requeueProcessing()

	return nil
}

// nextBootstrapDelay returns the next Redis wait delay: the current one doubled, capped at
// bootstrapMaxDelay. Extracted from WaitReady so a test can check the rule
// (TestBootstrapBackoffPolicy) and keep it in line with the Redis availability policy.
func nextBootstrapDelay(delay time.Duration) time.Duration {
	delay *= 2

	if delay > bootstrapMaxDelay {
		return bootstrapMaxDelay
	}

	return delay
}

// WaitReady waits until Redis is reachable AND the queues are valid
func (r *RedisClient) WaitReady(ctx context.Context) error {
	delay := bootstrapBaseDelay

	for {
		err := r.Bootstrap(ctx)
		if err == nil {
			err = r.CheckAllQueues()
		}

		if err == nil {
			return nil
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}

		r.logger.ErrorwCtx(ctx, "", "Redis is not ready, retry", "backoff", delay, "error", err)

		select {
		case <-ctx.Done():
			return ctx.Err()

		case <-time.After(delay):
		}

		delay = nextBootstrapDelay(delay)
	}
}
