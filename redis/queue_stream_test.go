package redisclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
)

func setupStreamAdapterTest(t *testing.T) (contracts.QueueClient, *testutil.TestConfig, *redis.Client) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()
	config.WithQueueType("stream")

	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "test-action",
			},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{
					Enabled: true,
					Limit:   5,
				},
				Cron: &v1alpha1.CronConfig{
					Schedule: "",
				},
			},
		},
	})

	env := testutil.NewMiniredisEnv(t)

	// Create the validator with actionProvider
	validator := NewJobValidator(testutil.NewTestActionProvider(config, nil))

	tr := testutil_observability.NewTestTracing(t)

	client := NewStreamQueueAdapter(env.RawClient, "test-consumer", 50*time.Millisecond, validator, tr.SpanHelper, env.Logger, nil)

	stream, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	groupName := client.consumerName + "-group"

	err = env.RawClient.XGroupCreateMkStream(context.Background(), stream, groupName, "0").Err()
	if err != nil && err.Error() != "BUSYGROUP Consumer Group name already exists" {
		require.NoError(t, err)
	}

	t.Cleanup(config.Cleanup)

	return client, config, env.RawClient
}

// TestStreamQueueAdapter_PendingDepth checks the PEL depth: a message delivered (XREADGROUP) and not acknowledged
// (no XACK) counts; after acknowledgement it leaves the PEL.
//
// Route: XAdd -> XReadGroup(no ack) -> PendingDepth = 1 -> XAck -> PendingDepth = 0
func TestStreamQueueAdapter_PendingDepth(t *testing.T) {
	queueClient, _, rdb := setupStreamAdapterTest(t)

	client, ok := queueClient.(*StreamQueueAdapter)
	require.True(t, ok, "setupStreamAdapterTest returns the stream adapter")

	ctx := context.Background()

	stream, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	require.NoError(t, rdb.XAdd(ctx, &redis.XAddArgs{
		Stream: stream,
		Values: map[string]interface{}{"data": "1"},
	}).Err())

	res, err := rdb.XReadGroup(ctx, &redis.XReadGroupArgs{
		Group:    client.consumerName + "-group",
		Consumer: client.consumerName,
		Streams:  []string{stream, ">"},
		Count:    1,
	}).Result()
	require.NoError(t, err)
	require.Len(t, res[0].Messages, 1)

	depth, err := client.PendingDepth(ctx, QueueJobs, stream)
	require.NoError(t, err)
	assert.Equal(t, int64(1), depth, "a message read without XACK is in the PEL")

	require.NoError(t, rdb.XAck(ctx, stream, client.consumerName+"-group", res[0].Messages[0].ID).Err())

	depth, err = client.PendingDepth(ctx, QueueJobs, stream)
	require.NoError(t, err)
	assert.Equal(t, int64(0), depth, "after XACK the PEL is empty")
}

// TestStreamQueueAdapter_PendingDepthNoGroup — no consumer group (a freshly created stream or
// NOGROUP on a replica): depth is 0 without an error, otherwise the metric would not be exposed on start.
//
// Route: XAdd to a separate stream without a group -> PendingDepth = 0, err = nil
func TestStreamQueueAdapter_PendingDepthNoGroup(t *testing.T) {
	queueClient, _, rdb := setupStreamAdapterTest(t)

	client, ok := queueClient.(*StreamQueueAdapter)
	require.True(t, ok, "setupStreamAdapterTest returns the stream adapter")

	ctx := context.Background()
	stream := "no-group-stream"

	require.NoError(t, rdb.XAdd(ctx, &redis.XAddArgs{
		Stream: stream,
		Values: map[string]interface{}{"data": "1"},
	}).Err())

	depth, err := client.PendingDepth(ctx, QueueJobs, stream)
	require.NoError(t, err, "a missing group is not an error")
	assert.Equal(t, int64(0), depth)
}

// TestStreamQueueAdapter_Enqueue_Dequeue checks queue write and read
//
// Route: taskJSON -> enqueue -> dequeue -> taskJSON
func TestStreamQueueAdapter_Enqueue_Dequeue(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)

	// Create a task — a JSON object with fields id, type, user_id, payload
	taskData := map[string]interface{}{
		"id":      "active",
		"type":    "test-action",
		"user_id": "user2",
		"payload": map[string]interface{}{
			"command": "echo active",
		},
	}
	taskJSON, err := json.Marshal(taskData)
	require.NoError(t, err)

	stream, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	err = client.Enqueue(context.Background(), QueueJobs, stream, "", taskJSON)
	require.NoError(t, err)

	// Check that the message was added to the stream
	msgs, err := rdb.XRange(context.Background(), stream, "-", "+").Result()
	require.NoError(t, err)
	assert.Len(t, msgs, 1)

	// Check the metadata — in miniredis all values are stored as strings
	values := msgs[0].Values
	assert.Equal(t, "0", values["_attempts"])
	assert.NotNil(t, values["_enqueued_at"])
	assert.Equal(t, QueueJobs, values["_queue_type"])
	assert.Equal(t, "", values["_action"])

	// Check that the business data is stored as a single JSON string
	dataStr, ok := values["data"].(string)
	assert.True(t, ok)

	// We can parse it back
	var data map[string]interface{}
	err = json.Unmarshal([]byte(dataStr), &data)
	require.NoError(t, err)
	assert.Equal(t, "active", data["id"])
	assert.Equal(t, "test-action", data["type"])
	assert.Equal(t, "user2", data["user_id"])

	queue, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	// Read the message via the adapter
	msg, err := client.Dequeue(context.Background(), QueueJobs, queue)
	require.NoError(t, err)
	assert.NotNil(t, msg)
	assert.Equal(t, 0, msg.Metadata.Attempts)

	// Check that the data reads correctly
	var jobTask contracts.JobTask
	err = json.Unmarshal(msg.Data, &jobTask)
	require.NoError(t, err)
	assert.Equal(t, "active", jobTask.ID)
	assert.Equal(t, "test-action", jobTask.Type)

	// Check the Ack function
	err = msg.AckFunc()
	require.NoError(t, err)

	// After Ack the message must be deleted from the stream
	msgsAfterAck, err := rdb.XRange(context.Background(), stream, "-", "+").Result()
	require.NoError(t, err)
	assert.Len(t, msgsAfterAck, 0)
}

