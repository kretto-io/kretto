//go:build integration

package redisclient_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/testutil"
	testutilredis "github.com/kretto-io/kretto/internal/testutil/redis"
	redisclient "github.com/kretto-io/kretto/redis"
)

// testutilredis.StartControlledRedis / testutilredis.NewRedisClientOnAddr — shared helpers:
// a container with a pinned host port (the address does not change on stop/start) and a client on that address
// built the normal way (Init without network).

// TestRedisAvailabilityFlapIntegration checks the reaction to Redis disappearing and returning:
// live → RedisServing, stopped container → RedisUnreachable (including classification
// of an operation error), started again → RedisServing. Runtime degradation is built on this:
// the pod does not crash or leave ready, and the API responds 503 by the error bucket.
//
// Route: container stop/start -> AvailabilityState / Classify
func TestRedisAvailabilityFlapIntegration(t *testing.T) {
	ctx := context.Background()

	container, host, port := testutilredis.StartControlledRedis(t, nil)
	client := testutilredis.NewRedisClientOnAddr(t, host, port, "")

	testutilredis.WaitForPing(t, client, 60*time.Second)
	assert.Equal(t, redisclient.RedisServing, client.AvailabilityState(ctx), "a live Redis serves")

	require.NoError(t, container.Stop(ctx, nil))

	assert.Eventually(t, func() bool {
		return client.AvailabilityState(ctx) == redisclient.RedisUnreachable
	}, 60*time.Second, 500*time.Millisecond, "a stopped Redis must be classified as unreachable")

	err := client.Enqueue(ctx, redisclient.QueueJobs, "", []byte(`{"id":"itest-flap","type":"test-action","user_id":"u","payload":{"command":"echo"}}`))
	require.Error(t, err)
	assert.Equal(t, redisclient.RedisUnreachable, redisclient.Classify(err),
		"an operation error on unreachable Redis must fall into the \"no response\" bucket (503)")

	require.NoError(t, container.Start(ctx))

	testutilredis.WaitForPing(t, client, 60*time.Second)
	assert.Equal(t, redisclient.RedisServing, client.AvailabilityState(ctx), "the returned Redis serves again")
}

// TestRedisMisconfiguredIntegration checks the distinction between "Redis is down" and "it does not let us in":
// with wrong credentials bootstrap fails with the RedisMisconfigured bucket — this is configuration
// (fail fast at startup when Redis is required, 500 in the API), not "unreachability" (503/degradation).
//
// Route: Redis with requirepass + wrong password -> Bootstrap -> Classify == RedisMisconfigured
func TestRedisMisconfiguredIntegration(t *testing.T) {
	ctx := context.Background()

	_, host, port := testutilredis.StartControlledRedis(t, []string{"redis-server", "--requirepass", "secret"})

	// Control: the right password — serves
	okClient := testutilredis.NewRedisClientOnAddr(t, host, port, "secret")

	testutilredis.WaitForPing(t, okClient, 60*time.Second)
	require.NoError(t, okClient.Bootstrap(ctx))
	assert.Equal(t, redisclient.RedisServing, okClient.AvailabilityState(ctx))

	// Wrong password — an access denial, not unreachability
	badClient := testutilredis.NewRedisClientOnAddr(t, host, port, "wrong")

	err := badClient.Bootstrap(ctx)
	require.Error(t, err)
	assert.Equal(t, redisclient.RedisMisconfigured, redisclient.Classify(err))
	assert.Equal(t, redisclient.RedisMisconfigured, badClient.AvailabilityState(ctx),
		"an access denial must not look like \"Redis is unreachable\"")
}

// TestBootstrapRequeueExactlyOnceIntegration checks a normal start after a "crash":
// Bootstrap returns stuck messages from the processing list to the main queue, and
// a repeated call before the workers start creates no duplicates (list = at-least-once).
//
// Route: Enqueue×2 + Dequeue×2 -> Init + Bootstrap×2 -> exactly 2 messages in the queue
func TestBootstrapRequeueExactlyOnceIntegration(t *testing.T) {
	ctx := context.Background()

	env := testutil.NewRedisContainerEnv(t)
	client := testutilredis.NewRedisClientOnAddr(t, env.Host, env.Port, "")

	testutilredis.WaitForPing(t, client, 60*time.Second)

	first := []byte(`{"id":"itest-requeue-1","type":"test-action","user_id":"u","payload":{"command":"echo"}}`)
	second := []byte(`{"id":"itest-requeue-2","type":"test-action","user_id":"u","payload":{"command":"echo"}}`)

	require.NoError(t, client.Enqueue(ctx, redisclient.QueueJobs, "", first))
	require.NoError(t, client.Enqueue(ctx, redisclient.QueueJobs, "", second))

	// The worker took both tasks and "crashed": they are in the processing list, Ack/Nack are not called
	for i := 0; i < 2; i++ {
		msg, err := client.Dequeue(ctx, redisclient.QueueJobs)
		require.NoError(t, err)
		require.NotNil(t, msg)
	}

	require.NoError(t, client.Bootstrap(ctx))
	require.NoError(t, client.Bootstrap(ctx), "a repeated Bootstrap before the workers start is a no-op")

	length, err := client.GetQueueLength(ctx, redisclient.QueueJobs, "")
	require.NoError(t, err)
	require.Equal(t, int64(2), length, "both tasks returned to the queue exactly once")

	got := make([]string, 0, 2)

	for i := 0; i < 2; i++ {
		msg, err := client.Dequeue(ctx, redisclient.QueueJobs)
		require.NoError(t, err)
		require.NotNil(t, msg)

		got = append(got, string(msg.Data))
	}

	assert.ElementsMatch(t, []string{string(first), string(second)}, got)
}
