package redisclient

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
)

// dedupTaskJSON builds a source task payload for DLQ dedup checks
func dedupTaskJSON(id, action string) string {
	return fmt.Sprintf(`{"id":%q,"user_id":"u","type":%q,"payload":{},"meta":{}}`, id, action)
}

// dedupDLQRecord builds a DLQ record the way production does (DataToDeadLetterTask):
// record id = task.id for a valid task id, otherwise a synthetic id
func dedupDLQRecord(t *testing.T, taskJSON string, cause error) []byte {
	t.Helper()

	record, err := contracts.DataToDeadLetterTask(taskJSON, contracts.DeadLetterReasonUndefinedType, cause)
	require.NoError(t, err)

	return record
}

func dedupDLQKey(t *testing.T, adapter contracts.QueueClient) string {
	t.Helper()

	dlq, err := getQueueOrStreamName(adapter.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	return dlq
}

func dedupRecordIDs(t *testing.T, ctx context.Context, adapter contracts.QueueClient, dlq string) []string {
	t.Helper()

	page, err := adapter.GetMessages(ctx, dlq, 1000, "")
	require.NoError(t, err)

	ids := make([]string, 0, len(page.Messages))
	for _, msg := range page.Messages {
		var record struct {
			ID string `json:"id"`
		}
		require.NoError(t, json.Unmarshal(msg.Data, &record))
		ids = append(ids, record.ID)
	}

	return ids
}

// TestListDLQDedup_RepeatTaskID checks list-mode DLQ dedup where record id = task.id:
// repeats of one task.id produce a single record, another task gets its own, and records with
// an invalid/missing task.id (synthetic id) are never deduplicated.
func TestListDLQDedup_RepeatTaskID(t *testing.T) {
	adapter, _, _ := setupListAdapterTest(t)
	ctx := context.Background()
	dlq := dedupDLQKey(t, adapter)

	task := dedupTaskJSON("dedup-task-1", "test-action")
	added, err := adapter.EnqueueDeadLetter(ctx, dlq, dedupDLQRecord(t, task, contracts.ErrUndefinedTypeTask))
	require.NoError(t, err)
	assert.True(t, added)

	for i := 0; i < 5; i++ {
		added, err = adapter.EnqueueDeadLetter(ctx, dlq, dedupDLQRecord(t, task, contracts.ErrUndefinedTypeTask))
		require.NoError(t, err)
		assert.False(t, added, "repeating task.id does not add a DLQ record")
	}

	n, err := adapter.GetQueueLength(ctx, dlq)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n, "repeats of one task.id → one DLQ record")

	ids := dedupRecordIDs(t, ctx, adapter, dlq)
	require.Len(t, ids, 1)
	assert.Equal(t, "dedup-task-1", ids[0], "the DLQ record id equals task.id")

	added, err = adapter.EnqueueDeadLetter(ctx, dlq, dedupDLQRecord(t, dedupTaskJSON("dedup-task-2", "test-action"), contracts.ErrUndefinedTypeTask))
	require.NoError(t, err)
	assert.True(t, added, "another task — a separate record")

	// invalid_json: task is a string, task.id cannot be extracted → synthetic id, no dedup
	broken := dedupDLQRecord(t, "broken-json", contracts.ErrUnrecognizedFormatJSON)
	added, err = adapter.EnqueueDeadLetter(ctx, dlq, broken)
	require.NoError(t, err)
	assert.True(t, added)
	added, err = adapter.EnqueueDeadLetter(ctx, dlq, broken)
	require.NoError(t, err)
	assert.True(t, added, "a record with a synthetic id is not deduplicated")

	// invalid_id: the task id is not DNS-1123 → synthetic id, no dedup
	invalidID := dedupDLQRecord(t, dedupTaskJSON("BAD_ID", "test-action"), contracts.ErrUndefinedTypeTask)
	added, err = adapter.EnqueueDeadLetter(ctx, dlq, invalidID)
	require.NoError(t, err)
	assert.True(t, added)
	added, err = adapter.EnqueueDeadLetter(ctx, dlq, invalidID)
	require.NoError(t, err)
	assert.True(t, added, "an invalid task.id is not deduplicated")

	n, err = adapter.GetQueueLength(ctx, dlq)
	require.NoError(t, err)
	assert.Equal(t, int64(6), n)
}

