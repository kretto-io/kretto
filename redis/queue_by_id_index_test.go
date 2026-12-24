package redisclient

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cmdRecorder — a go-redis hook counting command calls by name.
// A mutation by id must not do a full queue read (`lrange`/`xrange`).
type cmdRecorder struct {
	mu     sync.Mutex
	counts map[string]int
}

func newCmdRecorder() *cmdRecorder { return &cmdRecorder{counts: make(map[string]int, 8)} }

func (h *cmdRecorder) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h *cmdRecorder) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		for _, cmd := range cmds {
			h.record(cmd)
		}

		return next(ctx, cmds)
	}
}

func (h *cmdRecorder) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		h.record(cmd)

		return next(ctx, cmd)
	}
}

func (h *cmdRecorder) record(cmd redis.Cmder) {
	name := strings.ToLower(cmd.Name())
	h.mu.Lock()
	h.counts[name]++
	h.mu.Unlock()
}

func (h *cmdRecorder) get(name string) int {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.counts[name]
}

func (h *cmdRecorder) reset() {
	h.mu.Lock()
	h.counts = make(map[string]int, 8)
	h.mu.Unlock()
}

// dlqRecord — a DLQ entry as an object: `id` (the message id) + `task` (the original task).
func dlqRecord(id, taskType string) string {
	return fmt.Sprintf(`{"id":%q,"task":{"id":%q,"user_id":"u","type":%q,"payload":{},"meta":{}},"error":"boom","reason":"undefined_type_task"}`, id, id, taskType)
}

// TestListQueueAdapter_DeleteMessages_UsesIndex — with a warm "id → payload" index
// deletion by id does not read the whole list (`LRANGE 0 -1`), it deletes with LREM by value.
func TestListQueueAdapter_DeleteMessages_UsesIndex(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)
	ctx := context.Background()

	queue, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	const entries = 50
	ids := make([]string, 0, entries)
	for i := 0; i < entries; i++ {
		id := fmt.Sprintf("dlq-%d", i)
		ids = append(ids, id)
		require.NoError(t, client.Enqueue(ctx, DeadLetterJobs, queue, "", []byte(dlqRecord(id, "test-action"))))
	}

	rec := newCmdRecorder()
	rdb.AddHook(rec)

	deleted, err := client.DeleteMessages(ctx, queue, ids[:20])
	require.NoError(t, err)
	assert.Equal(t, int64(20), deleted, "deletion by id works")
	assert.Equal(t, 0, rec.get("lrange"), "warm index — the whole queue is not read")

	left, err := rdb.LLen(ctx, queue).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(entries-20), left)
}

// TestListQueueAdapter_DeleteMessages_FallbackBackfills — a cold index (an entry was put in bypassing
// the adapter): deletion works via the previous scan and warms the index — the next call no longer
// reads the queue.
func TestListQueueAdapter_DeleteMessages_FallbackBackfills(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)
	ctx := context.Background()

	queue, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	const entries = 30
	for i := 0; i < entries; i++ {
		require.NoError(t, rdb.LPush(ctx, queue, dlqRecord(fmt.Sprintf("dlq-%d", i), "test-action")).Err())
	}

	rec := newCmdRecorder()
	rdb.AddHook(rec)

	deleted, err := client.DeleteMessages(ctx, queue, []string{"dlq-0", "dlq-1"})
	require.NoError(t, err)
	assert.Equal(t, int64(2), deleted, "index miss — the previous path works")
	assert.Equal(t, 1, rec.get("lrange"), "index miss — one scan")

	rec.reset()

	deleted, err = client.DeleteMessages(ctx, queue, []string{"dlq-2"})
	require.NoError(t, err)
	assert.Equal(t, int64(1), deleted)
	assert.Equal(t, 0, rec.get("lrange"), "the scan warmed the index — a repeated deletion without reading the queue")
}

// TestListQueueAdapter_ReplaceMessage_UsesIndex — editing one entry by id with a warm index
// does not read the whole list.
func TestListQueueAdapter_ReplaceMessage_UsesIndex(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)
	ctx := context.Background()

	queue, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	for i := 0; i < 20; i++ {
		require.NoError(t, client.Enqueue(ctx, DeadLetterJobs, queue, "",
			[]byte(dlqRecord(fmt.Sprintf("dlq-%d", i), "test-action"))))
	}

	rec := newCmdRecorder()
	rdb.AddHook(rec)

	require.NoError(t, client.ReplaceMessage(ctx, queue, "dlq-7", []byte(dlqRecord("dlq-7", "test-action"))))
	assert.Equal(t, 0, rec.get("lrange"), "warm index — an edit without reading the queue")
}

