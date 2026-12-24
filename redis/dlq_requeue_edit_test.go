package redisclient

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
)

// TestDLQRequeue_MixedStateReachableViaEdit proves that a "mixed DLQ"
// (some messages return, some stay with a reason) is reachable on the stand
// without pausing the DLQ worker and without new HTTP handlers — with the existing Edit only
// (PUT /api/v1/queue/DeadLetterJobs/messages/{id} → Dispatcher.UpdateQueueMessage →
// RedisClient.ValidateTask + ReplaceQueueMessage).
//
// Motivation: DLQ auto-drain is event-driven (NotifyDeadLetterWorker is called on
// Action add, an Action change that affects job rendering, enabled/manualRun and pod start),
// so a valid message in the DLQ does not "run away" by itself; an invalid one gets stuck.
// So the mixed state is held without a pause API.
//
// Route: DLQ[invalid, editable] -> Edit(editable -> enabled-action) -> requeue[both]
// -> moved=1, skipped=[undefined_type_task], 1 message stays in the DLQ.
func TestDLQRequeue_MixedStateReachableViaEdit(t *testing.T) {
	for _, queueType := range []string{queueTypeList, queueTypeStream} {
		t.Run(queueType, func(t *testing.T) {
			ctx := context.Background()

			client, rdb := setupDLQRequeueTest(t, queueType)

			dlq, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
			require.NoError(t, err)

			mainQueue, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
			require.NoError(t, err)

			invalidPayload, invalidID := deadLetterPayload(t, "missing-action")
			editablePayload, editableID := deadLetterPayload(t, "missing-action-2")

			pushDeadLetter(t, queueType, rdb, dlq, editablePayload, invalidPayload)

			// Edit by job id — that is how the UI/API addresses it (same for list and stream).
			validPayload := deadLetterWithTaskType(t, editablePayload, "enabled-action")
			require.NoError(t, client.ReplaceMessage(ctx, dlq, editableID, validPayload))

			moved, skipped, err := client.MoveDLQMessagesByID(ctx, dlq, mainQueue, []string{editableID, invalidID})
			require.NoError(t, err)

			assert.Equal(t, int64(1), moved, "the fixed message returns to the main queue")
			assert.Equal(t, []contracts.RequeueSkip{
				{ID: invalidID, Reason: contracts.DeadLetterReasonUndefinedType},
			}, skipped, "an invalid message must end up in skipped with a machine reason")

			assert.Equal(t, int64(1), queueLength(t, queueType, rdb, dlq), "only the invalid message stays in the DLQ")
			assert.Equal(t, int64(1), queueLength(t, queueType, rdb, mainQueue), "the valid one moved to the main queue")
		})
	}
}
