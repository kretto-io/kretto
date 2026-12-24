package redisclient

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
)

// dlqTailDeadline is the budget for MoveDLQMessagesByID to finish in stream tail tests.
// The "cursor does not advance" regression shows up as a hang, so we fail by the deadline
// with a reason instead of "panic: test timed out after Ns" without context.
const dlqTailDeadline = 20 * time.Second

type moveDLQResult struct {
	moved   int64
	skipped []contracts.RequeueSkip
	err     error
}

// moveDLQWithDeadline runs MoveDLQMessagesByID in a separate goroutine and requires
// completion within dlqTailDeadline: an endless loop on the stream tail blocks the dead-letter
// worker goroutine in production just the same, so the test fails instead of hanging.
func moveDLQWithDeadline(t *testing.T, client contracts.QueueClient, dlq, main string, ids []string) moveDLQResult {
	t.Helper()

	done := make(chan moveDLQResult, 1)

	go func() {
		moved, skipped, err := client.MoveDLQMessagesByID(context.Background(), dlq, main, ids)
		done <- moveDLQResult{moved: moved, skipped: skipped, err: err}
	}()

	select {
	case result := <-done:
		return result

	case <-time.After(dlqTailDeadline):
		t.Fatalf("MoveDLQMessagesByID did not finish within %s: the XRangeN cursor does not advance "+
			"at the last stream message (endless loop)", dlqTailDeadline)

		return moveDLQResult{}
	}
}

// TestStreamMoveDLQMessagesByID_TerminatesWhenRequestedIDIsAbsent — regression on an endless loop.
//
// XRangeN(ctx, stream, lastID, "+", batch) includes lastID in the range. If the requested ID
// is not in the DLQ, at the last message only already-seen entries are returned: startIdx=1, the loop
// body does not run, the cursor does not advance — without an explicit exit the method spins forever.
//
// Route: DLQ[valid, valid] + request [absent-id] -> moved=0, skipped=[not_found], DLQ unchanged.
func TestStreamMoveDLQMessagesByID_TerminatesWhenRequestedIDIsAbsent(t *testing.T) {
	client, rdb := setupDLQRequeueTest(t, queueTypeStream)

	dlq, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	main, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	first, _ := deadLetterPayload(t, "enabled-action")
	second, _ := deadLetterPayload(t, "enabled-action")
	pushDeadLetter(t, queueTypeStream, rdb, dlq, first, second)

	result := moveDLQWithDeadline(t, client, dlq, main, []string{"absent-id"})

	require.NoError(t, result.err)
	assert.Equal(t, int64(0), result.moved)
	assert.Equal(t, []contracts.RequeueSkip{{ID: "absent-id", Reason: contracts.DeadLetterReasonNotFound}}, result.skipped)
	assert.Equal(t, int64(2), queueLength(t, queueTypeStream, rdb, dlq), "the DLQ must not change")
}

// TestStreamMoveDLQMessagesByID_TerminatesAfterLastMatchIsMoved checks the second path to
// the tail: the requested ID is found in the first message, the requested ID set is empty, but
// reading continues to the end of the stream — the cursor exit must work here too.
//
// Route: DLQ[valid, valid] + request [id of the first] -> moved=1, skipped empty, DLQ[1].
func TestStreamMoveDLQMessagesByID_TerminatesAfterLastMatchIsMoved(t *testing.T) {
	client, rdb := setupDLQRequeueTest(t, queueTypeStream)

	dlq, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	main, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	first, firstID := deadLetterPayload(t, "enabled-action")
	second, _ := deadLetterPayload(t, "enabled-action")
	pushDeadLetter(t, queueTypeStream, rdb, dlq, first, second)

	result := moveDLQWithDeadline(t, client, dlq, main, []string{firstID})

	require.NoError(t, result.err)
	assert.Equal(t, int64(1), result.moved)
	assert.Empty(t, result.skipped)
	assert.Equal(t, int64(1), queueLength(t, queueTypeStream, rdb, dlq), "the second message stays in the DLQ")
	assert.Equal(t, int64(1), queueLength(t, queueTypeStream, rdb, main), "the first message moved to the main queue")
}