// TestStreamQueueAdapter_Dequeue_Empty checks reading from an empty queue
//
// Route: dequeue queue -> Check no error
func TestStreamQueueAdapter_Dequeue_Empty(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)

	stream, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	// Create the consumer group
	groupName := "kretto-group"
	err = rdb.XGroupCreateMkStream(context.Background(), stream, groupName, "0").Err()
	if err != nil && err.Error() != "BUSYGROUP Consumer Group name already exists" {
		require.NoError(t, err)
	}

	queue, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	// Attempt to take from an empty queue
	result, err := client.Dequeue(context.Background(), QueueJobs, queue)
	require.NoError(t, err)
	assert.Empty(t, result)
}

// TestStreamQueueAdapter_MoveMessageTransactional checks that writing to the delayed queue
// and then moving from it to the main queue runs without errors.
//
// Route: taskJSON -> enqueue delay -> move transaction from delay to queue -> taskJSON delay = 0 and queue = 1
func TestStreamQueueAdapter_MoveMessageTransactional(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)

	// Prepare the test data
	delayedTask := contracts.JobTask{
		ID:      "active",
		Type:    "test-action",
		UserID:  "user2",
		Payload: json.RawMessage(`{"command":"echo active"}`),
	}
	taskJSON, err := json.Marshal(delayedTask)
	require.NoError(t, err)

	delayStream, _ := getQueueOrStreamName(client.GetTypeClient(), DelayJobs, "test-action")
	stream, _ := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")

	err = client.Enqueue(context.Background(), DelayJobs, delayStream, "test-action", taskJSON)
	require.NoError(t, err)

	// Check that the message was added
	msgs, err := rdb.XRange(context.Background(), delayStream, "-", "+").Result()
	require.NoError(t, err)
	assert.Len(t, msgs, 1)

	// Move the message
	moved, err := client.MoveMessageTransactional(context.Background(), DelayJobs, delayStream, QueueJobs, stream)
	require.NoError(t, err)
	assert.True(t, moved)

	// The source queue must be empty
	delayLen, err := rdb.XLen(context.Background(), delayStream).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), delayLen)

	// The target queue must have one entry
	queueStream, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	queueLen, err := rdb.XLen(context.Background(), queueStream).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), queueLen)

	// Check the target queue contents
	queueMsgs, err := rdb.XRange(context.Background(), queueStream, "-", "+").Result()
	require.NoError(t, err)
	assert.Len(t, queueMsgs, 1)

	var data contracts.JobTask
	err = json.Unmarshal([]byte(queueMsgs[0].Values["data"].(string)), &data)
	require.NoError(t, err)
	assert.Equal(t, "active", data.ID)
	assert.Equal(t, "test-action", data.Type)

	assert.Equal(t, "0", queueMsgs[0].Values["_attempts"])
}

// TestStreamQueueAdapter_MoveMessageTransactional_Idempotent checks
// that a repeated call of MoveMessageTransactional does not create a duplicate.
//
// Route: enqueue delay -> move -> move (retry) -> delay = 0 and queue = 1
func TestStreamQueueAdapter_MoveMessageTransactional_Idempotent(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)

	// Prepare the test data
	delayedTask := contracts.JobTask{
		ID:      "idempotent-move",
		Type:    "test-action",
		UserID:  "user2",
		Payload: json.RawMessage(`{"command":"echo idempotent"}`),
	}
	taskJSON, err := json.Marshal(delayedTask)
	require.NoError(t, err)

	delayStream, _ := getQueueOrStreamName(client.GetTypeClient(), DelayJobs, "test-action")
	queueStream, _ := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")

	err = client.Enqueue(context.Background(), DelayJobs, delayStream, "test-action", taskJSON)
	require.NoError(t, err)

	// Move the message
	moved1, err := client.MoveMessageTransactional(context.Background(), DelayJobs, delayStream, QueueJobs, queueStream)
	require.NoError(t, err)
	assert.True(t, moved1)

	// Check that the message is in queue
	queueLen, err := rdb.XLen(context.Background(), queueStream).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), queueLen)

	queueMsgs, _ := rdb.XRange(context.Background(), queueStream, "-", "+").Result()
	require.Len(t, queueMsgs, 1)
	assert.NotEmpty(t, queueMsgs[0].Values["_transfer_id"], "there must be a _transfer_id")

	// Second call (retry simulation)
	moved2, err := client.MoveMessageTransactional(context.Background(), DelayJobs, delayStream, QueueJobs, queueStream)
	require.NoError(t, err)
	assert.False(t, moved2)

	// Check that no duplicate is created
	queueLenAfter, err := rdb.XLen(context.Background(), queueStream).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), queueLenAfter, "there must be no duplicates on a repeated call")

	// Check that the source queue is empty
	delayLen, err := rdb.XLen(context.Background(), delayStream).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), delayLen)
}

// TestStreamQueueAdapter_MoveAllMessagesTransactional checks that writing to the delayed queue
// and then moving all records from it to the main queue runs without errors.
//
// Route: taskJSON -> enqueue delay 5 records -> move transaction all from delay to queue -> taskJSON delay = 0 and queue = 5
func TestStreamQueueAdapter_MoveAllMessagesTransactional(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)

	delayStream, _ := getQueueOrStreamName(client.GetTypeClient(), DelayJobs, "test-action")
	stream, _ := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")

	for i := 0; i < 5; i++ {
		str := string(rune('0' + i))
		delayedTask := contracts.JobTask{
			ID:      "active" + str,
			Type:    "test-action",
			UserID:  "user2",
			Payload: json.RawMessage(`{"command":"echo active` + str + `"}`),
		}
		taskJSON, err := json.Marshal(delayedTask)
		require.NoError(t, err)

		err = client.Enqueue(context.Background(), DelayJobs, delayStream, "test-action", taskJSON)
		require.NoError(t, err)
	}

	// Check that all messages were added
	msgs, err := rdb.XRange(context.Background(), delayStream, "-", "+").Result()
	require.NoError(t, err)
	assert.Len(t, msgs, 5)

	// Move all messages
	movedCount, err := client.MoveAllMessagesTransactional(context.Background(), DelayJobs, delayStream, QueueJobs, stream)
	require.NoError(t, err)
	assert.Equal(t, int64(5), movedCount)

	// Check that all messages moved
	delayLen, err := rdb.XLen(context.Background(), delayStream).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), delayLen)

	queueLen, err := rdb.XLen(context.Background(), stream).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(5), queueLen)

	// Check the target queue contents
	queueMsgs, err := rdb.XRange(context.Background(), stream, "-", "+").Result()
	require.NoError(t, err)
	assert.Len(t, queueMsgs, 5)

	// Check that all messages have attempts = 0
	for _, msg := range queueMsgs {
		assert.Equal(t, "0", msg.Values["_attempts"])
		assert.Equal(t, QueueJobs, msg.Values["_queue_type"])
	}
}

