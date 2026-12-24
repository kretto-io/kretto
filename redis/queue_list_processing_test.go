package redisclient

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	"github.com/kretto-io/kretto/system/observability"
)

// listProcessingTaskBytes builds a test task for the processing list tests.
func listProcessingTaskBytes(id string) []byte {
	task := contracts.JobTask{
		ID:      id,
		Type:    "test-action",
		UserID:  "user1",
		Payload: json.RawMessage(`{"command":"echo"}`),
	}

	data, _ := json.Marshal(task)

	return data
}

// TestListQueueAdapter_DequeueMovesToProcessing checks that Dequeue does not delete the message
// but moves it atomically to the processing list (at-least-once), and that AckFunc removes it from there.
//
// Route: enqueue -> dequeue -> main=0, processing=1 -> AckFunc -> processing=0
func TestListQueueAdapter_DequeueMovesToProcessing(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)
	ctx := context.Background()

	queue, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	processing := processingKeyFor(queue)
	data := listProcessingTaskBytes("task-1")

	require.NoError(t, client.Enqueue(ctx, QueueJobs, queue, "", data))

	msg, err := client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	require.NotNil(t, msg)
	assert.Equal(t, data, msg.Data)

	queueLen, err := rdb.LLen(ctx, queue).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), queueLen, "the message must not stay in the queue")

	processingLen, err := rdb.LLen(ctx, processing).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), processingLen, "the message must be in the processing list")

	require.NoError(t, msg.AckFunc())

	processingLen, err = rdb.LLen(ctx, processing).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), processingLen, "Ack must remove the message from the processing list")
}

// TestListQueueAdapter_NackReturnsToQueueFromProcessing checks that NackFunc returns
// the message from the processing list to the queue tail (FIFO is preserved).
//
// Route: enqueue -> dequeue -> NackFunc -> main=1 (the same payload), processing=0
func TestListQueueAdapter_NackReturnsToQueueFromProcessing(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)
	ctx := context.Background()

	queue, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	data := listProcessingTaskBytes("task-1")

	require.NoError(t, client.Enqueue(ctx, QueueJobs, queue, "", data))

	msg, err := client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	require.NotNil(t, msg)

	require.NoError(t, msg.NackFunc())

	queueLen, err := rdb.LLen(ctx, queue).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), queueLen, "Nack must return the message to the queue")

	processingLen, err := rdb.LLen(ctx, processingKeyFor(queue)).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), processingLen, "the processing list must become empty")

	// The same message is in the queue (returned to the tail).
	restored, err := rdb.RPop(ctx, queue).Result()
	require.NoError(t, err)
	assert.Equal(t, string(data), restored)
}

// TestListQueueAdapter_RequeueProcessingAfterCrash checks recovery after a crash:
// messages from the processing list return to the queue, FIFO is preserved.
//
// Route: enqueue x2 -> dequeue x2 (crash: no Ack) -> RequeueProcessing=2 -> main=2, processing=0, FIFO
func TestListQueueAdapter_RequeueProcessingAfterCrash(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)
	ctx := context.Background()

	requeuer, ok := client.(ProcessingRequeuer)
	require.True(t, ok, "the list adapter must implement ProcessingRequeuer")

	queue, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	first := listProcessingTaskBytes("task-1")
	second := listProcessingTaskBytes("task-2")

	require.NoError(t, client.Enqueue(ctx, QueueJobs, queue, "", first))
	require.NoError(t, client.Enqueue(ctx, QueueJobs, queue, "", second))

	msg1, err := client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	require.NotNil(t, msg1)
	assert.Equal(t, first, msg1.Data)

	msg2, err := client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	require.NotNil(t, msg2)
	assert.Equal(t, second, msg2.Data)

	// "Process restart": return the stuck messages to the queue.
	requeued, err := requeuer.RequeueProcessing(ctx, queue)
	require.NoError(t, err)
	assert.Equal(t, int64(2), requeued)

	queueLen, err := rdb.LLen(ctx, queue).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(2), queueLen)

	processingLen, err := rdb.LLen(ctx, processingKeyFor(queue)).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), processingLen)

	// FIFO is preserved: the oldest message is read first.
	next, err := client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	require.NotNil(t, next)
	assert.Equal(t, first, next.Data)
}

// TestListQueueAdapter_RequeueProcessingEmpty checks that an empty processing list is not an error.
//
// Route: RequeueProcessing on an empty processing -> 0, nil
func TestListQueueAdapter_RequeueProcessingEmpty(t *testing.T) {
	client, _, _ := setupListAdapterTest(t)
	ctx := context.Background()

	requeuer, ok := client.(ProcessingRequeuer)
	require.True(t, ok)

	queue, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	requeued, err := requeuer.RequeueProcessing(ctx, queue)
	require.NoError(t, err)
	assert.Equal(t, int64(0), requeued)
}

// TestRedisClient_BootstrapRequeuesProcessing checks the recovery wiring: a normal service start
// (Init + Bootstrap) returns to the queue a task stuck in the processing list.
//
// Route: LPush to processing -> Init + Bootstrap -> main=1, processing=0
func TestRedisClient_BootstrapRequeuesProcessing(t *testing.T) {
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
	t.Cleanup(config.Cleanup)

	env := testutil.NewMiniredisEnv(t)

	obsManager := observability.NewObservabilityManager(testutil.NewTestLogger(t))

	client, err := NewRedisClient(ctx, obsManager.GetTracingService(), observability.NewMetricsManager(), testutil.NewTestLogManager(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	queue, err := getQueueOrStreamName("list", QueueJobs, "")
	require.NoError(t, err)

	data := listProcessingTaskBytes("task-1")
	require.NoError(t, env.RawClient.LPush(ctx, processingKeyFor(queue), data).Err())

	client.Init(testutil.NewTestActionProvider(config, nil))
	require.NoError(t, client.Bootstrap(ctx))

	queueLen, err := env.RawClient.LLen(ctx, queue).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), queueLen, "the stuck task must return to the queue")

	processingLen, err := env.RawClient.LLen(ctx, processingKeyFor(queue)).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), processingLen)
}
