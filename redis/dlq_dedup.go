package redisclient

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/kretto-io/kretto/internal/contracts"
)

const (
	// dlqDedupLockSuffix — suffix of the task dedup lock key (`<dlq>:dedup-lock:<task.id>`)
	dlqDedupLockSuffix = ":dedup-lock:"
	// dlqDedupLockTTL — lock TTL: insures against a crash between SET NX and release; it is not dedup state
	dlqDedupLockTTL = 5 * time.Second
	// dlqDedupWait — how long to wait for the lock owner to finish the write (or the window expires → write without the lock)
	dlqDedupWait = 250 * time.Millisecond
	// dlqDedupPoll — record polling step while waiting
	dlqDedupPoll = 20 * time.Millisecond
)

// dlqDedupLockKey returns the dedup lock key of a specific task
func dlqDedupLockKey(queue, taskID string) string {
	return queue + dlqDedupLockSuffix + taskID
}

// acquireDLQDedupLock takes the task lock (SET … NX PX)
func acquireDLQDedupLock(ctx context.Context, client redis.UniversalClient, key, token string) (bool, error) {
	ok, err := client.SetNX(ctx, key, token, dlqDedupLockTTL).Result()
	if err != nil {
		return false, fmt.Errorf("SETNX %s: %w", key, err)
	}

	return ok, nil
}

// releaseDLQDedupLock releases the lock only when it is still ours (GET == token); on error the lock expires by TTL
func releaseDLQDedupLock(ctx context.Context, client redis.UniversalClient, key, token string) {
	val, err := client.Get(ctx, key).Result()
	if err != nil || val != token {
		return
	}

	_ = client.Del(ctx, key).Err()
}

// enqueueDeadLetterDedup — the DLQ dedup flow shared by list and stream (the record id = task.id)
func enqueueDeadLetterDedup(ctx context.Context, client redis.UniversalClient, queue, taskID string, appendRecord func() error, exists func(ctx context.Context, taskID string) (bool, error), warn func()) (bool, error) {
	checkExists := func() (bool, error) {
		return exists(ctx, taskID)
	}

	found, err := checkExists()
	if err != nil {
		return false, err
	}

	if found {
		return false, nil
	}

	lockKey := dlqDedupLockKey(queue, taskID)
	token := contracts.NewTaskID()

	acquired, err := acquireDLQDedupLock(ctx, client, lockKey, token)
	if err != nil {
		return false, err
	}

	if acquired {
		defer releaseDLQDedupLock(ctx, client, lockKey, token)

		if found, err = checkExists(); err != nil {
			return false, err
		}

		if found {
			return false, nil
		}

		if err := appendRecord(); err != nil {
			return false, err
		}

		return true, nil
	}

	if waitDLQDedup(ctx, taskID, exists) {
		return false, nil
	}

	if warn != nil {
		warn()
	}

	if err := appendRecord(); err != nil {
		return false, err
	}

	return true, nil
}

// waitDLQDedup waits for the task DLQ record while the lock is held by another call
func waitDLQDedup(ctx context.Context, taskID string, exists func(context.Context, string) (bool, error)) bool {
	deadline := time.Now().Add(dlqDedupWait)

	for {
		found, err := exists(ctx, taskID)
		if err == nil && found {
			return true
		}

		if time.Now().After(deadline) {
			return false
		}

		select {
		case <-ctx.Done():
			return false

		case <-time.After(dlqDedupPoll):
		}
	}
}