// TestStreamQueueAdapter_MoveAllMessagesTransactional_Idempotent checks
// that a repeated call of MoveAllMessagesTransactional creates no duplicates.
//
// Route: enqueue delay 3 -> move all -> move all (retry) -> delay = 0 and queue = 3
func TestStreamQueueAdapter_MoveAllMessagesTransactional_Idempotent(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)

	delayStream, _ := getQueueOrStreamName(client.GetTypeClient(), DelayJobs, "test-action")
	queueStream, _ := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")

	for i := 0; i < 3; i++ {
		task := contracts.JobTask{
			ID:      fmt.Sprintf("all-idempotent-%d", i),
			Type:    "test-action",
			UserID:  "user2",
			Payload: json.RawMessage(`{"command":"echo all"}`),
		}
		taskJSON, err := json.Marshal(task)
		require.NoError(t, err)

		err = client.Enqueue(context.Background(), DelayJobs, delayStream, "test-action", taskJSON)
		require.NoError(t, err)
	}

	// First call
	movedCount1, err := client.MoveAllMessagesTransactional(context.Background(), DelayJobs, delayStream, QueueJobs, queueStream)
	require.NoError(t, err)
	assert.Equal(t, int64(3), movedCount1)

	queueLen, err := rdb.XLen(context.Background(), queueStream).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(3), queueLen)

	queueMsgs, _ := rdb.XRange(context.Background(), queueStream, "-", "+").Result()
	for _, msg := range queueMsgs {
		assert.NotEmpty(t, msg.Values["_transfer_id"], "every message must have a _transfer_id")
	}

	// Second call (retry simulation)
	movedCount2, err := client.MoveAllMessagesTransactional(context.Background(), DelayJobs, delayStream, QueueJobs, queueStream)
	require.NoError(t, err)
	assert.Equal(t, int64(0), movedCount2, "a repeated call does not move anything")

	queueLenAfter, err := rdb.XLen(context.Background(), queueStream).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(3), queueLenAfter, "there are no duplicates")
}

// TestStreamQueueAdapter_ProcessDeadLetterQueueTransactional checks processing of an invalid DLQ
// record: the reason is updated to the current one and the record stays in the DLQ.
//
// Route: invalid task in DLQ -> ProcessDeadLetterQueueTransactional -> invalid task stays in DLQ with updated error
func TestStreamQueueAdapter_ProcessDeadLetterQueueTransactional(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)

	dlqStream, _ := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	mainStream, _ := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")

	// Create an invalid task (unknown type) with a STALE reason: the pass must
	// rewrite the record — update reason/error and leave the idempotency marker
	invalidTask := contracts.JobTask{
		ID:      "invalid-1",
		Type:    "unknown-action",
		UserID:  "user1",
		Payload: json.RawMessage(`{"command":"echo invalid"}`),
	}
	invalidTaskJSON, err := json.Marshal(invalidTask)
	require.NoError(t, err)

	dlTaskJSON, err := contracts.DataToDeadLetterTask(string(invalidTaskJSON), contracts.DeadLetterReasonPayloadError, errors.New("previous failure"))
	require.NoError(t, err)

	// Add to the DLQ
	_, err = rdb.XAdd(context.Background(), &redis.XAddArgs{
		Stream: dlqStream,
		Values: map[string]interface{}{
			"data":        string(dlTaskJSON),
			"_dead_at":    time.Now().Unix(),
			"_queue_type": DeadLetterJobs,
			"_attempts":   0,
		},
	}).Result()
	require.NoError(t, err)

	// Check that the message is in the DLQ
	msgs, err := rdb.XRange(context.Background(), dlqStream, "-", "+").Result()
	require.NoError(t, err)
	assert.Len(t, msgs, 1)

	// The pass boundary is the XLEN snapshot: a rewritten copy gets an ID greater than all existing ones and
	// falls beyond the boundary. We count XRANGE calls: without the boundary the pass would read its own copies
	readHook := newDLQWriteCounter(streamCmdXRange)
	rdb.AddHook(readHook)

	// Process the DLQ
	processed, moved, err := client.ProcessDeadLetterQueueTransactional(context.Background(), dlqStream, mainStream)
	require.NoError(t, err)
	assert.Equal(t, 1, processed)
	assert.Equal(t, 0, moved) // An invalid state must not be moved
	assert.Equal(t, map[string]int{streamCmdXRange: 1}, readHook.snapshot(),
		"the pass reads the snapshot once: copies created during the pass are handled by the next pass")

	// Check that the message stayed in the DLQ with the updated error
	msgsAfter, err := rdb.XRange(context.Background(), dlqStream, "-", "+").Result()
	require.NoError(t, err)
	assert.Len(t, msgsAfter, 1)

	// Check that the error is updated
	var deadLetter contracts.JobDeadLetterTask
	err = json.Unmarshal([]byte(msgsAfter[0].Values["data"].(string)), &deadLetter)
	require.NoError(t, err)
	assert.Equal(t, deadLetter.Error, contracts.ErrUndefinedTypeTask.Error())
	assert.Equal(t, string(contracts.DeadLetterReasonUndefinedType), deadLetter.Reason,
		"the reason is updated to the current one")
	assert.NotEmpty(t, msgsAfter[0].Values["_transfer_id"], "the rewritten record gets the idempotency marker")

	// Check that the main queue is empty
	mainLen, err := rdb.XLen(context.Background(), mainStream).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), mainLen)
}

