package redisclient

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRedisClient_Bootstrap_FailsWhenClosed checks that with Redis unreachable bootstrap
// returns an error classified as unreachable (the start decision and the HTTP status rely on it),
// and does not block.
//
// Route: client.Close -> Bootstrap -> error (Unreachable)
func TestRedisClient_Bootstrap_FailsWhenClosed(t *testing.T) {
	q, _ := setupTest(t)
	require.NoError(t, q.client.Close())

	err := q.Bootstrap(q.ctx)
	require.Error(t, err)
	assert.Equal(t, RedisUnreachable, Classify(err))
}

// TestRedisClient_WaitReady_CanceledByContext checks soft start: waiting for Redis
// is interrupted by application shutdown instead of hanging until the maximum backoff.
//
// Route: client.Close + ctx timeout -> WaitReady -> context.DeadlineExceeded
func TestRedisClient_WaitReady_CanceledByContext(t *testing.T) {
	q, _ := setupTest(t)
	require.NoError(t, q.client.Close())

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	started := time.Now()
	err := q.WaitReady(ctx)

	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(started), 5*time.Second, "waiting is interrupted by context, not waiting for backoff up to 60 s")
}

// TestRedisClient_WaitReady_Ready checks the normal soft start path: Redis is reachable and
// the queues are valid → WaitReady succeeds (workers start after it).
//
// Route: miniredis up + queues -> WaitReady -> nil
func TestRedisClient_WaitReady_Ready(t *testing.T) {
	q, _ := setupTest(t)

	prepareQueuesForBootstrap(t, q)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	require.NoError(t, q.WaitReady(ctx))
}

// prepareQueuesForBootstrap creates the queues checked by CheckAllQueues (called
// inside WaitReady) so the stand matches the test config.
func prepareQueuesForBootstrap(t *testing.T, q *RedisClient) {
	t.Helper()

	for _, queueType := range []string{QueueJobs, DeadLetterJobs} {
		name, err := getQueueOrStreamName(q.adapter.GetTypeClient(), queueType, "")
		require.NoError(t, err)
		require.NoError(t, q.client.LPush(q.ctx, name, "value").Err())
	}

	delayName, err := getQueueOrStreamName(q.adapter.GetTypeClient(), DelayJobs, "test-action")
	require.NoError(t, err)
	require.NoError(t, q.client.LPush(q.ctx, delayName, "value").Err())
}
