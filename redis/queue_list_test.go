package redisclient

import (
	"context"
	"encoding/json"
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

// TestListQueueAdapter_Dequeue_RequeuesWhenAttemptsLookupFails: the message is already
// moved to processing, but the bookkeeping step after BLMOVE failed. It must return to the queue immediately,
// not hang until the next pod start.
//
// Route: enqueue -> attempts-key = string (WRONGTYPE) -> Dequeue → error; queue=1, processing=0
func TestListQueueAdapter_Dequeue_RequeuesWhenAttemptsLookupFails(t *testing.T) {
	client, _, raw := setupListAdapterTest(t)
	ctx := context.Background()

	task := contracts.JobTask{ID: "requeue-after-lookup-failure", Type: "test-action", Payload: json.RawMessage(`{}`)}
	data, err := json.Marshal(task)
	require.NoError(t, err)

	queue, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	require.NoError(t, client.Enqueue(ctx, QueueJobs, queue, "", data))

	// The attempts counter is a string instead of a hash: HGET returns WRONGTYPE after BLMOVE.
	require.NoError(t, raw.Set(ctx, attemptsKeyFor(queue), "not-a-hash", 0).Err())

	msg, err := client.Dequeue(ctx, QueueJobs, queue)
	require.Error(t, err, "the counter read error must be returned to the caller")
	require.Nil(t, msg)

	qLen, err := raw.LLen(ctx, queue).Result()
	require.NoError(t, err)
	assert.EqualValues(t, 1, qLen, "the message is returned to the queue")

	pLen, err := raw.LLen(ctx, processingKeyFor(queue)).Result()
	require.NoError(t, err)
	assert.EqualValues(t, 0, pLen, "processing is empty — the record is not stuck")
}

func setupListAdapterTest(t *testing.T) (contracts.QueueClient, *testutil.TestConfig, *redis.Client) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()
	config.WithQueueType("list")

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
			},
		},
	})

	env := testutil.NewMiniredisEnv(t)

	// Create the validator with actionProvider
	validator := NewJobValidator(testutil.NewTestActionProvider(config, nil))

	tr := testutil_observability.NewTestTracing(t)

	client := NewListQueueAdapter(env.RawClient, tr.SpanHelper, validator, env.Logger, nil)

	t.Cleanup(config.Cleanup)

	return client, config, env.RawClient
}

// TestListQueueAdapter_Enqueue_Dequeue checks queue write and read
//
// Route: taskJSON -> enqueue -> dequeue -> taskJSON
func TestListQueueAdapter_Enqueue_Dequeue(t *testing.T) {
	client, _, _ := setupListAdapterTest(t)

	activeTask := contracts.JobTask{
		ID:      "active",
		Type:    "test-action",
		UserID:  "user2",
		Payload: json.RawMessage(`{"command":"echo active"}`),
	}
	taskJSON, err := json.Marshal(activeTask)
	require.NoError(t, err)

	queue, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	err = client.Enqueue(context.Background(), QueueJobs, queue, "", taskJSON)
	require.NoError(t, err)

	msg, err := client.Dequeue(context.Background(), QueueJobs, queue)
	require.NoError(t, err)
	assert.NotNil(t, msg)
	assert.Equal(t, taskJSON, msg.Data)
	assert.Equal(t, QueueJobs, msg.Metadata.QueueType)
}

// TestListQueueAdapter_Dequeue_Empty checks reading from an empty queue
//
// Route: dequeue queue -> Check no error
func TestListQueueAdapter_Dequeue_Empty(t *testing.T) {
	client, _, _ := setupListAdapterTest(t)

	queue, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	// Attempt to take from an empty queue
	result, err := client.Dequeue(context.Background(), QueueJobs, queue)
	require.NoError(t, err)
	assert.Empty(t, result)
}

// TestListQueueAdapter_NackAfterContextCancel checks that the message returns
// to the queue via NackFunc even after context cancellation (graceful shutdown):
// BLMOVE has already moved the message to the processing list, and NackFunc must return it to the queue.
//
// Route: enqueue -> dequeue (BLMOVE → processing) -> cancel() -> NackFunc -> queue = 1
func TestListQueueAdapter_NackAfterContextCancel(t *testing.T) {
	client, _, _ := setupListAdapterTest(t)

	activeTask := contracts.JobTask{
		ID:      "active",
		Type:    "test-action",
		UserID:  "user2",
		Payload: json.RawMessage(`{"command":"echo active"}`),
	}
	taskJSON, err := json.Marshal(activeTask)
	require.NoError(t, err)

	queue, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	err = client.Enqueue(context.Background(), QueueJobs, queue, "", taskJSON)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	msg, err := client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	require.NotNil(t, msg)

	// Graceful shutdown simulation: the context is cancelled before the message is acknowledged/returned
	cancel()

	// Mechanism 1: NackFunc must return the message back despite the cancelled ctx
	err = msg.NackFunc()
	require.NoError(t, err)

	length, err := client.GetQueueLength(context.Background(), queue)
	require.NoError(t, err)
	assert.Equal(t, int64(1), length)
}