// TestStreamDLQDedup_RepeatTaskID is the same contract for the stream adapter
// (record id = task.id, liveness is verified via XRANGE).
func TestStreamDLQDedup_RepeatTaskID(t *testing.T) {
	adapter, _, rdb := setupStreamAdapterTest(t)
	ctx := context.Background()
	dlq := dedupDLQKey(t, adapter)

	task := dedupTaskJSON("dedup-task-1", "test-action")
	added, err := adapter.EnqueueDeadLetter(ctx, dlq, dedupDLQRecord(t, task, contracts.ErrUndefinedTypeTask))
	require.NoError(t, err)
	assert.True(t, added)

	for i := 0; i < 5; i++ {
		added, err = adapter.EnqueueDeadLetter(ctx, dlq, dedupDLQRecord(t, task, contracts.ErrUndefinedTypeTask))
		require.NoError(t, err)
		assert.False(t, added, "repeating task.id does not add a DLQ record")
	}

	n, err := rdb.XLen(ctx, dlq).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), n, "repeats of one task.id → one DLQ-stream record")

	added, err = adapter.EnqueueDeadLetter(ctx, dlq, dedupDLQRecord(t, dedupTaskJSON("dedup-task-2", "test-action"), contracts.ErrUndefinedTypeTask))
	require.NoError(t, err)
	assert.True(t, added)

	// invalid_json — synthetic id, no dedup
	broken := dedupDLQRecord(t, "broken-json", contracts.ErrUnrecognizedFormatJSON)
	added, err = adapter.EnqueueDeadLetter(ctx, dlq, broken)
	require.NoError(t, err)
	assert.True(t, added)
	added, err = adapter.EnqueueDeadLetter(ctx, dlq, broken)
	require.NoError(t, err)
	assert.True(t, added)

	n, err = rdb.XLen(ctx, dlq).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(4), n)
}

// TestListDLQDedup_FreedAfterDelete checks that deleting a DLQ record frees its task.id:
// the next failure of the same task adds a record again (by-id is dropped, including a stale
// by-id entry for a record that no longer exists).
func TestListDLQDedup_FreedAfterDelete(t *testing.T) {
	adapter, _, rdb := setupListAdapterTest(t)
	ctx := context.Background()
	dlq := dedupDLQKey(t, adapter)
	task := dedupTaskJSON("dedup-task-1", "test-action")

	added, err := adapter.EnqueueDeadLetter(ctx, dlq, dedupDLQRecord(t, task, contracts.ErrUndefinedTypeTask))
	require.NoError(t, err)
	require.True(t, added)

	deleted, err := adapter.DeleteMessages(ctx, dlq, []string{"dedup-task-1"})
	require.NoError(t, err)
	require.Equal(t, int64(1), deleted)

	added, err = adapter.EnqueueDeadLetter(ctx, dlq, dedupDLQRecord(t, task, contracts.ErrUndefinedTypeTask))
	require.NoError(t, err)
	assert.True(t, added, "after the record is deleted the task enters the DLQ again")

	// a stale by-id reference (no record in the queue) is also removed by id deletion
	require.NoError(t, rdb.HSet(ctx, byIDIndexKeyFor(dlq), "stale-task", `{"id":"stale-task"}`).Err())
	deleted, err = adapter.DeleteMessages(ctx, dlq, []string{"stale-task"})
	require.NoError(t, err)
	assert.Equal(t, int64(0), deleted)

	added, err = adapter.EnqueueDeadLetter(ctx, dlq,
		dedupDLQRecord(t, dedupTaskJSON("stale-task", "test-action"), contracts.ErrUndefinedTypeTask))
	require.NoError(t, err)
	assert.True(t, added, "a stale by-id reference does not suppress the record after Delete")
}