// TestStreamQueueAdapter_ProcessDeadLetterQueueTransactional_Idempotent checks
// that a repeated call of ProcessDeadLetterQueueTransactional creates no duplicates.
//
// Scenario 1: a valid message → Main (on retry it is not duplicated in Main and not left in the DLQ)
// Scenario 2: an invalid message with an already current reason stays in the DLQ as is:
// it is re-read but not rewritten (the same ID and values), no duplicates
func TestStreamQueueAdapter_ProcessDeadLetterQueueTransactional_Idempotent(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)

	dlqStream, _ := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	mainStream, _ := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")

	t.Run("valid_to_main", func(t *testing.T) {
		// Clear before the subtest
		rdb.Del(context.Background(), dlqStream, mainStream)

		// Create a valid task in the DLQ
		validTask := contracts.JobTask{
			ID:      "valid-dlq",
			Type:    "test-action",
			UserID:  "user1",
			Payload: json.RawMessage(`{"command":"echo valid"}`),
		}
		validTaskJSON, err := json.Marshal(validTask)
		require.NoError(t, err)

		dlTaskJSON, err := contracts.DataToDeadLetterTask(string(validTaskJSON), contracts.DeadLetterReasonPayloadError, fmt.Errorf("some error"))
		require.NoError(t, err)

		_, err = rdb.XAdd(context.Background(), &redis.XAddArgs{
			Stream: dlqStream,
			Values: map[string]interface{}{
				"data":        string(dlTaskJSON),
				"_dead_at":    time.Now().Unix(),
				"_queue_type": DeadLetterJobs,
				"_attempts":   0,
			},
		}).Result()
		require.NoError(t, err)

		// First call
		processed1, moved1, err := client.ProcessDeadLetterQueueTransactional(context.Background(), dlqStream, mainStream)
		require.NoError(t, err)
		assert.Equal(t, 1, processed1)
		assert.Equal(t, 1, moved1)

		// Check: 1 in main, 0 in the DLQ
		mainLen1, _ := rdb.XLen(context.Background(), mainStream).Result()
		assert.Equal(t, int64(1), mainLen1)
		dlqLen1, _ := rdb.XLen(context.Background(), dlqStream).Result()
		assert.Equal(t, int64(0), dlqLen1)

		mainMsgs, _ := rdb.XRange(context.Background(), mainStream, "-", "+").Result()
		require.Len(t, mainMsgs, 1)
		assert.NotEmpty(t, mainMsgs[0].Values["_transfer_id"], "there must be a _transfer_id")

		// Second call
		processed2, moved2, err := client.ProcessDeadLetterQueueTransactional(context.Background(), dlqStream, mainStream)
		require.NoError(t, err)
		assert.Equal(t, 0, processed2)
		assert.Equal(t, 0, moved2)

		// Check that there are no duplicates
		mainLen2, _ := rdb.XLen(context.Background(), mainStream).Result()
		assert.Equal(t, int64(1), mainLen2, "there must be no duplicates in main")
		dlqLen2, _ := rdb.XLen(context.Background(), dlqStream).Result()
		assert.Equal(t, int64(0), dlqLen2)
	})

	t.Run("invalid_update_dlq", func(t *testing.T) {
		// Clear before the subtest
		rdb.Del(context.Background(), dlqStream, mainStream)

		// Create an invalid task in the DLQ
		invalidTask := contracts.JobTask{
			ID:      "invalid-dlq",
			Type:    "unknown-action",
			UserID:  "user1",
			Payload: json.RawMessage(`{"command":"echo invalid"}`),
		}
		invalidTaskJSON, err := json.Marshal(invalidTask)
		require.NoError(t, err)

		dlTaskJSON, err := contracts.DataToDeadLetterTask(string(invalidTaskJSON), contracts.DeadLetterReasonUndefinedType, contracts.ErrUndefinedTypeTask)
		require.NoError(t, err)

		_, err = rdb.XAdd(context.Background(), &redis.XAddArgs{
			Stream: dlqStream,
			Values: map[string]interface{}{
				"data":        string(dlTaskJSON),
				"_dead_at":    time.Now().Unix(),
				"_queue_type": DeadLetterJobs,
				"_attempts":   0,
			},
		}).Result()
		require.NoError(t, err)

		// First call
		processed1, moved1, err := client.ProcessDeadLetterQueueTransactional(context.Background(), dlqStream, mainStream)
		require.NoError(t, err)
		assert.Equal(t, 1, processed1)
		assert.Equal(t, 0, moved1) // An invalid one is not moved

		// Check: 0 in main, 1 in the DLQ
		mainLen1, _ := rdb.XLen(context.Background(), mainStream).Result()
		assert.Equal(t, int64(0), mainLen1)
		dlqLen1, _ := rdb.XLen(context.Background(), dlqStream).Result()
		assert.Equal(t, int64(1), dlqLen1)

		firstPass, _ := rdb.XRange(context.Background(), dlqStream, "-", "+").Result()
		require.Len(t, firstPass, 1)

		// Second call: the record with the previous reason is re-read but changes nothing
		processed2, moved2, err := client.ProcessDeadLetterQueueTransactional(context.Background(), dlqStream, mainStream)
		require.NoError(t, err)
		assert.Equal(t, 1, processed2, "the record is inspected — but there is nothing to rewrite")
		assert.Equal(t, 0, moved2)

		// Check that there are no duplicates and the DLQ still has 1 message
		mainLen2, _ := rdb.XLen(context.Background(), mainStream).Result()
		assert.Equal(t, int64(0), mainLen2)
		dlqLen2, _ := rdb.XLen(context.Background(), dlqStream).Result()
		assert.Equal(t, int64(1), dlqLen2, "there must be no duplicates in the DLQ")

		// The record is not rewritten: the same IDs and values (otherwise the stream would grow with copies on every pass)
		msgs, _ := rdb.XRange(context.Background(), dlqStream, "-", "+").Result()
		require.Len(t, msgs, 1)
		assert.Equal(t, firstPass, msgs, "a record with the previous reason stays as is")
	})
}