// TestListQueueAdapter_MoveDLQMessagesByID_UsesIndex — requeue by id with a warm index does not read
// the whole queue: the payload comes from the index.
func TestListQueueAdapter_MoveDLQMessagesByID_UsesIndex(t *testing.T) {
	client, _, rdb := setupListAdapterTest(t)
	ctx := context.Background()

	src, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)
	dest, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	for i := 0; i < 20; i++ {
		require.NoError(t, client.Enqueue(ctx, DeadLetterJobs, src, "",
			[]byte(dlqRecord(fmt.Sprintf("dlq-%d", i), "test-action"))))
	}

	rec := newCmdRecorder()
	rdb.AddHook(rec)

	moved, skipped, err := client.MoveDLQMessagesByID(ctx, src, dest, []string{"dlq-3", "dlq-4"})
	require.NoError(t, err)
	assert.Equal(t, int64(2), moved, "requeue by id works")
	assert.Empty(t, skipped)
	assert.Equal(t, 0, rec.get("lrange"), "warm index — the whole queue is not read")
}

// TestStreamQueueAdapter_DeleteMessages_UsesIndex — stream: deletion by id with a warm index goes
// as direct XDEL by entry id, without a stream scan.
func TestStreamQueueAdapter_DeleteMessages_UsesIndex(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)
	ctx := context.Background()

	queue, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	const entries = 20
	ids := make([]string, 0, entries)
	for i := 0; i < entries; i++ {
		id := fmt.Sprintf("dlq-%d", i)
		ids = append(ids, id)
		require.NoError(t, client.Enqueue(ctx, DeadLetterJobs, queue, "", []byte(dlqRecord(id, "test-action"))))
	}

	rec := newCmdRecorder()
	rdb.AddHook(rec)

	deleted, err := client.DeleteMessages(ctx, queue, ids[:5])
	require.NoError(t, err)
	assert.Equal(t, int64(5), deleted)
	assert.Equal(t, 0, rec.get("xrange"), "warm index — the whole stream is not read")

	left, err := rdb.XLen(ctx, queue).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(entries-5), left)
}

// TestStreamQueueAdapter_ReplaceMessage_UsesIndex — stream: an edit by id without a stream scan.
func TestStreamQueueAdapter_ReplaceMessage_UsesIndex(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)
	ctx := context.Background()

	queue, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	for i := 0; i < 10; i++ {
		require.NoError(t, client.Enqueue(ctx, DeadLetterJobs, queue, "",
			[]byte(dlqRecord(fmt.Sprintf("dlq-%d", i), "test-action"))))
	}

	rec := newCmdRecorder()
	rdb.AddHook(rec)

	require.NoError(t, client.ReplaceMessage(ctx, queue, "dlq-5", []byte(dlqRecord("dlq-5", "test-action"))))
	assert.Equal(t, 0, rec.get("xrange"), "warm index — an edit without reading the stream")

	length, err := rdb.XLen(ctx, queue).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(10), length, "the edit does not lose the entry")
}

// TestByIdIndexKey_Contract — the index key and the "indexable queue" flag keep the
// redis/keys.go contract: DLQ and delayed are indexed, the main queue and processing are not.
func TestByIdIndexKey_Contract(t *testing.T) {
	assert.Equal(t, "jobs:deadletter:by-id", byIDIndexKeyFor("jobs:deadletter"))
	assert.Equal(t, "ns:streams:delayed:act:by-id", byIDIndexKeyFor("ns:streams:delayed:act"))

	assert.True(t, isIndexableQueueKey("jobs:deadletter"))
	assert.True(t, isIndexableQueueKey("ns:streams:deadletter"))
	assert.True(t, isIndexableQueueKey("jobs:delayed:act"))
	assert.True(t, isIndexableQueueKey("ns:streams:delayed:act"))

	assert.False(t, isIndexableQueueKey("jobs:queued"))
	assert.False(t, isIndexableQueueKey("jobs:queued:processing"))
	assert.False(t, isIndexableQueueKey("ns:streams:queued"))
}

