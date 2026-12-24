package redisclient

// RequeueFunc tests for the stream queue.
// Returning the message on graceful shutdown / worker pause must not spend
// an attempt: _attempts stays the same (unlike NackFunc, which does +1).

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStreamQueueAdapter_RequeueFuncWithoutPenalty checks that RequeueFunc
// returns the message to the stream without incrementing _attempts.
//
// Route: enqueue -> dequeue (0) -> RequeueFunc -> dequeue (0, the same payload)
func TestStreamQueueAdapter_RequeueFuncWithoutPenalty(t *testing.T) {
	client, _, _ := setupStreamAdapterTest(t)
	ctx := context.Background()

	stream, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	taskJSON := []byte(`{"id":"requeue-test","type":"test-action"}`)
	require.NoError(t, client.Enqueue(ctx, QueueJobs, stream, "", taskJSON))

	msg, err := client.Dequeue(ctx, QueueJobs, stream)
	require.NoError(t, err)
	require.NotNil(t, msg)
	require.Equal(t, 0, msg.Metadata.Attempts)
	require.NotNil(t, msg.RequeueFunc, "the stream adapter must support return without penalty")

	require.NoError(t, msg.RequeueFunc())

	msg2, err := client.DequeueWithMeta(ctx, QueueJobs, stream)
	require.NoError(t, err)
	require.NotNil(t, msg2, "the message must return to the stream")
	assert.Equal(t, 0, msg2.Metadata.Attempts, "RequeueFunc must not spend an attempt")
	assert.Equal(t, taskJSON, msg2.Data)
}

// TestStreamQueueAdapter_RequeueFuncIdempotent checks that a repeated call of RequeueFunc
// does not create a duplicate message (completed marker + lock).
//
// Route: enqueue -> dequeue -> RequeueFunc -> RequeueFunc -> exactly 1 message in the stream
func TestStreamQueueAdapter_RequeueFuncIdempotent(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)
	ctx := context.Background()

	stream, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	taskJSON := []byte(`{"id":"requeue-idem","type":"test-action"}`)
	require.NoError(t, client.Enqueue(ctx, QueueJobs, stream, "", taskJSON))

	msg, err := client.Dequeue(ctx, QueueJobs, stream)
	require.NoError(t, err)
	require.NotNil(t, msg)

	require.NoError(t, msg.RequeueFunc())
	require.NoError(t, msg.RequeueFunc())

	length, err := rdb.XLen(ctx, stream).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), length, "a repeated RequeueFunc must not create a duplicate")
}

// TestStreamQueueAdapter_NackStillConsumesAttempt — control: NackFunc still spends an attempt,
// i.e. RequeueFunc really differs in semantics.
//
// Route: enqueue -> dequeue (0) -> NackFunc -> dequeue (1)
func TestStreamQueueAdapter_NackStillConsumesAttempt(t *testing.T) {
	client, _, _ := setupStreamAdapterTest(t)
	ctx := context.Background()

	stream, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	taskJSON := []byte(`{"id":"nack-control","type":"test-action"}`)
	require.NoError(t, client.Enqueue(ctx, QueueJobs, stream, "", taskJSON))

	msg, err := client.Dequeue(ctx, QueueJobs, stream)
	require.NoError(t, err)
	require.NotNil(t, msg)

	require.NoError(t, msg.NackFunc())

	msg2, err := client.DequeueWithMeta(ctx, QueueJobs, stream)
	require.NoError(t, err)
	require.NotNil(t, msg2)
	assert.Equal(t, 1, msg2.Metadata.Attempts, "Nack spends an attempt")
}
