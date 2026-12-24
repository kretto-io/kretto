package redisclient

// Attempts accounting tests for the list queue.
// The attempts counter lives in the <queue>:attempts hash: Nack increments it,
// Ack / DLQ move / admin operations clear it, and Dequeue moves the task
// to the DLQ when the attempt limit is exhausted (it used to return forever).

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
)

// listKeysForAttempts returns the main queue, attempts hash and DLQ keys
func listKeysForAttempts(t *testing.T, client contracts.QueueClient) (queue, attempts, dlq string) {
	t.Helper()

	queue, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	dlq, err = getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	return queue, attemptsKeyFor(queue), dlq
}

// nackTimes runs count cycles of "take from the queue → return via Nack"
// and checks that the attempts counter grows from 0 to count-1
func nackTimes(t *testing.T, ctx context.Context, client contracts.QueueClient, queue string, count int) {
	t.Helper()

	for i := 0; i < count; i++ {
		msg, err := client.Dequeue(ctx, QueueJobs, queue)
		require.NoError(t, err)
		require.NotNil(t, msg, "attempt %d: the message must be in the queue", i+1)
		require.Equal(t, i, msg.Metadata.Attempts, "attempt %d: attempts before Nack", i+1)
		require.NoError(t, msg.NackFunc())
	}
}

// TestListQueueAdapter_AttemptsMoveToDLQAfterLimit — the key attempts-limit test.
// After MaxAttemptsForMoveToDLQ failed attempts the task goes to the DLQ with the reason,
// clears the counter and is no longer delivered to the worker. Returning from the DLQ gives a fresh budget.
//
// Route: enqueue -> (dequeue -> nack) x N -> dequeue = nil, DLQ = 1, attempts = 0 -> MoveDLQMessagesByID -> dequeue (attempts = 0)
func TestListQueueAdapter_AttemptsMoveToDLQAfterLimit(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)
	ctx := context.Background()

	queue, attemptsKey, dlq := listKeysForAttempts(t, client)
	limit := conf.Config.Redis.MaxAttemptsForMoveToDLQ
	data := listProcessingTaskBytes("attempts-task")

	require.NoError(t, client.Enqueue(ctx, QueueJobs, queue, "", data))

	nackTimes(t, ctx, client, queue, limit)

	// Limit exhausted: the message moves to the DLQ and is not delivered to the worker
	msg, err := client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	assert.Nil(t, msg, "after the attempts are exhausted the message must not reach the worker")

	queueLen, err := rdb.LLen(ctx, queue).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), queueLen)

	processingLen, err := rdb.LLen(ctx, processingKeyFor(queue)).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), processingLen, "the task must not hang in the processing list")

	attemptsLen, err := rdb.HLen(ctx, attemptsKey).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), attemptsLen, "the counter must be cleared on the DLQ move")

	dlqLen, err := rdb.LLen(ctx, dlq).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), dlqLen)

	dlqRaw, err := rdb.LIndex(ctx, dlq, 0).Result()
	require.NoError(t, err)

	var dlqTask contracts.JobDeadLetterTask
	require.NoError(t, json.Unmarshal([]byte(dlqRaw), &dlqTask))
	assert.Contains(t, dlqTask.Error, "attempts exhausted")
	assert.Equal(t, string(contracts.DeadLetterReasonAttemptsExhausted), dlqTask.Reason,
		"the DLQ reason must be a machine code: attempts_exhausted (otherwise the IS gets the wrong verdict)")

	taskMap, ok := dlqTask.Task.(map[string]interface{})
	require.True(t, ok, "the DLQ record must hold the original task")
	assert.Equal(t, "attempts-task", taskMap["id"])

	// Return from the DLQ: the task gets a fresh attempt budget
	moved, skipped, err := client.MoveDLQMessagesByID(ctx, dlq, queue, []string{dlqTask.ID})
	require.NoError(t, err)
	assert.Empty(t, skipped)
	assert.Equal(t, int64(1), moved)

	back, err := client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	require.NotNil(t, back, "the task must return to the queue from the DLQ")
	assert.Equal(t, 0, back.Metadata.Attempts, "after returning from the DLQ the attempt budget starts from zero")
	assert.Contains(t, string(back.Data), "attempts-task")

	require.NoError(t, back.AckFunc())
}

