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

// TestListQueue_AtLeastOnceAcrossCrash — regression test for task loss.
//
// The problem: the list queue was read via BRPOP (the message was deleted from the queue
// before processing), and AckFunc was a no-op. If the process died between dequeue and Job creation
// in k8s (kill -9, OOM, eviction), the task vanished without a trace: it is neither in the queue nor in the DLQ.
//
// Expected behavior (the RPOPLPUSH pattern: BLMOVE + processing list):
// the message lives in the processing list, and a normal service start returns it to the queue.
//
// Route: enqueue -> dequeue (crash: no Ack/Nack) -> service start -> dequeue -> the same task
func TestListQueue_AtLeastOnceAcrossCrash(t *testing.T) {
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

	actionProvider := testutil.NewTestActionProvider(config, nil)

	// Start #1 — the service runs, the worker reads the queue.
	client.Init(actionProvider)

	task := contracts.JobTask{
		ID:      "crash-task",
		Type:    "test-action",
		UserID:  "user1",
		Payload: json.RawMessage(`{"command":"echo"}`),
	}
	data, err := json.Marshal(task)
	require.NoError(t, err)

	require.NoError(t, client.Enqueue(ctx, QueueJobs, "", data))

	// The worker took the task, and the process crashed: Ack/Nack are not called.
	msg, err := client.Dequeue(ctx, QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, msg)
	assert.Equal(t, data, msg.Data)

	queueName, err := getQueueOrStreamName("list", QueueJobs, "")
	require.NoError(t, err)

	dlqName, err := getQueueOrStreamName("list", DeadLetterJobs, "")
	require.NoError(t, err)

	queueLen, err := env.RawClient.LLen(ctx, queueName).Result()
	require.NoError(t, err)

	dlqLen, err := env.RawClient.LLen(ctx, dlqName).Result()
	require.NoError(t, err)

	// Diagnostics: the task has left the queue and is held in the processing list
	// (with BRPOP it used to be stored nowhere — the task was lost without a trace).
	assert.Equal(t, int64(0), queueLen, "the task is not in the queue")
	assert.Equal(t, int64(0), dlqLen, "the task is not in the DLQ either")

	// Start #2 — "process restart": the normal start path (Init + Bootstrap) must return
	// the stuck task from the processing list.
	client.Init(actionProvider)
	require.NoError(t, client.Bootstrap(ctx))

	// at-least-once: the task must return to processing instead of vanishing.
	requeuedMsg, err := client.Dequeue(ctx, QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, requeuedMsg,
		"the task is lost: after the crash it did not return to the queue (list = at-most-once)")

	assert.Equal(t, data, requeuedMsg.Data)
}
