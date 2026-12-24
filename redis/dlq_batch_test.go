package redisclient

// The DLQ pass goes in batches of defaultDLQBatchSize records: one iteration is one transaction over
// the list head. We check that the pass processes the whole queue (not just the first batch) and that
// re-validation with the same reason does not rewrite the record.

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
)

// TestListQueueAdapter_ProcessDLQBatches: the DLQ has more than one batch — the pass must go through it all
// in several transactions: valid records move to the main queue, invalid ones stay,
// and their updated_at is not refreshed by re-validation with the same reason.
//
// Route: 5 valid + (batch+20) invalid -> ProcessDeadLetterQueueTransactional ->
// processed = all, moved = 5, DLQ = batch+20; the second pass does not change the record bytes
func TestListQueueAdapter_ProcessDLQBatches(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)
	ctx := context.Background()

	queue, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	dlq, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	const validCount = 5

	// Deliberately more than one batch: otherwise the test cannot tell a batched pass from "first batch and done"
	invalidCount := defaultDLQBatchSize + 20

	// Order matters: LPUSH puts to the head, so valid records end up in the first window —
	// this also checks the cursor arithmetic (removed records shift the indexes)
	for i := 0; i < invalidCount; i++ {
		payload, _ := deadLetterPayload(t, "no-such-action")
		require.NoError(t, rdb.LPush(ctx, dlq, string(payload)).Err())
	}

	for i := 0; i < validCount; i++ {
		payload, _ := deadLetterPayload(t, "test-action")
		require.NoError(t, rdb.LPush(ctx, dlq, string(payload)).Err())
	}

	processed, moved, err := client.ProcessDeadLetterQueueTransactional(ctx, dlq, queue)
	require.NoError(t, err)
	assert.Equal(t, validCount+invalidCount, processed, "the pass must go through the whole queue, not just the first batch")
	assert.Equal(t, validCount, moved)

	queueLen, err := rdb.LLen(ctx, queue).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(validCount), queueLen, "valid records moved to the main queue")

	dlqLen, err := rdb.LLen(ctx, dlq).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(invalidCount), dlqLen, "invalid records stayed in the DLQ")

	firstPass, err := rdb.LRange(ctx, dlq, 0, -1).Result()
	require.NoError(t, err)
	require.Len(t, firstPass, invalidCount)

	for _, raw := range firstPass {
		var record contracts.JobDeadLetterTask
		require.NoError(t, json.Unmarshal([]byte(raw), &record))
		assert.Equal(t, string(contracts.DeadLetterReasonUndefinedType), record.Reason,
			"the pass reason is recorded as a machine code")
	}

	// Second pass: the reason does not change — records must stay byte-for-byte the same
	processed, moved, err = client.ProcessDeadLetterQueueTransactional(ctx, dlq, queue)
	require.NoError(t, err)
	assert.Equal(t, invalidCount, processed)
	assert.Equal(t, 0, moved)

	secondPass, err := rdb.LRange(ctx, dlq, 0, -1).Result()
	require.NoError(t, err)
	assert.Equal(t, firstPass, secondPass, "re-validation with the same reason neither rewrites nor moves records")
}