// TestListQueueAdapter_AttemptsCounterIncrementsOnNack checks that Nack increments
// the task attempts counter: both in Redis and in Metadata.Attempts on the next Dequeue.
//
// Route: enqueue -> dequeue (0) -> nack -> dequeue (1) -> nack -> dequeue (2)
func TestListQueueAdapter_AttemptsCounterIncrementsOnNack(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)
	ctx := context.Background()

	queue, attemptsKey, _ := listKeysForAttempts(t, client)
	data := listProcessingTaskBytes("counter-task")

	require.NoError(t, client.Enqueue(ctx, QueueJobs, queue, "", data))

	for want := 1; want <= 2; want++ {
		msg, err := client.Dequeue(ctx, QueueJobs, queue)
		require.NoError(t, err)
		require.NotNil(t, msg)
		require.Equal(t, want-1, msg.Metadata.Attempts)

		require.NoError(t, msg.NackFunc())

		stored, err := rdb.HGet(ctx, attemptsKey, msg.ID).Int()
		require.NoError(t, err)
		assert.Equal(t, want, stored, "the counter in Redis after Nack")
	}

	msg, err := client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	require.NotNil(t, msg)
	assert.Equal(t, 2, msg.Metadata.Attempts)

	require.NoError(t, msg.AckFunc())
}

// TestListQueueAdapter_AckResetsAttempts checks that successful processing resets the counter:
// the same task enqueued again starts from zero.
//
// Route: nack (1) -> dequeue -> Ack -> enqueue -> dequeue (0)
func TestListQueueAdapter_AckResetsAttempts(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)
	ctx := context.Background()

	queue, attemptsKey, _ := listKeysForAttempts(t, client)
	data := listProcessingTaskBytes("ack-task")

	require.NoError(t, client.Enqueue(ctx, QueueJobs, queue, "", data))

	msg, err := client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	require.NotNil(t, msg)
	require.NoError(t, msg.NackFunc())

	msg, err = client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	require.NotNil(t, msg)
	require.Equal(t, 1, msg.Metadata.Attempts)
	require.NoError(t, msg.AckFunc())

	attemptsLen, err := rdb.HLen(ctx, attemptsKey).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), attemptsLen, "Ack must clear the counter")

	require.NoError(t, client.Enqueue(ctx, QueueJobs, queue, "", data))

	fresh, err := client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	require.NotNil(t, fresh)
	assert.Equal(t, 0, fresh.Metadata.Attempts, "a new attempt starts from zero")

	require.NoError(t, fresh.AckFunc())
}

// TestListQueueAdapter_RequeueWithoutPenalty checks RequeueFunc: returning the message
// on graceful shutdown / worker pause does not spend an attempt.
//
// Route: enqueue -> dequeue -> RequeueFunc -> dequeue (attempts = 0)
func TestListQueueAdapter_RequeueWithoutPenalty(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)
	ctx := context.Background()

	queue, attemptsKey, _ := listKeysForAttempts(t, client)
	data := listProcessingTaskBytes("requeue-task")

	require.NoError(t, client.Enqueue(ctx, QueueJobs, queue, "", data))

	msg, err := client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	require.NotNil(t, msg)
	require.NotNil(t, msg.RequeueFunc, "the list adapter must support return without penalty")

	require.NoError(t, msg.RequeueFunc())

	attemptsLen, err := rdb.HLen(ctx, attemptsKey).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), attemptsLen, "RequeueFunc must not create the counter")

	requeued, err := client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	require.NotNil(t, requeued)
	assert.Equal(t, 0, requeued.Metadata.Attempts, "RequeueFunc does not spend an attempt")

	queueLen, err := rdb.LLen(ctx, queue).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), queueLen)

	require.NoError(t, requeued.AckFunc())
}

// TestListQueueAdapter_CrashDoesNotConsumeAttempts checks that returning stuck tasks
// on a normal start (RequeueProcessing) does not spend an attempt: a crash is not a processing error.
//
// Route: nack (attempts=1) -> dequeue without Ack ("crash") -> RequeueProcessing -> attempts still 1
func TestListQueueAdapter_CrashDoesNotConsumeAttempts(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)
	ctx := context.Background()

	queue, attemptsKey, dlq := listKeysForAttempts(t, client)
	data := listProcessingTaskBytes("crash-task")

	require.NoError(t, client.Enqueue(ctx, QueueJobs, queue, "", data))

	nackTimes(t, ctx, client, queue, 1)

	// Take the message and "crash": Ack/Nack are not called
	msg, err := client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	require.NotNil(t, msg)
	require.Equal(t, 1, msg.Metadata.Attempts)

	// A normal process start returns the stuck message (the ProcessingRequeuer seam)
	requeuer, ok := client.(ProcessingRequeuer)
	require.True(t, ok, "the list adapter must implement ProcessingRequeuer")

	requeued, err := requeuer.RequeueProcessing(ctx, queue)
	require.NoError(t, err)
	assert.Equal(t, int64(1), requeued)

	after, err := client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	require.NotNil(t, after)
	assert.Equal(t, 1, after.Metadata.Attempts, "a crash must not spend an attempt")

	attemptsLen, err := rdb.HLen(ctx, attemptsKey).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), attemptsLen, "the counter is kept when the stuck task is returned")

	dlqLen, err := rdb.LLen(ctx, dlq).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), dlqLen, "the task must not go to the DLQ")

	require.NoError(t, after.AckFunc())
}