// TestStreamQueueAdapter_MoveToDeadLetter checks that the message reaches the DLQ in the required format
//
// Route: taskJSON + QueueMessage -> moveToDeadLetterInternal -> DLQ has 1 record with _attempts=2, _dead_at, _original_id
func TestStreamQueueAdapter_MoveToDeadLetter(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)

	// Create a task
	task := contracts.JobTask{
		ID:      "dlq-1",
		Type:    "test-action",
		UserID:  "user3",
		Payload: json.RawMessage(`{"command":"echo dlq-1"}`),
	}
	taskJSON, err := json.Marshal(task)
	require.NoError(t, err)

	// Create a QueueMessage to move to the DLQ
	queueMsg := &contracts.QueueMessage{
		ID:   "test-msg-id",
		Data: taskJSON,
		Metadata: &contracts.QueueMessageMetadata{
			Attempts: 2,
		},
	}

	// Call the internal method
	err = client.(*StreamQueueAdapter).moveToDeadLetterInternal(context.Background(), queueMsg, contracts.ErrUndefinedTypeTask)
	require.NoError(t, err)

	// Check that the task reached the DLQ
	dlqStream, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	msgs, err := rdb.XRange(context.Background(), dlqStream, "-", "+").Result()
	require.NoError(t, err)
	assert.Len(t, msgs, 1)

	// Check the structure
	var deadLetter contracts.JobDeadLetterTask
	err = json.Unmarshal([]byte(msgs[0].Values["data"].(string)), &deadLetter)
	require.NoError(t, err)
	assert.Equal(t, contracts.ErrUndefinedTypeTask.Error(), deadLetter.Error)

	// Check the metadata
	assert.Equal(t, "2", msgs[0].Values["_attempts"])
	assert.NotNil(t, msgs[0].Values["_dead_at"])
	assert.Equal(t, DeadLetterJobs, msgs[0].Values["_queue_type"])
	assert.Equal(t, "test-msg-id", msgs[0].Values["_original_id"])
}

// TestStreamQueueAdapter_GetQueueLength checks reading the queue length
func TestStreamQueueAdapter_GetQueueLength(t *testing.T) {
	client, _, _ := setupStreamAdapterTest(t)

	stream, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	// Initially the length is 0
	length, err := client.GetQueueLength(context.Background(), stream)
	require.NoError(t, err)
	assert.Equal(t, int64(0), length)

	for i := 0; i < 3; i++ {
		str := string(rune('0' + i))
		task := contracts.JobTask{
			ID:      "task-" + str,
			Type:    "test-action",
			UserID:  "user2",
			Payload: json.RawMessage(`{"command":"echo test"}`),
		}
		taskJSON, err := json.Marshal(task)
		require.NoError(t, err)

		err = client.Enqueue(context.Background(), QueueJobs, stream, "", taskJSON)
		require.NoError(t, err)
	}

	// Check the length
	length, err = client.GetQueueLength(context.Background(), stream)
	require.NoError(t, err)
	assert.Equal(t, int64(3), length)
}

// TestStreamQueueAdapter_EnqueueWithMeta checks writing with metadata
func TestStreamQueueAdapter_EnqueueWithMeta(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)

	stream, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	taskJSON := []byte(`{"id":"test","type":"test-action"}`)
	meta := &contracts.QueueMessageMetadata{
		Attempts: 5,
	}

	err = client.EnqueueWithMeta(context.Background(), QueueJobs, stream, "", taskJSON, meta)
	require.NoError(t, err)

	msgs, err := rdb.XRange(context.Background(), stream, "-", "+").Result()
	require.NoError(t, err)
	assert.Len(t, msgs, 1)

	// Check that attempts is set to 5
	assert.Equal(t, "5", msgs[0].Values["_attempts"])
	assert.Equal(t, string(taskJSON), msgs[0].Values["data"])
	assert.Equal(t, QueueJobs, msgs[0].Values["_queue_type"])
}

// TestStreamQueueAdapter_NackFunc checks the Nack function (returns the message and increments attempts)
func TestStreamQueueAdapter_NackFunc(t *testing.T) {
	client, _, _ := setupStreamAdapterTest(t)

	stream, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	taskJSON := []byte(`{"id":"test","type":"test-action"}`)

	// Add the message
	err = client.Enqueue(context.Background(), QueueJobs, stream, "", taskJSON)
	require.NoError(t, err)

	// Receive the message
	msg, err := client.Dequeue(context.Background(), QueueJobs, stream)
	require.NoError(t, err)
	assert.NotNil(t, msg)

	// Check that attempts = 0
	assert.Equal(t, 0, msg.Metadata.Attempts)

	// Call Nack
	err = msg.NackFunc()
	require.NoError(t, err)

	// Read the new message
	msg2, err := client.DequeueWithMeta(context.Background(), QueueJobs, stream)
	require.NoError(t, err)

	// Check that attempts increased
	assert.Equal(t, 1, msg2.Metadata.Attempts)
	assert.Equal(t, taskJSON, msg2.Data)
}

// TestStreamQueueAdapter_NackFunc_Idempotent checks
// that a repeated call of NackFunc does not create a duplicate message.
//
// Route: enqueue -> dequeue -> nack -> nack (retry) -> queue = 1 and attempts = 1
func TestStreamQueueAdapter_NackFunc_Idempotent(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)

	stream, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	taskJSON := []byte(`{"id":"idempotent-nack","type":"test-action"}`)

	// Add the message
	err = client.Enqueue(context.Background(), QueueJobs, stream, "", taskJSON)
	require.NoError(t, err)

	// Receive the message
	msg, err := client.Dequeue(context.Background(), QueueJobs, stream)
	require.NoError(t, err)
	assert.NotNil(t, msg)

	// First Nack
	err = msg.NackFunc()
	require.NoError(t, err)

	// Check that there is one message in the queue
	msgs1, err := rdb.XRange(context.Background(), stream, "-", "+").Result()
	require.NoError(t, err)
	assert.Len(t, msgs1, 1)
	assert.Equal(t, "1", msgs1[0].Values["_attempts"])
	assert.NotEmpty(t, msgs1[0].Values["_transfer_id"], "there must be a _transfer_id after Nack")

	// Second Nack (retry simulation)
	err = msg.NackFunc()
	require.NoError(t, err)

	// Check that no duplicate is created
	msgs2, err := rdb.XRange(context.Background(), stream, "-", "+").Result()
	require.NoError(t, err)
	assert.Len(t, msgs2, 1, "there must be no duplicates on a repeated Nack")
	assert.Equal(t, "1", msgs2[0].Values["_attempts"], "attempts must not grow on a repeated Nack")
}