// TestListQueueAdapter_ProcessDLQDoesNotWriteUnchangedRecords: the pass must neither rewrite
// a record with the same reason nor change its position. Otherwise every pass over a "dead" DLQ is
// writes to Redis (LTRIM + RPUSH of the whole queue), and the record order in the UI "jumps".
//
// The signal is exact: we count commands that change the DLQ list (LTRIM/RPUSH/LREM/LSET) via a go-redis hook.
//
// Route: normalized DLQ -> pass -> 0 write commands; fresh record (payload_error) ->
// pass -> exactly one LSET, no LTRIM/RPUSH
func TestListQueueAdapter_ProcessDLQDoesNotWriteUnchangedRecords(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)
	ctx := context.Background()

	queue, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	dlq, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	// The first pass normalizes reasons: payload_error → undefined_type_task
	for i := 0; i < 2; i++ {
		payload, _ := deadLetterPayload(t, "no-such-action")
		require.NoError(t, rdb.LPush(ctx, dlq, string(payload)).Err())
	}

	_, _, err = client.ProcessDeadLetterQueueTransactional(ctx, dlq, queue)
	require.NoError(t, err)

	normalized, err := rdb.LRange(ctx, dlq, 0, -1).Result()
	require.NoError(t, err)
	require.Len(t, normalized, 2)

	hook := newDLQWriteCounter(dlqCmdLTrim, dlqCmdRPush, dlqCmdLRem, dlqCmdLSet)
	rdb.AddHook(hook)

	// Every record already has the current reason — the pass must not write to Redis
	processed, moved, err := client.ProcessDeadLetterQueueTransactional(ctx, dlq, queue)
	require.NoError(t, err)
	assert.Equal(t, 2, processed)
	assert.Equal(t, 0, moved)
	assert.Empty(t, hook.snapshot(), "a pass over unchanged records must not write to Redis")

	unchanged, err := rdb.LRange(ctx, dlq, 0, -1).Result()
	require.NoError(t, err)
	assert.Equal(t, normalized, unchanged, "records stay byte-for-byte in place")

	// A fresh record: its reason is not normalized yet — updated in place with a single LSET
	fresh, _ := deadLetterPayload(t, "no-such-action")
	require.NoError(t, rdb.LPush(ctx, dlq, string(fresh)).Err())

	hook.reset()

	_, moved, err = client.ProcessDeadLetterQueueTransactional(ctx, dlq, queue)
	require.NoError(t, err)
	assert.Equal(t, 0, moved)
	assert.Equal(t, map[string]int{dlqCmdLSet: 1}, hook.snapshot(),
		"a changed record is updated in place: LSET, no LTRIM/LREM/RPUSH")

	after, err := rdb.LRange(ctx, dlq, 0, -1).Result()
	require.NoError(t, err)
	require.Len(t, after, 3)

	var freshRecord contracts.JobDeadLetterTask
	require.NoError(t, json.Unmarshal([]byte(after[0]), &freshRecord))
	assert.Equal(t, string(contracts.DeadLetterReasonUndefinedType), freshRecord.Reason,
		"the updated record stays in place (index 0)")
	assert.Equal(t, unchanged, after[1:], "the other records are untouched and not shifted")
}

const (
	dlqCmdLTrim = "ltrim"
	dlqCmdRPush = "rpush"
	dlqCmdLRem  = "lrem"
	dlqCmdLSet  = "lset"
)

// dlqWriteCounter is a go-redis hook counting commands from the given set (the ones that change the queue)
type dlqWriteCounter struct {
	mu       sync.Mutex
	commands map[string]struct{}
	counts   map[string]int
}

func newDLQWriteCounter(commands ...string) *dlqWriteCounter {
	allowed := make(map[string]struct{}, len(commands))
	for _, cmd := range commands {
		allowed[cmd] = struct{}{}
	}

	return &dlqWriteCounter{commands: allowed, counts: make(map[string]int)}
}

func (h *dlqWriteCounter) DialHook(next redis.DialHook) redis.DialHook {
	return next
}

func (h *dlqWriteCounter) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		h.count(cmd)

		return next(ctx, cmd)
	}
}

func (h *dlqWriteCounter) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		for _, cmd := range cmds {
			h.count(cmd)
		}

		return next(ctx, cmds)
	}
}

func (h *dlqWriteCounter) count(cmd redis.Cmder) {
	name := strings.ToLower(cmd.Name())

	if _, ok := h.commands[name]; !ok {
		return
	}

	h.mu.Lock()
	h.counts[name]++
	h.mu.Unlock()
}

func (h *dlqWriteCounter) snapshot() map[string]int {
	h.mu.Lock()
	defer h.mu.Unlock()

	result := make(map[string]int, len(h.counts))
	for name, count := range h.counts {
		result[name] = count
	}

	return result
}

func (h *dlqWriteCounter) reset() {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.counts = make(map[string]int)
}