// TestListDLQDedup_FreedAfterRequeue checks that manual requeue frees the task.id.
func TestListDLQDedup_FreedAfterRequeue(t *testing.T) {
	adapter, _, _ := setupListAdapterTest(t)
	ctx := context.Background()
	dlq := dedupDLQKey(t, adapter)
	main, err := getQueueOrStreamName(adapter.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)
	task := dedupTaskJSON("dedup-task-1", "test-action")

	added, err := adapter.EnqueueDeadLetter(ctx, dlq, dedupDLQRecord(t, task, contracts.ErrUndefinedTypeTask))
	require.NoError(t, err)
	require.True(t, added)

	moved, skipped, err := adapter.MoveDLQMessagesByID(ctx, dlq, main, []string{"dedup-task-1"})
	require.NoError(t, err)
	require.Equal(t, int64(1), moved)
	require.Empty(t, skipped)

	added, err = adapter.EnqueueDeadLetter(ctx, dlq, dedupDLQRecord(t, task, contracts.ErrUndefinedTypeTask))
	require.NoError(t, err)
	assert.True(t, added, "after requeue the task enters the DLQ again")
}

// TestListDLQDedup_FreedAfterDLQProcessing checks that the DLQ worker pass (a valid record
// moved back to the main queue) drops by-id, so the next failure creates a record again.
func TestListDLQDedup_FreedAfterDLQProcessing(t *testing.T) {
	adapter, _, _ := setupListAdapterTest(t)
	ctx := context.Background()
	dlq := dedupDLQKey(t, adapter)
	main, err := getQueueOrStreamName(adapter.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)
	task := dedupTaskJSON("dedup-task-1", "test-action")

	added, err := adapter.EnqueueDeadLetter(ctx, dlq, dedupDLQRecord(t, task, contracts.ErrUndefinedTypeTask))
	require.NoError(t, err)
	require.True(t, added)

	_, moved, err := adapter.ProcessDeadLetterQueueTransactional(ctx, dlq, main)
	require.NoError(t, err)
	require.Equal(t, 1, moved)

	added, err = adapter.EnqueueDeadLetter(ctx, dlq, dedupDLQRecord(t, task, contracts.ErrUndefinedTypeTask))
	require.NoError(t, err)
	assert.True(t, added, "after the DLQ pass the task enters the DLQ again")
}

// TestListDLQDedup_ReplaceUpdatesID checks that Edit changing task.id moves the DLQ record
// to the new id: the old id is freed, the new one is occupied, and taking another record's id
// fails with ErrIDReused.
func TestListDLQDedup_ReplaceUpdatesID(t *testing.T) {
	adapter, _, _ := setupListAdapterTest(t)
	ctx := context.Background()
	dlq := dedupDLQKey(t, adapter)

	task1 := dedupTaskJSON("dedup-task-1", "test-action")
	task9 := dedupTaskJSON("dedup-task-9", "test-action")
	rec1 := dedupDLQRecord(t, task1, contracts.ErrUndefinedTypeTask)

	added, err := adapter.EnqueueDeadLetter(ctx, dlq, rec1)
	require.NoError(t, err)
	require.True(t, added)

	rec9 := dedupDLQRecord(t, task9, contracts.ErrUndefinedTypeTask)
	require.NoError(t, adapter.ReplaceMessage(ctx, dlq, "dedup-task-1", rec9))

	added, err = adapter.EnqueueDeadLetter(ctx, dlq, rec1)
	require.NoError(t, err)
	assert.True(t, added, "the old task.id is freed by the edit")

	added, err = adapter.EnqueueDeadLetter(ctx, dlq, rec9)
	require.NoError(t, err)
	assert.False(t, added, "the new task.id is taken by the record after the edit")

	// taking an id that already belongs to another DLQ record is forbidden
	recOther := dedupDLQRecord(t, dedupTaskJSON("dedup-task-other", "test-action"), contracts.ErrUndefinedTypeTask)
	require.NoError(t, func() error {
		_, err := adapter.EnqueueDeadLetter(ctx, dlq, recOther)
		return err
	}())

	recConflict := dedupDLQRecord(t, dedupTaskJSON("dedup-task-9", "test-action"), contracts.ErrUndefinedTypeTask)
	err = adapter.ReplaceMessage(ctx, dlq, "dedup-task-other", recConflict)
	require.Error(t, err)
	assert.ErrorIs(t, err, contracts.ErrIDReused)
}