// TestListQueueAdapter_MoveMessageTransactional checks that writing to the delayed queue
// and then moving from it to the main queue runs without errors.
//
// Route: taskJSON -> enqueue delay -> move transaction from delay to queue -> taskJSON delay = 0 and queue = 1
func TestListQueueAdapter_MoveMessageTransactional(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)

	// Prepare the test data
	delayedTask := contracts.JobTask{
		ID:      "active",
		Type:    "test-action",
		UserID:  "user2",
		Payload: json.RawMessage(`{"command":"echo active"}`),
	}
	taskJSON, err := json.Marshal(delayedTask)
	require.NoError(t, err)

	delayQueueName, _ := getQueueOrStreamName(client.GetTypeClient(), DelayJobs, "test-action")
	queueName, _ := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")

	err = client.Enqueue(context.Background(), DelayJobs, delayQueueName, "test-action", taskJSON)
	require.NoError(t, err)

	// Move the message
	moved, err := client.MoveMessageTransactional(context.Background(), DelayJobs, delayQueueName, QueueJobs, queueName)
	require.NoError(t, err)
	assert.True(t, moved)

	// Check that the message moved
	// The source queue must be empty
	delayLen, err := rdb.LLen(context.Background(), delayQueueName).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), delayLen)

	// The target queue must have one entry
	queueLen, err := rdb.LLen(context.Background(), queueName).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), queueLen)
}

// TestListQueueAdapter_MoveAllMessagesTransactional checks that writing to the delayed queue
// and then moving all records from it to the main queue runs without errors.
//
// Route: taskJSON -> enqueue delay 5 records -> move transaction all from delay to queue -> taskJSON delay = 0 and queue = 5
func TestListQueueAdapter_MoveAllMessagesTransactional(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)

	delayQueueName, _ := getQueueOrStreamName(client.GetTypeClient(), DelayJobs, "test-action")
	queueName, _ := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")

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

		err = client.Enqueue(context.Background(), DelayJobs, delayQueueName, "test-action", taskJSON)
		require.NoError(t, err)
	}

	// Move all messages
	movedCount, err := client.MoveAllMessagesTransactional(context.Background(), DelayJobs, delayQueueName, QueueJobs, queueName)
	require.NoError(t, err)
	assert.Equal(t, int64(5), movedCount)

	// Check that all messages moved
	delayLen, err := rdb.LLen(context.Background(), delayQueueName).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), delayLen)

	queueLen, err := rdb.LLen(context.Background(), queueName).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(5), queueLen)
}

// TestListQueueAdapter_GetQueueLength checks reading the queue length
func TestListQueueAdapter_GetQueueLength(t *testing.T) {
	client, _, _ := setupListAdapterTest(t)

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

// TestListQueueAdapter_ProcessDeadLetterQueueTransactional checks processing of an invalid DLQ
// record: the reason is updated to the current one and the record stays in the DLQ.
//
// Route: invalid task in DLQ -> ProcessDeadLetterQueueTransactional -> invalid task stays in DLQ with updated error
func TestListQueueAdapter_ProcessDeadLetterQueueTransactional(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)

	dlqKey, _ := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	mainKey, _ := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")

	// Create an invalid task (unknown type)
	invalidTask := contracts.JobTask{
		ID:      "invalid-1",
		Type:    "unknown-action",
		UserID:  "user1",
		Payload: json.RawMessage(`{"command":"echo invalid"}`),
	}
	invalidTaskJSON, err := json.Marshal(invalidTask)
	require.NoError(t, err)

	dlTaskJSON, err := contracts.DataToDeadLetterTask(string(invalidTaskJSON), contracts.DeadLetterReasonUndefinedType, contracts.ErrUndefinedTypeTask)
	require.NoError(t, err)

	err = rdb.LPush(context.Background(), dlqKey, dlTaskJSON).Err()
	require.NoError(t, err)

	// Check that the message is in the DLQ
	tasks, err := rdb.LRange(context.Background(), dlqKey, 0, -1).Result()
	require.NoError(t, err)
	assert.Len(t, tasks, 1)

	// Process the DLQ
	processed, moved, err := client.ProcessDeadLetterQueueTransactional(context.Background(), dlqKey, mainKey)
	require.NoError(t, err)
	assert.Equal(t, 1, processed)
	assert.Equal(t, 0, moved) // An invalid state must not be moved

	// Check that the message stayed in the DLQ with the updated error
	tasksAfter, err := rdb.LRange(context.Background(), dlqKey, 0, -1).Result()
	require.NoError(t, err)
	assert.Len(t, tasksAfter, 1)

	// Check that the error is updated
	var deadLetter contracts.JobDeadLetterTask
	err = json.Unmarshal([]byte(tasksAfter[0]), &deadLetter)
	require.NoError(t, err)
	assert.Equal(t, deadLetter.Error, contracts.ErrUndefinedTypeTask.Error())

	// Check that the main queue is empty
	mainLen, err := rdb.LLen(context.Background(), mainKey).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), mainLen)
}

