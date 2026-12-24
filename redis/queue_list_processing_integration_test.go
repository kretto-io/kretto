//go:build integration

package redisclient_test

import (
	"context"
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	redisclient "github.com/kretto-io/kretto/redis"
	"github.com/kretto-io/kretto/system/observability"
)

// listProcessingKey returns the processing list key of the main queue (list adapter):
// processingKeyFor(queue) = queue + ":processing".
func listProcessingKey() string {
	return conf.Config.Dispatcher.PrefixQueue + ":queued:processing"
}

// newListClientOnEnv creates a RedisClient over an already running Redis.
// Models a process restart: a new client + the normal start (Init + Bootstrap) that returns
// tasks stuck in the processing list after a crash to the queue.
func newListClientOnEnv(t *testing.T, env *testutil.RedisContainerEnv) *redisclient.RedisClient {
	t.Helper()

	ctx := context.Background()

	config := testutil.NewTestConfig(t)
	config.Setup()
	config.WithQueueType("list")
	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "test-action"},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{Enabled: true, Limit: 5},
			},
		},
	})

	redisCfg := testutil.DefaultRedisConfig()
	redisCfg.Host = env.Host
	redisCfg.Port = env.Port
	config.WithRedis(redisCfg)

	obsManager := observability.NewObservabilityManager(testutil.NewTestLogger(t))

	client, err := redisclient.NewRedisClient(ctx, obsManager.GetTracingService(), observability.NewMetricsManager(), testutil.NewTestLogManager(t))
	require.NoError(t, err)

	client.Init(testutil.NewTestActionProvider(config, nil))
	require.NoError(t, client.Bootstrap(ctx))

	t.Cleanup(func() { _ = client.Close() })

	return client
}

// rawListClient creates a "raw" client to the same Redis (for inspecting the processing key).
func rawListClient(t *testing.T, env *testutil.RedisContainerEnv) *redis.Client {
	t.Helper()

	raw := redis.NewClient(&redis.Options{Addr: env.Addr()})
	t.Cleanup(func() { _ = raw.Close() })

	return raw
}

// TestListProcessingIntegration_AtLeastOnceAcrossCrash checks at-least-once for list
// on a real Redis: a task taken from the queue and not acknowledged (process crash)
// returns to the queue on the next start.
//
// Route: enqueue -> dequeue (crash: no Ack) -> new client + Bootstrap -> dequeue -> the same task
func TestListProcessingIntegration_AtLeastOnceAcrossCrash(t *testing.T) {
	ctx := context.Background()

	client1, env := setupIntegrationRedis(t, "list")
	raw := rawListClient(t, env)

	taskJSON := []byte(integrationTaskJSON)

	require.NoError(t, client1.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON))

	msg, err := client1.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, msg)
	require.Equal(t, taskJSON, msg.Data)

	// The task is "in processing": the queue is empty, but the message is not lost.
	queueLen, err := client1.GetQueueLength(ctx, redisclient.QueueJobs, "")
	require.NoError(t, err)
	assert.Equal(t, int64(0), queueLen, "the task must not stay in the queue")

	processingLen, err := raw.LLen(ctx, listProcessingKey()).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), processingLen, "the task must be in the processing list")

	// Crash: Ack/Nack are not called (kill -9/OOM). A new process returns the task on start.
	client2 := newListClientOnEnv(t, env)

	requeuedMsg, err := client2.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, requeuedMsg, "the task is lost: it did not return to the queue after restart")
	assert.Equal(t, taskJSON, requeuedMsg.Data)

	processingLen, err = raw.LLen(ctx, listProcessingKey()).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), processingLen, "the task is in processing again")

	require.NoError(t, requeuedMsg.AckFunc())

	processingLen, err = raw.LLen(ctx, listProcessingKey()).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), processingLen, "Ack must remove the task from the processing list")
}

// TestListProcessingIntegration_RequeueKeepsFifo checks that returning stuck tasks
// preserves FIFO order and creates no duplicates.
//
// Route: enqueue x2 -> dequeue x2 (crash) -> restart -> FIFO preserved, exactly 2 tasks
func TestListProcessingIntegration_RequeueKeepsFifo(t *testing.T) {
	ctx := context.Background()

	first := []byte(`{"id":"itest-1","type":"test-action","user_id":"u","payload":{"command":"echo 1"}}`)
	second := []byte(`{"id":"itest-2","type":"test-action","user_id":"u","payload":{"command":"echo 2"}}`)

	client1, env := setupIntegrationRedis(t, "list")
	raw := rawListClient(t, env)

	require.NoError(t, client1.Enqueue(ctx, redisclient.QueueJobs, "", first))
	require.NoError(t, client1.Enqueue(ctx, redisclient.QueueJobs, "", second))

	msg1, err := client1.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, msg1)
	assert.Equal(t, first, msg1.Data, "the oldest task is read first")

	msg2, err := client1.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, msg2)
	assert.Equal(t, second, msg2.Data)

	processingLen, err := raw.LLen(ctx, listProcessingKey()).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(2), processingLen)

	// Restart: both tasks return, the order is preserved.
	client2 := newListClientOnEnv(t, env)

	requeued1, err := client2.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, requeued1)
	assert.Equal(t, first, requeued1.Data)

	requeued2, err := client2.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, requeued2)
	assert.Equal(t, second, requeued2.Data)

	queueLen, err := client2.GetQueueLength(ctx, redisclient.QueueJobs, "")
	require.NoError(t, err)
	assert.Equal(t, int64(0), queueLen, "there must be no duplicates: the queue is empty")

	require.NoError(t, requeued1.AckFunc())
	require.NoError(t, requeued2.AckFunc())

	processingLen, err = raw.LLen(ctx, listProcessingKey()).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), processingLen)
}
