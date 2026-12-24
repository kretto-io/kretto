package redisclient

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
)

// transferLockTTL is the transfer lock TTL; in tests we keep it "foreign" to
// reproduce a concurrent requeue without races.
const transferLockTTL = time.Minute

// TestStreamMoveDLQMessagesByID_TransferBusy checks reachability of the reason
// transfer_busy: the message is valid, but the transfer lock is already held by another worker
// (acquireLock → SetNX returned false). This is not an error but "try again later" —
// so the message stays in the DLQ and ends up in skipped.
//
// Route: DLQ[valid] + transfer lock held + request [id] -> moved=0, skipped=[transfer_busy].
func TestStreamMoveDLQMessagesByID_TransferBusy(t *testing.T) {
	ctx := context.Background()

	client, rdb := setupDLQRequeueTest(t, queueTypeStream)

	_, ok := client.(*StreamQueueAdapter)
	require.True(t, ok, "the test is specific to the stream adapter (transfer lock)")

	dlq, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	main, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	payload, id := deadLetterPayload(t, "enabled-action")
	pushDeadLetter(t, queueTypeStream, rdb, dlq, payload)

	messages, err := rdb.XRange(ctx, dlq, "-", "+").Result()
	require.NoError(t, err)
	require.Len(t, messages, 1)

	transferID := transferOperationID("dlq-to-main", dlq, messages[0].ID, main)
	require.NoError(t, rdb.Set(ctx, transferLockKey(transferID), 1, transferLockTTL).Err())

	moved, skipped, err := client.MoveDLQMessagesByID(ctx, dlq, main, []string{id})
	require.NoError(t, err)

	assert.Equal(t, int64(0), moved, "a held lock must not lead to a transfer")
	assert.Equal(t, []contracts.RequeueSkip{{ID: id, Reason: contracts.DeadLetterReasonTransferBusy}}, skipped)
	assert.Equal(t, int64(1), queueLength(t, queueTypeStream, rdb, dlq), "the message stays in the DLQ until retry")
	assert.Equal(t, int64(0), queueLength(t, queueTypeStream, rdb, main))
}

// TestStreamMoveDLQMessagesByID_TransferFailed checks reachability of the reason
// transfer_failed: the message is valid, but writing to the main queue fails.
// The failure is injected deterministically — the main queue key is occupied by a string,
// so XADD gets WRONGTYPE. The transfer error does not fail the whole request:
// the message stays in the DLQ, the reason goes to skipped.
//
// Route: DLQ[valid] + main occupied by a non-stream + request [id] -> moved=0, skipped=[transfer_failed].
func TestStreamMoveDLQMessagesByID_TransferFailed(t *testing.T) {
	ctx := context.Background()

	client, rdb := setupDLQRequeueTest(t, queueTypeStream)

	dlq, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	main, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	payload, id := deadLetterPayload(t, "enabled-action")
	pushDeadLetter(t, queueTypeStream, rdb, dlq, payload)

	// The main queue key is of another type: XADD is guaranteed to return WRONGTYPE.
	require.NoError(t, rdb.Set(ctx, main, "not-a-stream", 0).Err())

	moved, skipped, err := client.MoveDLQMessagesByID(ctx, dlq, main, []string{id})
	require.NoError(t, err, "a transfer error is skipped, not a failure of the whole request")

	assert.Equal(t, int64(0), moved)
	assert.Equal(t, []contracts.RequeueSkip{{ID: id, Reason: contracts.DeadLetterReasonTransferFailed}}, skipped)
	assert.Equal(t, int64(1), queueLength(t, queueTypeStream, rdb, dlq), "the message must not be lost")
}