// TestListQueueAdapter_Validate_EmptyID checks that a JobTask with an empty ID
// is rejected by the validator with ErrMissingFieldID.
func TestListQueueAdapter_Validate_EmptyID(t *testing.T) {
	client, _, _ := setupListAdapterTest(t)

	task := contracts.JobTask{
		ID:      "",
		Type:    "test-action",
		UserID:  "user1",
		Payload: json.RawMessage(`{"command":"echo test"}`),
	}
	taskJSON, _ := json.Marshal(task)

	adapter := client.(*ListQueueAdapter)
	valid, _, validationErr := adapter.validator.validateAndPrepareJobTask(taskJSON, false)
	assert.False(t, valid, "Task with empty ID should be invalid")
	assert.Equal(t, contracts.ErrMissingFieldID, validationErr)
}

// TestListQueueAdapter_DataToDeadLetterTask_EmptyID checks that
// DataToDeadLetterTask generates a unique ID for the DLQ message
// while keeping the original task with the empty ID inside.
func TestListQueueAdapter_DataToDeadLetterTask_EmptyID(t *testing.T) {
	// JobTask with an empty ID
	invalidTask := contracts.JobTask{
		ID:      "",
		Type:    "test-action",
		UserID:  "user1",
		Payload: json.RawMessage(`{"command":"echo invalid"}`),
	}
	invalidTaskJSON, _ := json.Marshal(invalidTask)

	dlTaskJSON, err := contracts.DataToDeadLetterTask(string(invalidTaskJSON), contracts.DeadLetterReasonValidationFailed, contracts.ErrMissingFieldID)
	require.NoError(t, err)

	var deadLetter contracts.JobDeadLetterTask
	err = json.Unmarshal(dlTaskJSON, &deadLetter)
	require.NoError(t, err)

	// The outer DLQ ID must be generated (non-empty)
	assert.NotEmpty(t, deadLetter.ID, "DataToDeadLetterTask must generate a unique ID")
	assert.Len(t, deadLetter.ID, 16, "Generated ID should be 16 hex chars (8 bytes)")

	// The inner task keeps the original JobTask with the empty ID
	taskBytes, err := json.Marshal(deadLetter.Task)
	require.NoError(t, err)
	assert.Contains(t, string(taskBytes), `"id":""`, "Inner task must preserve original empty ID")
	assert.Contains(t, string(taskBytes), `"command":"echo invalid"`)

	// The error must be ErrMissingFieldID
	assert.Equal(t, contracts.ErrMissingFieldID.Error(), deadLetter.Error)

	// Check that DataToDeadLetterTask gives different IDs for the same data
	dlTaskJSON2, _ := contracts.DataToDeadLetterTask(string(invalidTaskJSON), contracts.DeadLetterReasonValidationFailed, contracts.ErrMissingFieldID)
	var deadLetter2 contracts.JobDeadLetterTask
	json.Unmarshal(dlTaskJSON2, &deadLetter2)
	assert.NotEqual(t, deadLetter.ID, deadLetter2.ID, "Each DLQ message must have a unique ID")
}