// TestStreamQueueAdapter_AckFunc_Idempotent checks
// that a repeated call of AckFunc does not fail or cause problems.
//
// Route: enqueue -> dequeue -> ack -> ack (retry) -> queue = 0
func TestStreamQueueAdapter_AckFunc_Idempotent(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)

	stream, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	taskJSON := []byte(`{"id":"idempotent-ack","type":"test-action"}`)

	// Add the message
	err = client.Enqueue(context.Background(), QueueJobs, stream, "", taskJSON)
	require.NoError(t, err)

	// Receive the message
	msg, err := client.Dequeue(context.Background(), QueueJobs, stream)
	require.NoError(t, err)
	assert.NotNil(t, msg)

	// First Ack
	err = msg.AckFunc()
	require.NoError(t, err)

	// Check that the queue is empty
	msgs1, err := rdb.XRange(context.Background(), stream, "-", "+").Result()
	require.NoError(t, err)
	assert.Len(t, msgs1, 0)

	// Second Ack (retry simulation)
	err = msg.AckFunc()
	require.NoError(t, err)

	// Check that the queue is still empty
	msgs2, err := rdb.XRange(context.Background(), stream, "-", "+").Result()
	require.NoError(t, err)
	assert.Len(t, msgs2, 0)
}

// TestStreamQueueAdapter_ReplaceMessage checks replacing a message by Stream ID
func TestStreamQueueAdapter_ReplaceMessage(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)
	adapter := client.(*StreamQueueAdapter)

	dlqStream, _ := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")

	oldData, _ := json.Marshal(map[string]string{"id": "old-id", "type": "test-action", "user_id": "u1"})
	msgID, err := rdb.XAdd(context.Background(), &redis.XAddArgs{
		Stream: dlqStream,
		Values: map[string]interface{}{"data": string(oldData), "_queue_type": DeadLetterJobs, "_attempts": 0},
	}).Result()
	require.NoError(t, err)

	newData, _ := json.Marshal(map[string]interface{}{"id": "old-id", "type": "fixed-action", "user_id": "u1", "payload": map[string]string{"cmd": "test"}})
	err = adapter.ReplaceMessage(context.Background(), dlqStream, msgID, newData)
	require.NoError(t, err)

	msgs, _ := rdb.XRange(context.Background(), dlqStream, "-", "+").Result()
	assert.Len(t, msgs, 1)
	assert.Equal(t, string(newData), msgs[0].Values["data"])
}

// TestStreamQueueAdapter_ReplaceMessage_NotFound checks the error on a non-existent ID
func TestStreamQueueAdapter_ReplaceMessage_NotFound(t *testing.T) {
	client, _, _ := setupStreamAdapterTest(t)
	adapter := client.(*StreamQueueAdapter)

	dlqStream, _ := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	err := adapter.ReplaceMessage(context.Background(), dlqStream, "99999999-0", []byte(`{}`))
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

// TestStreamQueueAdapter_ProcessStaleMessages checks processing of stale messages
//
// Route: enqueue → XReadGroup (pending, _attempts=0) → processStaleMessages → re-deliver (attempts=1) → AckFunc → cleanup →
// -> XAdd with _attempts=2 → XReadGroup (pending) → processStaleMessages → DLQ
func TestStreamQueueAdapter_ProcessStaleMessages(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)
	adapter := client.(*StreamQueueAdapter)

	stream, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	groupName := adapter.consumerName + "-group"

	task := contracts.JobTask{
		ID:      "stale-task",
		Type:    "test-action",
		UserID:  "user1",
		Payload: json.RawMessage(`{"command":"echo stale"}`),
	}
	taskJSON, err := json.Marshal(task)
	require.NoError(t, err)

	err = client.Enqueue(context.Background(), QueueJobs, stream, "test-action", taskJSON)
	require.NoError(t, err)

	// Check that the message is in the stream
	msgs, err := rdb.XRange(context.Background(), stream, "-", "+").Result()
	require.NoError(t, err)
	assert.Len(t, msgs, 1)

	// Take the message (it becomes pending)
	streams, err := rdb.XReadGroup(context.Background(), &redis.XReadGroupArgs{
		Group:    groupName,
		Consumer: adapter.consumerName,
		Streams:  []string{stream, ">"},
		Count:    1,
		Block:    0,
	}).Result()
	require.NoError(t, err)
	require.Len(t, streams, 1)
	require.Len(t, streams[0].Messages, 1)

	// Check that the message is in Pending
	pending, err := rdb.XPending(context.Background(), stream, groupName).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), pending.Count)

	time.Sleep(100 * time.Millisecond)

	// Take the stale message
	staleMsg, err := adapter.processStaleMessages(context.Background(), stream, groupName)
	require.NoError(t, err)
	assert.NotNil(t, staleMsg)
	assert.Equal(t, 1, staleMsg.Metadata.Attempts)

	// Cleanup
	err = staleMsg.AckFunc()
	require.NoError(t, err)

	// Test 2: a message with _attempts = 2 → processStaleMessages → attempts = 3 (DLQ)
	// Add directly with _attempts = 2
	_, err = rdb.XAdd(context.Background(), &redis.XAddArgs{
		Stream: stream,
		Values: map[string]interface{}{
			"data":         string(taskJSON),
			"_attempts":    2,
			"_enqueued_at": time.Now().Unix(),
			"_queue_type":  QueueJobs,
			"_action":      "test-action",
		},
	}).Result()
	require.NoError(t, err)

	// Take the message (it becomes pending)
	streams, err = rdb.XReadGroup(context.Background(), &redis.XReadGroupArgs{
		Group:    groupName,
		Consumer: adapter.consumerName,
		Streams:  []string{stream, ">"},
		Count:    1,
		Block:    100 * time.Millisecond,
	}).Result()
	require.NoError(t, err)
	require.Len(t, streams, 1)
	require.Len(t, streams[0].Messages, 1)

	time.Sleep(100 * time.Millisecond)

	staleMsg2, err := adapter.processStaleMessages(context.Background(), stream, groupName)
	require.NoError(t, err)
	assert.Nil(t, staleMsg2) // went to the DLQ, not returned
}

