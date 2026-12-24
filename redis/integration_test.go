//go:build integration

package redisclient_test

import (
	"context"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	testutilredis "github.com/kretto-io/kretto/internal/testutil/redis"
	redisclient "github.com/kretto-io/kretto/redis"
	"github.com/kretto-io/kretto/system/observability"
)

const integrationTaskJSON = `{"id":"itest","type":"test-action","user_id":"u","payload":{"command":"echo"}}`

// setupIntegrationRedis starts a real Redis and creates a RedisClient with a queue of the given type.
func setupIntegrationRedis(t *testing.T, queueType string) (*redisclient.RedisClient, *testutil.RedisContainerEnv) {
	return setupIntegrationRedisWithStale(t, queueType, 0)
}

// setupIntegrationRedisWithStale is like setupIntegrationRedis but allows setting
// StaleIdleTimeout (0 = keep the default from DefaultRedisConfig).
func setupIntegrationRedisWithStale(t *testing.T, queueType string, staleIdleTimeout time.Duration) (*redisclient.RedisClient, *testutil.RedisContainerEnv) {
	t.Helper()

	ctx := context.Background()

	env := testutil.NewRedisContainerEnv(t)

	config := testutil.NewTestConfig(t)
	config.Setup()
	config.WithQueueType(queueType)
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
	if staleIdleTimeout > 0 {
		redisCfg.StaleIdleTimeout = staleIdleTimeout
	}
	config.WithRedis(redisCfg)

	actionProvider := testutil.NewTestActionProvider(config, nil)
	obsManager := observability.NewObservabilityManager(testutil.NewTestLogger(t))
	client, err := redisclient.NewRedisClient(ctx, obsManager.GetTracingService(), observability.NewMetricsManager(), testutil.NewTestLogManager(t))
	require.NoError(t, err)
	client.Init(actionProvider)

	t.Cleanup(func() {
		_ = client.Close()
	})

	testutilredis.WaitForPing(t, client, 30*time.Second)

	return client, env
}

// TestRedisIntegrationRoundTrip checks Enqueue → Dequeue on a real Redis
// for list and stream (the redis.UniversalClient seam).
//
// Route: taskJSON -> Enqueue -> Dequeue -> taskJSON
func TestRedisIntegrationRoundTrip(t *testing.T) {
	for _, queueType := range []string{"list", "stream"} {
		t.Run(queueType, func(t *testing.T) {
			ctx := context.Background()
			client, _ := setupIntegrationRedis(t, queueType)

			testutilredis.AssertQueueRoundTrip(t, ctx, client, []byte(integrationTaskJSON))
		})
	}
}

// TestRedisIntegrationCheckAllQueues checks CheckAllQueues on a real Redis
// (sequential EXISTS/TYPE instead of Pipeline): the happy path and the error on a wrong key type.
//
// Route: Enqueue (create the queues) -> CheckAllQueues -> ok;
//
//	SET the key as a string -> CheckAllQueues -> "existing queue ... expected ..."
func TestRedisIntegrationCheckAllQueues(t *testing.T) {
	for _, queueType := range []string{"list", "stream"} {
		t.Run(queueType, func(t *testing.T) {
			client, env := setupIntegrationRedis(t, queueType)

			raw := redis.NewClient(&redis.Options{Addr: env.Addr()})
			defer raw.Close()

			assertCheckAllQueues(t, client, raw, queueType)
		})
	}
}

// queueJobsKey returns the QueueJobs queue key name for the given queue type.
func queueJobsKey(queueType string) string {
	if queueType == "stream" {
		return conf.Config.Kubernetes.Namespace + ":streams:queued"
	}

	return conf.Config.Dispatcher.PrefixQueue + ":queued"
}

// TestRedisIntegrationStreamAck checks that AckFunc for stream deletes the message
// (XAck + XDel via Watch/TxPipelined in cleanupSource).
//
// Route: Enqueue -> Dequeue -> AckFunc -> GetQueueLength == 0
func TestRedisIntegrationStreamAck(t *testing.T) {
	ctx := context.Background()
	client, _ := setupIntegrationRedis(t, "stream")

	taskJSON := []byte(integrationTaskJSON)
	require.NoError(t, client.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON))

	msg, err := client.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, msg)
	require.Equal(t, taskJSON, msg.Data)

	require.NoError(t, msg.AckFunc())

	// After XAck + XDel the message is deleted from the stream
	length, err := client.GetQueueLength(ctx, redisclient.QueueJobs, "")
	require.NoError(t, err)
	require.Equal(t, int64(0), length)
}