// TestListQueueAdapter_ReplaceMessage checks replacing a message by ID
func TestListQueueAdapter_ReplaceMessage(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)
	adapter := client.(*ListQueueAdapter)

	dlqKey, _ := getQueueOrStreamName(adapter.GetTypeClient(), DeadLetterJobs, "")

	// Add a message
	oldData, _ := json.Marshal(map[string]string{"id": "old-id", "type": "test-action"})
	err := rdb.LPush(context.Background(), dlqKey, string(oldData)).Err()
	require.NoError(t, err)

	// Replace
	newData, _ := json.Marshal(map[string]string{"id": "old-id", "type": "fixed-action", "payload": `{"cmd":"test"}`})
	err = adapter.ReplaceMessage(context.Background(), dlqKey, "old-id", newData)
	require.NoError(t, err)

	// Check: no old data, the new one is there
	msgs, _ := rdb.LRange(context.Background(), dlqKey, 0, -1).Result()
	assert.Len(t, msgs, 1)
	assert.JSONEq(t, string(newData), msgs[0])
}

// TestListQueueAdapter_ReplaceMessage_NotFound checks the error on a non-existent ID
func TestListQueueAdapter_ReplaceMessage_NotFound(t *testing.T) {
	client, _, _ := setupListAdapterTest(t)
	adapter := client.(*ListQueueAdapter)

	dlqKey, _ := getQueueOrStreamName(adapter.GetTypeClient(), DeadLetterJobs, "")

	err := adapter.ReplaceMessage(context.Background(), dlqKey, "non-existent", []byte(`{}`))
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

// TestListQueueAdapter_MoveDLQMessagesByID checks moving selected messages from the DLQ to the main queue
// by JobDeadLetterTask.id, extracting the inner task.
//
// Route: 3 DLQ messages -> MoveDLQMessagesByID (2 selected) -> 2 in main, 1 remains in DLQ
func TestListQueueAdapter_MoveDLQMessagesByID(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)

	dlqKey, _ := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	mainKey, _ := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")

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

		err = rdb.LPush(context.Background(), dlqKey, deadLetterJSON).Err()
		require.NoError(t, err)

		var dlTask contracts.JobDeadLetterTask
		err = json.Unmarshal(deadLetterJSON, &dlTask)
		require.NoError(t, err)
		ids = append(ids, dlTask.ID)
	}

	// Move only the first 2
	movedCount, skipped, err := client.MoveDLQMessagesByID(context.Background(), dlqKey, mainKey, ids[:2])
	require.NoError(t, err)
	assert.Empty(t, skipped)
	assert.Equal(t, int64(2), movedCount)

	// Check: 2 in the main queue, 1 left in the DLQ
	queueLen, err := client.GetQueueLength(context.Background(), mainKey)
	require.NoError(t, err)
	assert.Equal(t, int64(2), queueLen)

	dlqLen, err := client.GetQueueLength(context.Background(), dlqKey)
	require.NoError(t, err)
	assert.Equal(t, int64(1), dlqLen)

	// Check that the main queue holds unwrapped JobTask (not JobDeadLetterTask)
	data, err := rdb.RPop(context.Background(), mainKey).Result()
	require.NoError(t, err)
	var movedTask contracts.JobTask
	err = json.Unmarshal([]byte(data), &movedTask)
	require.NoError(t, err)
	assert.NotEmpty(t, movedTask.ID)
	assert.Equal(t, "test-action", movedTask.Type)
}

// seedStaleProcessing puts a message straight into the processing list with an expired timestamp —
// the "the process took the task and did not acknowledge it" state.
func seedStaleProcessing(t *testing.T, raw *redis.Client, queue, payload string, age time.Duration) {
	t.Helper()

	ctx := context.Background()
	require.NoError(t, raw.LPush(ctx, processingKeyFor(queue), payload).Err())
	require.NoError(t, raw.HSet(ctx, processingSinceKeyFor(queue), payload, time.Now().Add(-age).UnixMilli()).Err())
}

// withShortStaleTimeout temporarily sets a short idle timeout and long-polling: the test must not
// wait for the five-minute default and the 20-second BLMOVE.
func withShortStaleTimeout(t *testing.T, ttl, longPolling time.Duration) {
	t.Helper()

	oldTTL, oldPoll := conf.Config.Redis.StaleIdleTimeout, conf.Config.Redis.LongPolling
	conf.Config.Redis.StaleIdleTimeout = ttl
	conf.Config.Redis.LongPolling = longPolling

	t.Cleanup(func() {
		conf.Config.Redis.StaleIdleTimeout = oldTTL
		conf.Config.Redis.LongPolling = oldPoll
	})
}