// TestListDLQDedup_ConcurrentSameTaskID checks that concurrent copies of one task.id produce
// exactly one DLQ record and one added=true (the per-task lock serializes check-then-write).
func TestListDLQDedup_ConcurrentSameTaskID(t *testing.T) {
	adapter, _, _ := setupListAdapterTest(t)
	ctx := context.Background()
	dlq := dedupDLQKey(t, adapter)
	record := dedupDLQRecord(t, dedupTaskJSON("dedup-task-1", "test-action"), contracts.ErrUndefinedTypeTask)

	addedN, errs := runConcurrentDLQEnqueue(adapter, dlq, record, 6)
	require.Empty(t, errs)
	assert.Equal(t, 1, addedN, "exactly one call added the record")

	n, err := adapter.GetQueueLength(ctx, dlq)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n, "parallel copies of one task.id → one DLQ record")
}

// TestListDLQDedup_LockBusyFallback checks the lock-busy policy: with no record yet the call
// waits for the window and then writes without the lock (added = true, duplicate beats loss);
// when the record already exists the fast by-id check drops the duplicate without waiting.
func TestListDLQDedup_LockBusyFallback(t *testing.T) {
	adapter, _, rdb := setupListAdapterTest(t)
	ctx := context.Background()
	dlq := dedupDLQKey(t, adapter)
	record := dedupDLQRecord(t, dedupTaskJSON("dedup-task-1", "test-action"), contracts.ErrUndefinedTypeTask)

	lockKey := dlqDedupLockKey(dlq, "dedup-task-1")
	require.NoError(t, rdb.Set(ctx, lockKey, "stuck-owner", 5*time.Second).Err())

	started := time.Now()
	added, err := adapter.EnqueueDeadLetter(ctx, dlq, record)
	require.NoError(t, err)
	assert.True(t, added, "the lock is busy, no record exists → write without dedup")
	assert.GreaterOrEqual(t, time.Since(started), dlqDedupWait, "waiting for the record appearance window")

	// the record exists and the lock is busy: cut off by the fast exists check, no waiting
	require.NoError(t, rdb.Set(ctx, lockKey, "stuck-owner", 5*time.Second).Err())
	started = time.Now()
	added, err = adapter.EnqueueDeadLetter(ctx, dlq, record)
	require.NoError(t, err)
	assert.False(t, added)
	assert.Less(t, time.Since(started), dlqDedupWait, "an existing record is cut off without waiting for the lock")
}