// TestRedisIntegrationDLQ checks dead-letter queue processing on a real Redis:
// a valid message moves to the main queue, an invalid one stays in the DLQ.
//
// Route: EnqueueToDeadLetter(valid + invalid) -> ProcessDeadLetterQueueTransactional -> valid in main, invalid in DLQ
func TestRedisIntegrationDLQ(t *testing.T) {
	for _, queueType := range []string{"list", "stream"} {
		t.Run(queueType, func(t *testing.T) {
			client, _ := setupIntegrationRedis(t, queueType)
			assertDLQ(t, client)
		})
	}
}

// TestRedisIntegrationMoveTransactional checks moving messages between queues
// (MoveMessageTransactional + MoveAllMessagesTransactional) for list and stream:
// LMove (list) and XAdd + XAck/XDel (stream, cleanupSource).
//
// Route: Enqueue 3 to DelayJobs -> MoveMessageTransactional (1) -> MoveAllMessagesTransactional (2) -> QueueJobs = 3
func TestRedisIntegrationMoveTransactional(t *testing.T) {
	for _, queueType := range []string{"list", "stream"} {
		t.Run(queueType, func(t *testing.T) {
			client, _ := setupIntegrationRedis(t, queueType)
			assertMoveTransactional(t, client)
		})
	}
}

// TestRedisIntegrationNack checks returning a message to the queue via NackFunc
// for list (LMOVE back to the queue tail + attempt increment) and stream (XAdd with incremented
// attempts + XAck/XDel of the old one).
//
// Route: Enqueue -> Dequeue -> NackFunc -> Dequeue (the same data; for stream attempts+1)
func TestRedisIntegrationNack(t *testing.T) {
	for _, queueType := range []string{"list", "stream"} {
		t.Run(queueType, func(t *testing.T) {
			client, _ := setupIntegrationRedis(t, queueType)
			assertNack(t, client, queueType == "stream")
		})
	}
}

// TestRedisIntegrationAttemptsToDLQ checks that a message over the attempt limit
// (_attempts >= MaxAttemptsForMoveToDLQ) goes to the DLQ on Dequeue instead of to the worker.
//
// Route: XAdd with _attempts=3 -> Dequeue -> nil, main=0, DLQ=1
func TestRedisIntegrationAttemptsToDLQ(t *testing.T) {
	client, env := setupIntegrationRedis(t, "stream")

	raw := redis.NewClient(&redis.Options{Addr: env.Addr()})
	defer raw.Close()

	assertAttemptsToDLQ(t, client, raw)
}

// TestRedisIntegrationBusinessDedup checks business dedup on a real Redis:
// MarkBusinessProcessed / IsBusinessProcessed (SET with TTL + EXISTS).
//
// Route: IsBusinessProcessed (false) -> MarkBusinessProcessed -> IsBusinessProcessed (true), TTL > 0
func TestRedisIntegrationBusinessDedup(t *testing.T) {
	ctx := context.Background()
	client, env := setupIntegrationRedis(t, "list")

	assertBusinessDedup(t, client)

	// The TTL is set (StreamsTTLForHelpedKeys) — check only on a single Redis
	raw := redis.NewClient(&redis.Options{Addr: env.Addr()})
	defer raw.Close()

	ttl, err := raw.TTL(ctx, "business:processed:transfer-1").Result()
	require.NoError(t, err)
	require.Greater(t, ttl, time.Duration(0))
}

// TestRedisIntegrationStaleRedelivery checks re-delivery of a "stuck" (stale)
// message through the full Dequeue path on a real Redis: a message read by
// XReadGroup but not acknowledged (no AckFunc), after StaleIdleTimeout expires
// is delivered to the worker again with attempts incremented.
//
// Route: Enqueue -> Dequeue (pending, attempts=0, no Ack) -> sleep > timeout ->
//
//	Dequeue -> stale re-deliver (attempts=1) -> AckFunc -> cleanup
func TestRedisIntegrationStaleRedelivery(t *testing.T) {
	client, _ := setupIntegrationRedisWithStale(t, "stream", 100*time.Millisecond)
	assertStaleRedelivery(t, client)
}
