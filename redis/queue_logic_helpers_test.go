//go:build integration

package redisclient_test

// Reusable integration asserts for queue logic.
// Kept separate so they can run both on a single Redis and on
// enterprise modes (sentinel / master-replica) without duplication.

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
	redisclient "github.com/kretto-io/kretto/redis"
)

// settleReplication gives replicas time to apply the latest writes.
// Needed for read-split (master-replica), where reads go to replicas;
// on a single Redis this is a harmless short pause.
func settleReplication() {
	time.Sleep(200 * time.Millisecond)
}

// assertDLQ checks dead-letter queue processing: a valid message moves
// to the main queue, an invalid one stays in the DLQ.
func assertDLQ(t *testing.T, client *redisclient.RedisClient) {
	t.Helper()

	ctx := context.Background()

	validJSON, err := json.Marshal(contracts.JobTask{
		ID:      "valid-1",
		Type:    "test-action",
		UserID:  "user1",
		Payload: map[string]interface{}{"command": "echo valid"},
	})
	require.NoError(t, err)

	invalidJSON, err := json.Marshal(contracts.JobTask{
		ID:      "invalid-1",
		Type:    "unknown-action",
		UserID:  "user1",
		Payload: map[string]interface{}{"command": "echo invalid"},
	})
	require.NoError(t, err)

	_, err = client.EnqueueToDeadLetter(ctx, string(validJSON), errors.New("transient error"))
	require.NoError(t, err)
	_, err = client.EnqueueToDeadLetter(ctx, string(invalidJSON), contracts.ErrUndefinedTypeTask)
	require.NoError(t, err)

	// Let replicas see both messages in the DLQ (read-split reads the DLQ from a replica)
	settleReplication()

	processed, moved, err := client.ProcessDeadLetterQueueTransactional(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, processed)
	require.Equal(t, 1, moved) // only the valid one is moved

	require.Eventually(t, func() bool {
		mainLen, err1 := client.GetQueueLength(ctx, redisclient.QueueJobs, "")
		dlqLen, err2 := client.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
		return err1 == nil && err2 == nil && mainLen == 1 && dlqLen == 1
	}, 5*time.Second, 100*time.Millisecond)
}

// assertMoveTransactional checks MoveMessageTransactional + MoveAllMessagesTransactional.
func assertMoveTransactional(t *testing.T, client *redisclient.RedisClient) {
	t.Helper()

	ctx := context.Background()
	taskJSON := []byte(integrationTaskJSON)

	for i := 0; i < 3; i++ {
		require.NoError(t, client.Enqueue(ctx, redisclient.DelayJobs, "test-action", taskJSON))
	}

	// The Delay queue is read from a replica (read-split) — let replicas catch up
	settleReplication()

	moved, err := client.MoveMessageTransactional(ctx, redisclient.DelayJobs, redisclient.QueueJobs, "test-action")
	require.NoError(t, err)
	require.True(t, moved)

	settleReplication()

	movedAll, err := client.MoveAllMessagesTransactional(ctx, redisclient.DelayJobs, redisclient.QueueJobs, "test-action")
	require.NoError(t, err)
	require.Equal(t, int64(2), movedAll)

	require.Eventually(t, func() bool {
		delayLen, err1 := client.GetQueueLength(ctx, redisclient.DelayJobs, "test-action")
		mainLen, err2 := client.GetQueueLength(ctx, redisclient.QueueJobs, "")
		return err1 == nil && err2 == nil && delayLen == 0 && mainLen == 3
	}, 5*time.Second, 100*time.Millisecond)
}

// assertNack checks returning the message to the queue via NackFunc.
// checkAttempts enables checking the attempts increment (stream).
func assertNack(t *testing.T, client *redisclient.RedisClient, checkAttempts bool) {
	t.Helper()

	ctx := context.Background()
	taskJSON := []byte(integrationTaskJSON)

	require.NoError(t, client.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON))

	msg, err := client.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, msg)
	require.Equal(t, taskJSON, msg.Data)

	require.NoError(t, msg.NackFunc())

	msg2, err := client.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, msg2)
	require.Equal(t, taskJSON, msg2.Data)

	if checkAttempts {
		require.NotNil(t, msg2.Metadata)
		require.Equal(t, 1, msg2.Metadata.Attempts)
	}
}

