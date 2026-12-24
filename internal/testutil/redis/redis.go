package testutilredis

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	redisclient "github.com/kretto-io/kretto/redis"
	"github.com/kretto-io/kretto/system/observability"
)

type TestRedis struct {
	Server *miniredis.Miniredis

	Client *redisclient.RedisClient

	RawClient *redis.Client
}

func NewTestRedis(t *testing.T, ctx context.Context, actionProvider contracts.ActionProvider) *TestRedis {
	t.Helper()

	env := testutil.NewMiniredisEnv(t)

	obsManager := observability.NewObservabilityManager(testutil.NewTestLogger(t))

	client, err := redisclient.NewRedisClient(ctx, obsManager.GetTracingService(), observability.NewMetricsManager(), testutil.NewTestLogManager(t))
	if err != nil {
		t.Fatalf("failed to create Redis client: %v", err)
	}
	client.Init(actionProvider)

	tr := &TestRedis{
		Server:    env.Server,
		Client:    client,
		RawClient: env.RawClient,
	}

	t.Cleanup(func() {
		tr.Close()
	})

	return tr
}

// Close releases the TestRedis resources. The Client (the full RedisClient) is NOT closed
// here: it belongs to the worker manager, which closes it in Manager.stop()
func (tr *TestRedis) Close() {
	tr.Server.Close()
}

// WaitForPing waits until the RedisClient starts answering Ping. It is used when starting
// Sentinel and after a failover
func WaitForPing(t *testing.T, client *redisclient.RedisClient, timeout time.Duration) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		if err := client.Ping(ctx); err == nil {
			return
		}

		select {
		case <-ctx.Done():
			t.Fatalf("Redis did not respond to Ping within %v", timeout)

		case <-ticker.C:
		}
	}
}

// WaitForReady waits for the miniredis TestRedis environment to be ready
func (tr *TestRedis) WaitForReady(t *testing.T, timeout time.Duration) {
	t.Helper()

	WaitForPing(t, tr.Client, timeout)
}

// AssertQueueRoundTrip checks Enqueue → Dequeue for either queue type (list/stream)
func AssertQueueRoundTrip(t *testing.T, ctx context.Context, client *redisclient.RedisClient, taskJSON []byte) {
	t.Helper()

	require.NoError(t, client.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON))

	msg, err := client.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, msg)
	assert.Equal(t, taskJSON, msg.Data)
}

// XAddToStream adds a message straight into a Redis Stream with the given fields. It serves
// the tests of specific scenarios (deduplication by _transfer_id, for example)
func (tr *TestRedis) XAddToStream(ctx context.Context, stream string, values map[string]interface{}) (string, error) {
	return tr.RawClient.XAdd(ctx, &redis.XAddArgs{
		Stream: stream,
		Values: values,
	}).Result()
}

// XAddTaskToQueue adds a task to the stream queue with every required metadata field. Extra
// fields (including _transfer_id) may be set freely
func (tr *TestRedis) XAddTaskToQueue(ctx context.Context, queueType, stream, action string, taskData []byte, extraFields map[string]interface{}) (string, error) {
	values := map[string]interface{}{
		"data":         string(taskData),
		"_queue_type":  queueType,
		"_action":      action,
		"_enqueued_at": time.Now().Unix(),
		"_attempts":    0,
	}

	for k, v := range extraFields {
		values[k] = v
	}

	return tr.XAddToStream(ctx, stream, values)
}