// TestListQueueAdapter_AttemptsCleanedOnDeleteMessages checks that deleting a message
// via the admin path (DeleteMessages — used by UI/API) clears the attempts counter.
//
// Route: nack (counter=1) -> DeleteMessages -> the hash is empty
func TestListQueueAdapter_AttemptsCleanedOnDeleteMessages(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)
	ctx := context.Background()

	queue, attemptsKey, _ := listKeysForAttempts(t, client)
	data := listProcessingTaskBytes("delete-task")

	require.NoError(t, client.Enqueue(ctx, QueueJobs, queue, "", data))

	nackTimes(t, ctx, client, queue, 1)

	// After Nack the message is back in the queue, counter = 1
	deleted, err := client.DeleteMessages(ctx, queue, []string{"delete-task"})
	require.NoError(t, err)
	assert.Equal(t, int64(1), deleted)

	attemptsLen, err := rdb.HLen(ctx, attemptsKey).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), attemptsLen, "DeleteMessages must clear the counter")
}

// TestListQueueAdapter_AttemptsCleanedOnReplaceMessage checks that editing
// the message (ReplaceMessage) gives it a fresh attempt budget.
//
// Route: nack x2 (counter=2) -> ReplaceMessage -> dequeue (attempts = 0)
func TestListQueueAdapter_AttemptsCleanedOnReplaceMessage(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)
	ctx := context.Background()

	queue, attemptsKey, _ := listKeysForAttempts(t, client)
	data := listProcessingTaskBytes("replace-task")

	require.NoError(t, client.Enqueue(ctx, QueueJobs, queue, "", data))

	nackTimes(t, ctx, client, queue, 2)

	require.NoError(t, client.ReplaceMessage(ctx, queue, "replace-task", data))

	attemptsLen, err := rdb.HLen(ctx, attemptsKey).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), attemptsLen, "ReplaceMessage must clear the counter")

	msg, err := client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	require.NotNil(t, msg)
	assert.Equal(t, 0, msg.Metadata.Attempts, "after editing the budget starts from zero")

	require.NoError(t, msg.AckFunc())
}

// TestListQueueAdapter_AttemptsExhaustedWritesHint: a DLQ move by the attempt limit must
// leave a hint for the poll API. Otherwise the calling system never learns about the failure
// on this exact path: no ActionExecution is created, and the POST returned 201 — GET /executions/{id}
// returns 404 forever, and the caller repeats the send.
//
// Route: enqueue -> (dequeue -> nack) x N -> dequeue -> dlq:hint:<id> with the attempts_exhausted reason
func TestListQueueAdapter_AttemptsExhaustedWritesHint(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)
	withHintTTL(t, 48*time.Hour)
	ctx := context.Background()

	queue, _, _ := listKeysForAttempts(t, client)
	limit := conf.Config.Redis.MaxAttemptsForMoveToDLQ

	require.NoError(t, client.Enqueue(ctx, QueueJobs, queue, "", listProcessingTaskBytes("hint-task")))

	nackTimes(t, ctx, client, queue, limit)

	msg, err := client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	require.Nil(t, msg, "the message must go to the DLQ")

	raw, err := rdb.Get(ctx, hintKey("hint-task")).Bytes()
	require.NoError(t, err, "the DLQ move must leave a hint for the poll API")

	var hint contracts.DLQHint
	require.NoError(t, json.Unmarshal(raw, &hint))
	assert.Equal(t, "hint-task", hint.ID)
	assert.Equal(t, "test-action", hint.Action)
	assert.Equal(t, contracts.DeadLetterReasonAttemptsExhausted, hint.Reason)
}