// assertAttemptsToDLQ checks that a message with _attempts >= MaxAttemptsForMoveToDLQ
// goes to the DLQ on Dequeue (stream). raw is a client to the master/single node.
func assertAttemptsToDLQ(t *testing.T, client *redisclient.RedisClient, raw *redis.Client) {
	t.Helper()

	ctx := context.Background()
	taskJSON := []byte(integrationTaskJSON)

	_, err := raw.XAdd(ctx, &redis.XAddArgs{
		Stream: queueJobsKey("stream"),
		Values: map[string]interface{}{
			"data":         string(taskJSON),
			"_attempts":    3,
			"_enqueued_at": time.Now().Unix(),
			"_queue_type":  redisclient.QueueJobs,
			"_action":      "test-action",
		},
	}).Result()
	require.NoError(t, err)

	msg, err := client.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	require.Nil(t, msg)

	require.Eventually(t, func() bool {
		mainLen, err1 := client.GetQueueLength(ctx, redisclient.QueueJobs, "")
		dlqLen, err2 := client.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
		return err1 == nil && err2 == nil && mainLen == 0 && dlqLen == 1
	}, 5*time.Second, 100*time.Millisecond)
}

// assertBusinessDedup checks MarkBusinessProcessed / IsBusinessProcessed.
func assertBusinessDedup(t *testing.T, client *redisclient.RedisClient) {
	t.Helper()

	ctx := context.Background()
	const transferID = "transfer-1"

	processed, err := client.IsBusinessProcessed(ctx, transferID)
	require.NoError(t, err)
	require.False(t, processed)

	require.NoError(t, client.MarkBusinessProcessed(ctx, transferID))

	// EXISTS is read-only, goes to a replica in master-replica; wait until the SET arrives
	require.Eventually(t, func() bool {
		processed, err := client.IsBusinessProcessed(ctx, transferID)
		return err == nil && processed
	}, 5*time.Second, 100*time.Millisecond)

	processed, err = client.IsBusinessProcessed(ctx, "transfer-2")
	require.NoError(t, err)
	require.False(t, processed)
}

// assertStaleRedelivery checks re-delivery of a "stuck" message (the client is already
// configured with a short StaleIdleTimeout).
func assertStaleRedelivery(t *testing.T, client *redisclient.RedisClient) {
	t.Helper()

	ctx := context.Background()
	taskJSON := []byte(integrationTaskJSON)

	require.NoError(t, client.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON))

	msg, err := client.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, msg)
	require.Equal(t, taskJSON, msg.Data)
	require.NotNil(t, msg.Metadata)
	require.Equal(t, 0, msg.Metadata.Attempts)

	// Wait until the message becomes "stale" (idle > StaleIdleTimeout)
	time.Sleep(200 * time.Millisecond)

	msg2, err := client.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, msg2)
	require.Equal(t, taskJSON, msg2.Data)
	require.NotNil(t, msg2.Metadata)
	require.Equal(t, 1, msg2.Metadata.Attempts)

	require.NoError(t, msg2.AckFunc())

	require.Eventually(t, func() bool {
		length, err := client.GetQueueLength(ctx, redisclient.QueueJobs, "")
		return err == nil && length == 0
	}, 5*time.Second, 100*time.Millisecond)
}

// assertCheckAllQueues checks CheckAllQueues: all queues are of a valid type,
// then it spoils the QueueJobs key type (SET as a string) and expects the "existing queue ... expected ..." error.
// raw is a client to the master/single node; queueType is "list"|"stream".
func assertCheckAllQueues(t *testing.T, client *redisclient.RedisClient, raw *redis.Client, queueType string) {
	t.Helper()

	ctx := context.Background()
	taskJSON := []byte(integrationTaskJSON)

	require.NoError(t, client.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON))
	require.NoError(t, client.Enqueue(ctx, redisclient.DeadLetterJobs, "", taskJSON))
	require.NoError(t, client.Enqueue(ctx, redisclient.DelayJobs, "test-action", taskJSON))

	// read-split: Exists/Type read from a replica — let the writes arrive
	settleReplication()

	require.NoError(t, client.CheckAllQueues())

	// Spoils the QueueJobs key type (SET overwrites it with a string value)
	require.NoError(t, raw.Set(ctx, queueJobsKey(queueType), "wrong-type", 0).Err())

	settleReplication()

	err := client.CheckAllQueues()
	require.Error(t, err)
	require.Contains(t, err.Error(), "existing queue")
}
