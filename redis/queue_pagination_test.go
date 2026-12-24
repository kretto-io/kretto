package redisclient

import (
	"context"
	"fmt"
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
)

// collectPages walks the queue in pages of limit, starting from an empty cursor,
// and returns the entry ids in the order served (with loop protection).
func collectPages(t *testing.T, fetch func(cursor string) (contracts.QueueMessages, error), limit int64) ([]string, []int64) {
	t.Helper()

	var (
		ids      []string
		totals   []int64
		cursor   string
		pageSize = limit
	)

	for i := 0; i < 50; i++ {
		page, err := fetch(cursor)
		require.NoError(t, err)

		for _, msg := range page.Messages {
			ids = append(ids, msg.ID)
		}
		totals = append(totals, page.Total)

		if page.NextCursor == "" {
			return ids, totals
		}
		require.NotEqual(t, cursor, page.NextCursor, "the cursor must move")

		cursor = page.NextCursor
		_ = pageSize
	}

	t.Fatalf("pagination did not finish within 50 pages (ids=%d)", len(ids))

	return ids, totals
}

// TestListQueueAdapter_GetMessages_Pagination — list queue pages follow the cursor
// (an offset from the tail), without duplicates or gaps; an insert at the head between pages does not shift them.
func TestListQueueAdapter_GetMessages_Pagination(t *testing.T) {
	client, _, raw := setupListAdapterTest(t)
	ctx := context.Background()

	queue, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	const entries = 5
	for i := 0; i < entries; i++ {
		require.NoError(t, raw.LPush(ctx, queue, fmt.Sprintf(`{"id":"m-%d"}`, i)).Err())
	}

	fetch := func(cursor string) (contracts.QueueMessages, error) {
		return client.GetMessages(ctx, queue, 2, cursor)
	}

	ids, totals := collectPages(t, fetch, 2)
	assert.Len(t, ids, entries, "the pages cover the whole queue")
	assert.Len(t, unique(ids), entries, "no duplicates")
	for _, total := range totals {
		assert.Equal(t, int64(entries), total, "total — the full queue length on every page")
	}

	// An insert at the head between pages does not shift an already served page (an anchor from the tail).
	page1, err := fetch("")
	require.NoError(t, err)
	require.Len(t, page1.Messages, 2)
	require.NotEmpty(t, page1.NextCursor)

	require.NoError(t, raw.LPush(ctx, queue, `{"id":"m-new"}`).Err())

	page2, err := fetch(page1.NextCursor)
	require.NoError(t, err)

	seen := map[string]struct{}{}
	for _, msg := range page1.Messages {
		seen[msg.ID] = struct{}{}
	}
	for _, msg := range page2.Messages {
		_, dup := seen[msg.ID]
		assert.False(t, dup, "entry %q was served again after an insert at the head", msg.ID)
	}

	// A broken cursor is a contract error, not "the first page".
	_, err = client.GetMessages(ctx, queue, 2, "abc")
	require.ErrorIs(t, err, contracts.ErrInvalidQueueMessagesCursor)
}

// TestStreamQueueAdapter_GetMessages_Pagination — the stream queue cursor is the entry id
// of the last entry; the next page is read exclusively (`XRANGE (cursor`), so an insert at the
// tail between pages gives no duplicates.
func TestStreamQueueAdapter_GetMessages_Pagination(t *testing.T) {
	client, _, raw := setupStreamAdapterTest(t)
	ctx := context.Background()

	queue, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	const entries = 5
	for i := 0; i < entries; i++ {
		require.NoError(t, raw.XAdd(ctx, &redis.XAddArgs{
			Stream: queue,
			Values: map[string]interface{}{"data": fmt.Sprintf(`{"id":"m-%d"}`, i)},
		}).Err())
	}

	fetch := func(cursor string) (contracts.QueueMessages, error) {
		return client.GetMessages(ctx, queue, 2, cursor)
	}

	ids, totals := collectPages(t, fetch, 2)
	assert.Len(t, ids, entries, "the pages cover the whole stream")
	assert.Len(t, unique(ids), entries, "no duplicates")
	for _, total := range totals {
		assert.Equal(t, int64(entries), total, "total — the full stream length on every page")
	}

	page1, err := fetch("")
	require.NoError(t, err)
	require.Len(t, page1.Messages, 2)
	require.NotEmpty(t, page1.NextCursor)

	require.NoError(t, raw.XAdd(ctx, &redis.XAddArgs{
		Stream: queue,
		Values: map[string]interface{}{"data": `{"id":"m-new"}`},
	}).Err())

	page2, err := fetch(page1.NextCursor)
	require.NoError(t, err)

	seen := map[string]struct{}{}
	for _, msg := range page1.Messages {
		seen[msg.ID] = struct{}{}
	}
	for _, msg := range page2.Messages {
		_, dup := seen[msg.ID]
		assert.False(t, dup, "entry %q was served again after an insert at the tail", msg.ID)
	}

	_, err = client.GetMessages(ctx, queue, 2, "not-an-entry-id")
	require.ErrorIs(t, err, contracts.ErrInvalidQueueMessagesCursor)
}

// unique — the number of unique strings (the "no duplicates" check).
func unique(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))

	for _, v := range values {
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}

	return out
}