// TestListQueueAdapter_Dequeue_ClaimsStaleProcessing — parity with stream: a "stuck" message
// is re-delivered from the processing list (processStaleMessages/XClaim), the attempt is incremented,
// idle is restarted, Ack cleans the bookkeeping keys.
func TestListQueueAdapter_Dequeue_ClaimsStaleProcessing(t *testing.T) {
	client, _, raw := setupListAdapterTest(t)
	ctx := context.Background()

	queue, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	task := contracts.JobTask{ID: "stale-claim-task", Type: "test-action", Payload: json.RawMessage(`{}`)}
	data, err := json.Marshal(task)
	require.NoError(t, err)

	seedStaleProcessing(t, raw, queue, string(data), time.Hour)
	withShortStaleTimeout(t, 200*time.Millisecond, 50*time.Millisecond)

	msg, err := client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	require.NotNil(t, msg, "stale-claim must return the stuck message")
	assert.Equal(t, "stale-claim-task", msg.ID)
	assert.Equal(t, 1, msg.Metadata.Attempts, "the attempt is incremented on claim")

	// idle is restarted: right after the claim the same message is not taken again
	again, err := client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	assert.Nil(t, again, "a freshly delivered message must not be taken again")

	require.NoError(t, msg.AckFunc())

	pLen, err := raw.LLen(ctx, processingKeyFor(queue)).Result()
	require.NoError(t, err)
	assert.EqualValues(t, 0, pLen, "Ack removes the message from processing")

	sinceExists, err := raw.HExists(ctx, processingSinceKeyFor(queue), string(data)).Result()
	require.NoError(t, err)
	assert.False(t, sinceExists, "Ack cleans the processing timestamp")
}

// TestListQueueAdapter_Dequeue_StaleExhaustedGoesToDLQ — same as stream: an exhausted attempt budget
// for a stale message sends it to the DLQ with the attempts_exhausted reason instead of leaving it in processing.
func TestListQueueAdapter_Dequeue_StaleExhaustedGoesToDLQ(t *testing.T) {
	client, _, raw := setupListAdapterTest(t)
	ctx := context.Background()

	queue, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	task := contracts.JobTask{ID: "stale-dlq-task", Type: "test-action", Payload: json.RawMessage(`{}`)}
	data, err := json.Marshal(task)
	require.NoError(t, err)

	seedStaleProcessing(t, raw, queue, string(data), time.Hour)
	require.NoError(t, raw.HSet(ctx, attemptsKeyFor(queue), "stale-dlq-task", conf.Config.Redis.MaxAttemptsForMoveToDLQ-1).Err())

	withShortStaleTimeout(t, 200*time.Millisecond, 50*time.Millisecond)

	msg, err := client.Dequeue(ctx, QueueJobs, queue)
	require.NoError(t, err)
	require.Nil(t, msg, "an exhausted stale message is not delivered for processing")

	dlqKey, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	entries, err := raw.LRange(ctx, dlqKey, 0, -1).Result()
	require.NoError(t, err)
	require.Len(t, entries, 1, "the message must go to the DLQ")
	assert.Contains(t, entries[0], string(contracts.DeadLetterReasonAttemptsExhausted))

	pLen, err := raw.LLen(ctx, processingKeyFor(queue)).Result()
	require.NoError(t, err)
	assert.EqualValues(t, 0, pLen, "the DLQ move removes the message from processing")
}

// TestListQueueAdapter_TakeOwnership_SurvivesCancelledContext — the bookkeeping part after BLMOVE
// (ownership mark + attempts read) must run on a detached ctx. Otherwise, on process shutdown
// the message stays in processing without an owner, and recovery waits for the TTL cleanup or
// the next restart.
func TestListQueueAdapter_TakeOwnership_SurvivesCancelledContext(t *testing.T) {
	client, _, raw := setupListAdapterTest(t)

	adapter := client.(*ListQueueAdapter)

	queue, err := getQueueOrStreamName(adapter.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	ctx := context.Background()
	member := `{"id":"cancelled-ctx-task","type":"test-action","payload":{}}`
	processingKey := processingKeyFor(queue)

	require.NoError(t, raw.LPush(ctx, processingKey, member).Err())

	// The parent ctx is already cancelled — exactly as at process shutdown.
	parentCtx, cancel := context.WithCancel(ctx)
	cancel()

	id, attempts, err := adapter.takeOwnership(parentCtx, queue, processingKey, member)
	require.NoError(t, err, "bookkeeping operations must not fail because of a cancelled ctx")
	assert.Equal(t, "cancelled-ctx-task", id)
	assert.Equal(t, 0, attempts)

	since, err := raw.HGet(ctx, processingSinceKeyFor(queue), member).Int64()
	require.NoError(t, err, "the ownership mark must be written with a cancelled ctx")
	assert.NotZero(t, since)
}