// TestStreamQueueAdapter_StaleMessageToDLQ checks that a stale message over the attempt limit goes to the DLQ
//
// Route: XAdd with _attempts=3 → XReadGroup (pending) → processStaleMessages → DLQ
func TestStreamQueueAdapter_StaleMessageToDLQ(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)
	withHintTTL(t, 48*time.Hour)
	adapter := client.(*StreamQueueAdapter)

	stream, _ := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	dlqStream, _ := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	groupName := adapter.consumerName + "-group"

	task := contracts.JobTask{
		ID:      "stale-task-dlq",
		Type:    "test-action",
		UserID:  "user1",
		Payload: json.RawMessage(`{"command":"echo stale"}`),
	}
	taskJSON, err := json.Marshal(task)
	require.NoError(t, err)

	// Add a message with attempts = 3 (already exceeded)
	_, err = rdb.XAdd(context.Background(), &redis.XAddArgs{
		Stream: stream,
		Values: map[string]interface{}{
			"data":         string(taskJSON),
			"_attempts":    3,
			"_enqueued_at": time.Now().Unix(),
			"_queue_type":  QueueJobs,
			"_action":      "test-action",
		},
	}).Result()
	require.NoError(t, err)

	// Take the message (it becomes pending)
	streams, err := rdb.XReadGroup(context.Background(), &redis.XReadGroupArgs{
		Group:    groupName,
		Consumer: adapter.consumerName,
		Streams:  []string{stream, ">"},
		Count:    1,
		Block:    100 * time.Millisecond,
	}).Result()

	require.NoError(t, err)
	require.Len(t, streams, 1)
	require.Len(t, streams[0].Messages, 1)

	time.Sleep(100 * time.Millisecond)

	msg, err := adapter.processStaleMessages(context.Background(), stream, groupName)
	require.NoError(t, err)
	assert.Nil(t, msg) // The message is not returned because it went to the dlq

	// Check that the message went to the DLQ
	dlqMsgs, err := rdb.XRange(context.Background(), dlqStream, "-", "+").Result()
	require.NoError(t, err)
	assert.Len(t, dlqMsgs, 1)

	// Check the DLQ message structure
	assert.Equal(t, "1", dlqMsgs[0].Values["_stale"])
	assert.Equal(t, "4", dlqMsgs[0].Values["_attempts"])
	assert.Equal(t, DeadLetterJobs, dlqMsgs[0].Values["_queue_type"])

	// Check that the message is removed from pending
	pendingAfter, err := rdb.XPending(context.Background(), stream, groupName).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), pendingAfter.Count)

	// Hint for the poll API: the stale path must leave the reason too — otherwise a task whose message
	// got stuck in pending and died by the attempt limit simply vanishes for the calling system (404)
	hintRaw, err := rdb.Get(context.Background(), hintKey("stale-task-dlq")).Bytes()
	require.NoError(t, err, "the stale message DLQ move must leave a hint for the poll API")

	var hint contracts.DLQHint
	require.NoError(t, json.Unmarshal(hintRaw, &hint))
	assert.Equal(t, "stale-task-dlq", hint.ID)
	assert.Equal(t, contracts.DeadLetterReasonAttemptsExhausted, hint.Reason)
}

// TestStreamQueueAdapter_Validate_EmptyID checks that a JobTask with an empty ID
// is rejected by the validator with ErrMissingFieldID.
func TestStreamQueueAdapter_Validate_EmptyID(t *testing.T) {
	client, _, _ := setupStreamAdapterTest(t)

	task := contracts.JobTask{
		ID:      "",
		Type:    "test-action",
		UserID:  "user1",
		Payload: json.RawMessage(`{"command":"echo test"}`),
	}
	taskJSON, _ := json.Marshal(task)

	adapter := client.(*StreamQueueAdapter)
	valid, _, validationErr := adapter.validator.validateAndPrepareJobTask(taskJSON, false)
	assert.False(t, valid, "Task with empty ID should be invalid")
	assert.Equal(t, contracts.ErrMissingFieldID, validationErr)
}

// TestStreamQueueAdapter_DataToDeadLetterTask_EmptyID checks that
// when a task with an empty ID is processed via the Stream adapter and ProcessDeadLetterQueueTransactional:
// 1. DataToDeadLetterTask generates a unique outer ID
// 2. The inner task keeps the original JobTask with an empty "id"
// 3. The error = ErrMissingFieldID
func TestStreamQueueAdapter_DataToDeadLetterTask_EmptyID(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)

	dlqStream, _ := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	mainStream, _ := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")

	// 1. Simulate: JobTask with an empty ID → DataToDeadLetterTask → XADD to the DLQ
	invalidTask := contracts.JobTask{
		ID:      "",
		Type:    "test-action",
		UserID:  "user1",
		Payload: json.RawMessage(`{"command":"echo invalid"}`),
	}
	invalidTaskJSON, _ := json.Marshal(invalidTask)

	dlTaskJSON, err := contracts.DataToDeadLetterTask(string(invalidTaskJSON), contracts.DeadLetterReasonValidationFailed, contracts.ErrMissingFieldID)
	require.NoError(t, err)

	// Check the structure BEFORE writing to the Stream
	var deadLetter contracts.JobDeadLetterTask
	err = json.Unmarshal(dlTaskJSON, &deadLetter)
	require.NoError(t, err)

	assert.NotEmpty(t, deadLetter.ID, "External DLQ ID must be generated")
	assert.Len(t, deadLetter.ID, 16, "Generated ID should be 16 hex chars (8 bytes)")
	assert.Equal(t, contracts.ErrMissingFieldID.Error(), deadLetter.Error)

	taskBytes, _ := json.Marshal(deadLetter.Task)
	assert.Contains(t, string(taskBytes), `"id":""`, "Inner task must preserve original empty ID")

	// 2. Write to the Stream DLQ and process via ProcessDeadLetterQueueTransactional
	_, err = rdb.XAdd(context.Background(), &redis.XAddArgs{
		Stream: dlqStream,
		Values: map[string]interface{}{
			"data":        string(dlTaskJSON),
			"_queue_type": DeadLetterJobs,
			"_attempts":   0,
		},
	}).Result()
	require.NoError(t, err)

	processed, moved, err := client.ProcessDeadLetterQueueTransactional(context.Background(), dlqStream, mainStream)
	require.NoError(t, err)
	assert.Equal(t, 1, processed)
	assert.Equal(t, 0, moved, "Empty ID task should not be moved to main queue")

	// 3. Check that the structure is preserved after reprocessing
	msgsAfter, err := rdb.XRange(context.Background(), dlqStream, "-", "+").Result()
	require.NoError(t, err)
	assert.Len(t, msgsAfter, 1)

	var deadLetterAfter contracts.JobDeadLetterTask
	err = json.Unmarshal([]byte(msgsAfter[0].Values["data"].(string)), &deadLetterAfter)
	require.NoError(t, err)

	// After reprocessing the ID is preserved (updateTaskWithError does not change the ID)
	assert.NotEmpty(t, deadLetterAfter.ID, "DLQ ID must be preserved after reprocessing")
	assert.Equal(t, contracts.ErrMissingFieldID.Error(), deadLetterAfter.Error)

	taskBytesAfter, _ := json.Marshal(deadLetterAfter.Task)
	assert.Contains(t, string(taskBytesAfter), `"id":""`, "Inner task must preserve empty ID after reprocessing")

	// The main queue must be empty
	mainLen, _ := rdb.XLen(context.Background(), mainStream).Result()
	assert.Equal(t, int64(0), mainLen)
}