// TestStreamDLQDedup_Lifecycle checks that delete, the DLQ requeue pass and Edit free task.id
// in stream mode, and that a stale by-id entry pointing to a deleted entry does not suppress a
// new record (XRANGE returns empty).
func TestStreamDLQDedup_Lifecycle(t *testing.T) {
	adapter, _, rdb := setupStreamAdapterTest(t)
	ctx := context.Background()
	dlq := dedupDLQKey(t, adapter)
	main, err := getQueueOrStreamName(adapter.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	task := dedupTaskJSON("dedup-task-1", "test-action")
	record := dedupDLQRecord(t, task, contracts.ErrUndefinedTypeTask)

	// deleting the record frees task.id
	added, err := adapter.EnqueueDeadLetter(ctx, dlq, record)
	require.NoError(t, err)
	require.True(t, added)
	deleted, err := adapter.DeleteMessages(ctx, dlq, []string{"dedup-task-1"})
	require.NoError(t, err)
	require.Equal(t, int64(1), deleted)
	added, err = adapter.EnqueueDeadLetter(ctx, dlq, record)
	require.NoError(t, err)
	require.True(t, added, "after Delete the task enters the DLQ again")

	// the DLQ worker pass (the record moved to the main queue) frees task.id
	_, moved, err := adapter.ProcessDeadLetterQueueTransactional(ctx, dlq, main)
	require.NoError(t, err)
	require.Equal(t, 1, moved)
	added, err = adapter.EnqueueDeadLetter(ctx, dlq, record)
	require.NoError(t, err)
	require.True(t, added, "after the DLQ pass the task enters the DLQ again")

	// a stale by-id reference (the entry was removed from the stream) does not suppress the record: XRANGE is empty → exists false
	entries, err := rdb.XRange(ctx, dlq, "-", "+").Result()
	require.NoError(t, err)
	require.NotEmpty(t, entries)
	require.NoError(t, rdb.XDel(ctx, dlq, entries[0].ID).Err())

	added, err = adapter.EnqueueDeadLetter(ctx, dlq, record)
	require.NoError(t, err)
	assert.True(t, added, "a removed entry in by-id does not suppress a new record")

	// editing a DLQ record (task.id change): the old id is freed, the new one is taken
	rec9 := dedupDLQRecord(t, dedupTaskJSON("dedup-task-9", "test-action"), contracts.ErrUndefinedTypeTask)
	require.NoError(t, adapter.ReplaceMessage(ctx, dlq, "dedup-task-1", rec9))

	added, err = adapter.EnqueueDeadLetter(ctx, dlq, record)
	require.NoError(t, err)
	assert.True(t, added, "the old task.id is freed by the edit")

	added, err = adapter.EnqueueDeadLetter(ctx, dlq, rec9)
	require.NoError(t, err)
	assert.False(t, added, "the new task.id is taken by the record after the edit")

	// taking the id of another existing record — ErrIDReused
	require.NoError(t, func() error {
		_, err := adapter.EnqueueDeadLetter(ctx, dlq,
			dedupDLQRecord(t, dedupTaskJSON("dedup-task-other", "test-action"), contracts.ErrUndefinedTypeTask))
		return err
	}())
	conflict := dedupDLQRecord(t, dedupTaskJSON("dedup-task-9", "test-action"), contracts.ErrUndefinedTypeTask)
	err = adapter.ReplaceMessage(ctx, dlq, "dedup-task-other", conflict)
	require.Error(t, err)
	assert.ErrorIs(t, err, contracts.ErrIDReused)
}

// TestStreamDLQDedup_ConcurrentSameTaskID checks that concurrent copies of one task.id in
// stream mode produce exactly one record and one added=true.
func TestStreamDLQDedup_ConcurrentSameTaskID(t *testing.T) {
	adapter, _, rdb := setupStreamAdapterTest(t)
	ctx := context.Background()
	dlq := dedupDLQKey(t, adapter)
	record := dedupDLQRecord(t, dedupTaskJSON("dedup-task-1", "test-action"), contracts.ErrUndefinedTypeTask)

	addedN, errs := runConcurrentDLQEnqueue(adapter, dlq, record, 6)
	require.Empty(t, errs)
	assert.Equal(t, 1, addedN, "exactly one call added the record")

	n, err := rdb.XLen(ctx, dlq).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), n, "parallel copies of one task.id → one DLQ-stream record")
}

// TestStreamDLQEdit_StaleByIDDoesNotConflict checks that Edit's id-conflict check uses the same
// liveness predicate as dedup (by-id -> XRANGE): a stale by-id entry pointing to a deleted
// stream entry must not produce a false id_reused when the id is actually free.
func TestStreamDLQEdit_StaleByIDDoesNotConflict(t *testing.T) {
	adapter, _, rdb := setupStreamAdapterTest(t)
	ctx := context.Background()
	dlq := dedupDLQKey(t, adapter)

	rec1 := dedupDLQRecord(t, dedupTaskJSON("dedup-task-1", "test-action"), contracts.ErrUndefinedTypeTask)
	added, err := adapter.EnqueueDeadLetter(ctx, dlq, rec1)
	require.NoError(t, err)
	require.True(t, added)

	// the entry was removed directly — by-id keeps a reference to a non-existent record
	entries, err := rdb.XRange(ctx, dlq, "-", "+").Result()
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.NoError(t, rdb.XDel(ctx, dlq, entries[0].ID).Err())

	recOther := dedupDLQRecord(t, dedupTaskJSON("dedup-task-other", "test-action"), contracts.ErrUndefinedTypeTask)
	added, err = adapter.EnqueueDeadLetter(ctx, dlq, recOther)
	require.NoError(t, err)
	require.True(t, added)

	// id dedup-task-1 is free (no live record) — editing to it must not fail with id_reused
	require.NoError(t, adapter.ReplaceMessage(ctx, dlq, "dedup-task-other", rec1))

	added, err = adapter.EnqueueDeadLetter(ctx, dlq, rec1)
	require.NoError(t, err)
	assert.False(t, added, "after the edit the record dedup-task-1 is live and holds the id")

	n, err := rdb.XLen(ctx, dlq).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
}

