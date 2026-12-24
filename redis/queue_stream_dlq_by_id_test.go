package redisclient

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
)

// TestStreamQueueAdapter_EditAndDeleteByTaskID — Edit/Delete address a DLQ message by the task
// id (that is what dispatcher.GetQueueMessages → UI/API returns), not by the stream entry id:
// before the fix Edit failed with "not found", and Delete silently deleted nothing.
//
// Route: XADD DLQ[task-a, task-b] -> ReplaceMessage(task-a) -> XRANGE (2 records, task-a updated)
// -> DeleteMessages([task-b]) -> XRANGE (1 record), deleted=1.
func TestStreamQueueAdapter_EditAndDeleteByTaskID(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)
	adapter := client.(*StreamQueueAdapter)

	dlqStream, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	firstPayload, firstID := deadLetterPayload(t, "missing-action")
	secondPayload, secondID := deadLetterPayload(t, "missing-action-2")
	pushDeadLetter(t, queueTypeStream, rdb, dlqStream, firstPayload, secondPayload)

	// Edit by task id: the type changes, the record count does not grow.
	validPayload := deadLetterWithTaskType(t, firstPayload, "enabled-action")
	require.NoError(t, adapter.ReplaceMessage(context.Background(), dlqStream, firstID, validPayload))

	entries, err := rdb.XRange(context.Background(), dlqStream, "-", "+").Result()
	require.NoError(t, err)
	require.Len(t, entries, 2, "replacement must not change the record count")

	// Delete by task id: exactly one record is deleted.
	deleted, err := adapter.DeleteMessages(context.Background(), dlqStream, []string{secondID})
	require.NoError(t, err)
	assert.Equal(t, int64(1), deleted, "deletion is addressed by task id")

	entries, err = rdb.XRange(context.Background(), dlqStream, "-", "+").Result()
	require.NoError(t, err)
	require.Len(t, entries, 1)

	data, _ := entries[0].Values["data"].(string)

	var updated contracts.JobDeadLetterTask
	require.NoError(t, json.Unmarshal([]byte(data), &updated))
	assert.Equal(t, firstID, updated.ID, "the edited task is left")

	task, ok := updated.Task.(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "enabled-action", task["type"])
}

// TestStreamQueueAdapter_ReplaceMessage_ByStreamEntryID — backward compatibility:
// the stream entry id still works (internal calls).
func TestStreamQueueAdapter_ReplaceMessage_ByStreamEntryID(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)
	adapter := client.(*StreamQueueAdapter)

	dlqStream, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	payload, _ := deadLetterPayload(t, "missing-action")

	entryID, err := rdb.XAdd(context.Background(), &redis.XAddArgs{
		Stream: dlqStream,
		Values: map[string]interface{}{
			"data":        string(payload),
			"_queue_type": DeadLetterJobs,
			"_attempts":   0,
		},
	}).Result()
	require.NoError(t, err)

	require.NoError(t, adapter.ReplaceMessage(
		context.Background(), dlqStream, entryID, deadLetterWithTaskType(t, payload, "enabled-action")))

	entries, err := rdb.XRange(context.Background(), dlqStream, "-", "+").Result()
	require.NoError(t, err)
	require.Len(t, entries, 1)
}

// deadLetterWithTaskType replaces the task type inside the DLQ message keeping the record id:
// this is exactly what the UI does ("Edit" → PUT .../messages/{id} → {...message, task: newTask}).
func deadLetterWithTaskType(t *testing.T, payload []byte, taskType string) []byte {
	t.Helper()

	var deadLetter contracts.JobDeadLetterTask
	require.NoError(t, json.Unmarshal(payload, &deadLetter))

	task, ok := deadLetter.Task.(map[string]interface{})
	require.True(t, ok, "the task in the DLQ message must be a JSON object")

	task["type"] = taskType

	updated, err := json.Marshal(deadLetter)
	require.NoError(t, err)

	return updated
}