// TestStreamQueueAdapter_MoveDLQMessagesByID checks moving selected messages from the DLQ
// by JobDeadLetterTask.id, extracting the inner task.
//
// Route: 3 DLQ messages -> MoveDLQMessagesByID (2 selected) -> 2 in main, 1 remains in DLQ
func TestStreamQueueAdapter_MoveDLQMessagesByID(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)

	dlqStream, _ := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	mainStream, _ := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")

	// Create 3 DLQ messages
	ids := make([]string, 0, 3)
	for i := 0; i < 3; i++ {
		task := contracts.JobTask{
			ID:     fmt.Sprintf("task-%d", i),
			Type:   "test-action",
			UserID: "user1",
		}
		data, _ := json.Marshal(task)

		deadLetterJSON, err := contracts.DataToDeadLetterTask(string(data), contracts.DeadLetterReasonUndefinedType, contracts.ErrUndefinedTypeTask)
		require.NoError(t, err)

		_, err = rdb.XAdd(context.Background(), &redis.XAddArgs{
			Stream: dlqStream,
			Values: map[string]interface{}{
				"data":        string(deadLetterJSON),
				"_queue_type": DeadLetterJobs,
				"_attempts":   0,
			},
		}).Result()
		require.NoError(t, err)

		var dlTask contracts.JobDeadLetterTask
		err = json.Unmarshal(deadLetterJSON, &dlTask)
		require.NoError(t, err)
		ids = append(ids, dlTask.ID)
	}

	// Move only the first 2
	movedCount, skipped, err := client.MoveDLQMessagesByID(context.Background(), dlqStream, mainStream, ids[:2])
	require.NoError(t, err)
	assert.Empty(t, skipped)
	assert.Equal(t, int64(2), movedCount)

	// Check: 2 in the main queue, 1 left in the DLQ
	mainLen, err := rdb.XLen(context.Background(), mainStream).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(2), mainLen)

	dlqLen, err := rdb.XLen(context.Background(), dlqStream).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), dlqLen)

	// Check that the main queue holds unwrapped JobTask (not JobDeadLetterTask)
	msgs, err := rdb.XRange(context.Background(), mainStream, "-", "+").Result()
	require.NoError(t, err)
	assert.NotEmpty(t, msgs)
	var movedTask contracts.JobTask
	err = json.Unmarshal([]byte(msgs[0].Values["data"].(string)), &movedTask)
	require.NoError(t, err)
	assert.NotEmpty(t, movedTask.ID)
	assert.Equal(t, "test-action", movedTask.Type)
}

// TestStreamQueueAdapter_AttemptsExhaustedReason: exceeding the attempt budget in the stream queue
// must give the attempts_exhausted reason in the DLQ and leave a hint for the poll API. Previously
// payload_error went out here, and the IS got "poll further" (InProgress) instead of terminal
// FailedInfra; the hint is the only way to learn about the failure, since no ActionExecution is created.
//
// Route: enqueue(_attempts = limit) -> Dequeue -> nil | DLQ: reason = attempts_exhausted, dlq:hint:<id>
func TestStreamQueueAdapter_AttemptsExhaustedReason(t *testing.T) {
	client, _, raw := setupStreamAdapterTest(t)
	withHintTTL(t, 48*time.Hour)
	ctx := context.Background()

	adapter, ok := client.(*StreamQueueAdapter)
	require.True(t, ok)

	limit := conf.Config.Redis.MaxAttemptsForMoveToDLQ

	stream, err := getQueueOrStreamName(adapter.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	dlqStream, err := getQueueOrStreamName(adapter.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	task := []byte(`{"id":"attempts-task","type":"test-action"}`)

	require.NoError(t, adapter.EnqueueWithMeta(ctx, QueueJobs, stream, "test-action", task,
		&contracts.QueueMessageMetadata{Attempts: limit}))

	msg, err := adapter.Dequeue(ctx, QueueJobs, stream)
	require.NoError(t, err)
	assert.Nil(t, msg, "an exhausted attempt budget must not reach the worker")

	entries, err := raw.XRange(ctx, dlqStream, "-", "+").Result()
	require.NoError(t, err)
	require.Len(t, entries, 1, "the message must end up in the DLQ")

	dataStr, _ := entries[0].Values["data"].(string)

	var dlqTask contracts.JobDeadLetterTask
	require.NoError(t, json.Unmarshal([]byte(dataStr), &dlqTask))
	assert.Equal(t, string(contracts.DeadLetterReasonAttemptsExhausted), dlqTask.Reason)

	// Hint for the poll API: the task is in the DLQ, no ActionExecution will appear
	hintRaw, err := raw.Get(ctx, hintKey("attempts-task")).Bytes()
	require.NoError(t, err, "the DLQ move must leave a hint for the poll API")

	var hint contracts.DLQHint
	require.NoError(t, json.Unmarshal(hintRaw, &hint))
	assert.Equal(t, "attempts-task", hint.ID)
	assert.Equal(t, contracts.DeadLetterReasonAttemptsExhausted, hint.Reason)
}