// TestListDLQDelete_ColdIndexDoesNotResurrectByID checks that deleting a DLQ record with a cold
// (lost) by-id index removes the record via the scan fallback and keeps by-id absent afterwards:
// the index backfill must not resurrect the deleted id, otherwise dedup would suppress the next
// failure of the same task.
func TestListDLQDelete_ColdIndexDoesNotResurrectByID(t *testing.T) {
	adapter, _, rdb := setupListAdapterTest(t)
	ctx := context.Background()
	dlq := dedupDLQKey(t, adapter)
	task := dedupTaskJSON("dedup-task-1", "test-action")

	added, err := adapter.EnqueueDeadLetter(ctx, dlq, dedupDLQRecord(t, task, contracts.ErrUndefinedTypeTask))
	require.NoError(t, err)
	require.True(t, added)

	// simulate an index loss (trimming/crash): the record is in the queue, by-id is empty
	require.NoError(t, rdb.Del(ctx, byIDIndexKeyFor(dlq)).Err())

	deleted, err := adapter.DeleteMessages(ctx, dlq, []string{"dedup-task-1"})
	require.NoError(t, err)
	require.Equal(t, int64(1), deleted)

	exists, err := rdb.HExists(ctx, byIDIndexKeyFor(dlq), "dedup-task-1").Result()
	require.NoError(t, err)
	assert.False(t, exists, "backfill must not return a reference to a deleted record")

	added, err = adapter.EnqueueDeadLetter(ctx, dlq, dedupDLQRecord(t, task, contracts.ErrUndefinedTypeTask))
	require.NoError(t, err)
	assert.True(t, added, "after deletion the task enters the DLQ again")
}

// TestListDLQDedup_ReplaceSameIDUpdatesByID checks that Edit keeping task.id but changing the
// record payload updates by-id in the same transaction as the record (the index value follows the
// new payload), so dedup and delete operate on the current record.
func TestListDLQDedup_ReplaceSameIDUpdatesByID(t *testing.T) {
	adapter, _, rdb := setupListAdapterTest(t)
	ctx := context.Background()
	dlq := dedupDLQKey(t, adapter)
	task := dedupTaskJSON("dedup-task-1", "test-action")

	oldRec := dedupDLQRecord(t, task, contracts.ErrUndefinedTypeTask)
	added, err := adapter.EnqueueDeadLetter(ctx, dlq, oldRec)
	require.NoError(t, err)
	require.True(t, added)

	newRec := dedupDLQRecord(t, task, contracts.ErrActionDisabled)
	require.NoError(t, adapter.ReplaceMessage(ctx, dlq, "dedup-task-1", newRec))

	payload, err := rdb.HGet(ctx, byIDIndexKeyFor(dlq), "dedup-task-1").Result()
	require.NoError(t, err)
	assert.Equal(t, string(newRec), payload, "by-id points to the updated payload")

	added, err = adapter.EnqueueDeadLetter(ctx, dlq, oldRec)
	require.NoError(t, err)
	assert.False(t, added, "the id is still held by the record")
}

// runConcurrentDLQEnqueue runs concurrent EnqueueDeadLetter workers behind a single start
// barrier and returns how many calls reported added=true plus any errors.
func runConcurrentDLQEnqueue(adapter contracts.QueueClient, dlq string, record []byte, workers int) (int, []error) {
	ctx := context.Background()
	startCh := make(chan struct{})

	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		addedN int
		errs   []error
	)

	for i := 0; i < workers; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()
			<-startCh

			added, err := adapter.EnqueueDeadLetter(ctx, dlq, record)

			mu.Lock()
			defer mu.Unlock()

			if err != nil {
				errs = append(errs, err)
				return
			}

			if added {
				addedN++
			}
		}()
	}

	close(startCh)
	wg.Wait()

	return addedN, errs
}
