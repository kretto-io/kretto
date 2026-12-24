package redisclient

// A stream-DLQ pass must not rewrite records whose reason did not change: otherwise every
// pass is XADD of a new copy + XDEL of the old one, i.e. stream growth and a _dead_at refresh.

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
)

const (
	streamCmdXAdd = "xadd"
	streamCmdXDel = "xdel"
	streamCmdXAck = "xack"

	// streamCmdXRange — reading stream pagination (the DLQ pass boundary)
	streamCmdXRange = "xrange"
)

// TestStreamQueueAdapter_ProcessDLQDoesNotRewriteUnchangedRecords: a record whose reason and
// error text did not change stays in the stream as is — no XADD/XDEL, the same ID and values.
//
// Route: 2 records with the current reason -> ProcessDeadLetterQueueTransactional -> processed=2,
// moved=0, no write command to the stream, the records are the same (IDs included)
func TestStreamQueueAdapter_ProcessDLQDoesNotRewriteUnchangedRecords(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)
	ctx := context.Background()

	dlqStream, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	mainStream, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	// Records with an already normalized reason: re-validation changes neither reason nor error
	for i := 0; i < 2; i++ {
		task, err := json.Marshal(contracts.JobTask{ID: "stale-" + string(rune('a'+i)), Type: "no-such-action", UserID: "user1"})
		require.NoError(t, err)

		payload, err := contracts.DataToDeadLetterTask(
			string(task),
			contracts.DeadLetterReasonUndefinedType,
			contracts.ErrUndefinedTypeTask,
		)
		require.NoError(t, err)

		require.NoError(t, rdb.XAdd(ctx, &redis.XAddArgs{
			Stream: dlqStream,
			Values: map[string]interface{}{
				"data":        string(payload),
				"_dead_at":    time.Now().Unix(),
				"_queue_type": DeadLetterJobs,
				"_attempts":   0,
			},
		}).Err())
	}

	before, err := rdb.XRange(ctx, dlqStream, "-", "+").Result()
	require.NoError(t, err)
	require.Len(t, before, 2)

	hook := newDLQWriteCounter(streamCmdXAdd, streamCmdXDel, streamCmdXAck)
	rdb.AddHook(hook)

	processed, moved, err := client.ProcessDeadLetterQueueTransactional(ctx, dlqStream, mainStream)
	require.NoError(t, err)
	assert.Equal(t, 2, processed)
	assert.Equal(t, 0, moved)
	assert.Empty(t, hook.snapshot(), "a pass over records with the previous reason must not write to the stream")

	after, err := rdb.XRange(ctx, dlqStream, "-", "+").Result()
	require.NoError(t, err)
	assert.Equal(t, before, after, "records are not rewritten: the same IDs and the same values")

	mainLen, err := rdb.XLen(ctx, mainStream).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), mainLen)
}