// TestStreamQueueAdapter_DeleteMessages_MissingID — DELETE by an id that is not in the queue is
// not a server error: the stream adapter answers "0 deleted", like the list adapter. An unresolved task id
// must not be passed to XDEL as is — Redis answers "ERR Invalid stream ID" and the route returns 500.
func TestStreamQueueAdapter_DeleteMessages_MissingID(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)
	ctx := context.Background()

	queue, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	reset := func(t *testing.T) {
		t.Helper()
		require.NoError(t, rdb.Del(ctx, queue, byIDIndexKeyFor(queue)).Err())
	}

	t.Run("missing_task_id", func(t *testing.T) {
		reset(t)
		// The stream has entries: otherwise miniredis does not validate the id in XDEL (real Redis always validates)
		require.NoError(t, client.Enqueue(ctx, DeadLetterJobs, queue, "", []byte(dlqRecord("dlq-keep", "test-action"))))

		deleted, err := client.DeleteMessages(ctx, queue, []string{"0123456789abcdef"})
		require.NoError(t, err, "a non-existent id is not a server error")
		assert.Equal(t, int64(0), deleted)
	})

	t.Run("repeat_delete_idempotent", func(t *testing.T) {
		reset(t)
		require.NoError(t, client.Enqueue(ctx, DeadLetterJobs, queue, "", []byte(dlqRecord("dlq-once", "test-action"))))

		deleted, err := client.DeleteMessages(ctx, queue, []string{"dlq-once"})
		require.NoError(t, err)
		assert.Equal(t, int64(1), deleted)

		deleted, err = client.DeleteMessages(ctx, queue, []string{"dlq-once"})
		require.NoError(t, err, "a repeated deletion — \"0 deleted\", not 500")
		assert.Equal(t, int64(0), deleted)
	})

	t.Run("mixed_batch_partial_delete", func(t *testing.T) {
		reset(t)
		require.NoError(t, client.Enqueue(ctx, DeadLetterJobs, queue, "", []byte(dlqRecord("dlq-keep", "test-action"))))
		require.NoError(t, client.Enqueue(ctx, DeadLetterJobs, queue, "", []byte(dlqRecord("dlq-drop", "test-action"))))

		deleted, err := client.DeleteMessages(ctx, queue, []string{"dlq-drop", "dlq-nope-stream"})
		require.NoError(t, err, "a non-existent id in a batch must not fail the deletion of the rest")
		assert.Equal(t, int64(1), deleted)

		msgs, err := rdb.XRange(ctx, queue, "-", "+").Result()
		require.NoError(t, err)
		require.Len(t, msgs, 1)
		assert.Equal(t, "dlq-keep", streamTaskID(fmt.Sprintf("%v", msgs[0].Values["data"])))
	})

	t.Run("stale_index_ref", func(t *testing.T) {
		reset(t)
		require.NoError(t, client.Enqueue(ctx, DeadLetterJobs, queue, "", []byte(dlqRecord("dlq-stale", "test-action"))))

		entries, err := rdb.XRange(ctx, queue, "-", "+").Result()
		require.NoError(t, err)
		require.Len(t, entries, 1)
		require.NoError(t, rdb.XDel(ctx, queue, entries[0].ID).Err())

		deleted, err := client.DeleteMessages(ctx, queue, []string{"dlq-stale"})
		require.NoError(t, err, "an index reference to a deleted entry is not an error")
		assert.Equal(t, int64(0), deleted)
	})
}

// TestStreamQueueAdapter_ReplaceMessage_MissingID — PUT by a non-existent task id answers
// "message with ID … not found", not an XDEL error (500). The same if the index reference is stale.
func TestStreamQueueAdapter_ReplaceMessage_MissingID(t *testing.T) {
	client, _, rdb := setupStreamAdapterTest(t)
	ctx := context.Background()

	queue, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	t.Run("missing_task_id", func(t *testing.T) {
		require.NoError(t, rdb.Del(ctx, queue, byIDIndexKeyFor(queue)).Err())
		// The stream has entries: otherwise miniredis does not validate the id in XDEL (real Redis always validates)
		require.NoError(t, client.Enqueue(ctx, DeadLetterJobs, queue, "", []byte(dlqRecord("dlq-keep", "test-action"))))

		err := client.ReplaceMessage(ctx, queue, "dlq-nope-stream", []byte(dlqRecord("dlq-nope-stream", "test-action")))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
		assert.NotContains(t, err.Error(), "Invalid stream ID")
	})

	t.Run("stale_index_ref", func(t *testing.T) {
		require.NoError(t, rdb.Del(ctx, queue, byIDIndexKeyFor(queue)).Err())
		require.NoError(t, client.Enqueue(ctx, DeadLetterJobs, queue, "", []byte(dlqRecord("dlq-gone", "test-action"))))

		entries, err := rdb.XRange(ctx, queue, "-", "+").Result()
		require.NoError(t, err)
		require.Len(t, entries, 1)
		require.NoError(t, rdb.XDel(ctx, queue, entries[0].ID).Err())

		err = client.ReplaceMessage(ctx, queue, "dlq-gone", []byte(dlqRecord("dlq-gone", "test-action")))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
		assert.NotContains(t, err.Error(), "Invalid stream ID")
	})
}
