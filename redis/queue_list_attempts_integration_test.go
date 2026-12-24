//go:build integration

package redisclient_test

// Integration attempts accounting tests for the list queue on a real Redis.

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	redisclient "github.com/kretto-io/kretto/redis"
)

// listAttemptsKey returns the attempts counters hash key of the main queue (list)
func listAttemptsKey() string {
	return conf.Config.Dispatcher.PrefixQueue + ":queued:attempts"
}

// listDLQKey returns the DLQ key (list)
func listDLQKey() string {
	return conf.Config.Dispatcher.PrefixQueue + ":deadletter"
}

// TestListAttemptsIntegration_MoveToDLQAfterLimit checks the full cycle on a real Redis:
// attempt limit -> DLQ move with the reason -> return from the DLQ with a fresh budget.
//
// Route: enqueue -> (dequeue -> nack) x N -> dequeue = nil -> DLQ -> MoveDLQMessagesByID -> dequeue (attempts = 0)
func TestListAttemptsIntegration_MoveToDLQAfterLimit(t *testing.T) {
	ctx := context.Background()

	client, env := setupIntegrationRedis(t, "list")
	raw := rawListClient(t, env)

	require.NoError(t, client.Enqueue(ctx, redisclient.QueueJobs, "", []byte(integrationTaskJSON)))

	limit := conf.Config.Redis.MaxAttemptsForMoveToDLQ

	for i := 0; i < limit; i++ {
		msg, err := client.Dequeue(ctx, redisclient.QueueJobs)
		require.NoError(t, err)
		require.NotNil(t, msg, "attempt %d: the message must be in the queue", i+1)
		require.Equal(t, i, msg.Metadata.Attempts, "attempt %d: attempts before Nack", i+1)
		require.NoError(t, msg.NackFunc())
	}

	msg, err := client.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	assert.Nil(t, msg, "after the attempt limit the task goes to the DLQ and is not delivered to the worker")

	dlqLen, err := raw.LLen(ctx, listDLQKey()).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), dlqLen)

	attemptsLen, err := raw.HLen(ctx, listAttemptsKey()).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), attemptsLen, "the counter must be cleared on the DLQ move")

	processingLen, err := raw.LLen(ctx, listProcessingKey()).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), processingLen, "the task must not hang in the processing list")

	dlqRaw, err := raw.LIndex(ctx, listDLQKey(), 0).Result()
	require.NoError(t, err)

	var dlqTask contracts.JobDeadLetterTask
	require.NoError(t, json.Unmarshal([]byte(dlqRaw), &dlqTask))
	assert.Contains(t, dlqTask.Error, "attempts exhausted")

	// Return from the DLQ: the task gets a fresh attempt budget
	moved, skipped, err := client.MoveDLQMessagesByID(ctx, []string{dlqTask.ID})
	require.NoError(t, err)
	assert.Empty(t, skipped)
	assert.Equal(t, int64(1), moved)

	back, err := client.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, back, "the task must return to the queue from the DLQ")
	assert.Equal(t, 0, back.Metadata.Attempts, "after returning from the DLQ the attempt budget starts from zero")

	require.NoError(t, back.AckFunc())

	processingLen, err = raw.LLen(ctx, listProcessingKey()).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), processingLen)
}

// TestListAttemptsIntegration_RequeueWithoutPenalty checks on a real Redis
// that returning the message on worker pause / graceful shutdown does not spend an attempt.
//
// Route: enqueue -> dequeue -> RequeueFunc -> dequeue (attempts = 0, the same payload)
func TestListAttemptsIntegration_RequeueWithoutPenalty(t *testing.T) {
	ctx := context.Background()

	client, env := setupIntegrationRedis(t, "list")
	raw := rawListClient(t, env)

	taskJSON := []byte(integrationTaskJSON)
	require.NoError(t, client.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON))

	msg, err := client.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, msg)

	require.NoError(t, msg.RequeueFunc())

	after, err := client.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, after, "the message must return to the queue")
	assert.Equal(t, 0, after.Metadata.Attempts, "RequeueFunc does not spend an attempt")
	assert.Equal(t, taskJSON, after.Data)

	attemptsLen, err := raw.HLen(ctx, listAttemptsKey()).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), attemptsLen)

	require.NoError(t, after.AckFunc())
}
