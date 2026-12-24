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

// TestListQueueAdapter_GetMessages_CapsAndTotals — the queue page contract:
// reading the queue for the UI serves at most limit entries and the full queue length from LLEN (O(1)).
//
// Route: LPUSH ×5 -> GetMessages(limit=2) -> 2 entries, total=5, truncated=true; limit=5 -> not truncated.
func TestListQueueAdapter_GetMessages_CapsAndTotals(t *testing.T) {
	client, _, raw := setupListAdapterTest(t)
	ctx := context.Background()

	queue, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
	require.NoError(t, err)

	const entries = 5
	for i := 0; i < entries; i++ {
		require.NoError(t, raw.LPush(ctx, queue, fmt.Sprintf(`{"id":"m-%d"}`, i)).Err())
	}

	page, err := client.GetMessages(ctx, queue, 2, "")
	require.NoError(t, err)

	assert.Len(t, page.Messages, 2, "limit is honoured")
	assert.Equal(t, int64(entries), page.Total, "total — the full list length (LLEN)")
	assert.True(t, page.Truncated, "2 of 5 — the page is truncated")
	assert.Equal(t, int64(2), page.Limit)

	full, err := client.GetMessages(ctx, queue, entries, "")
	require.NoError(t, err)
	assert.Len(t, full.Messages, entries)
	assert.False(t, full.Truncated, "limit covers the queue — no truncation")

	// limit 0 is the contract default (200), a negative one is an error, not "give everything".
	def, err := client.GetMessages(ctx, queue, 0, "")
	require.NoError(t, err)
	assert.Equal(t, contracts.QueueMessagesLimitDefault, def.Limit)

	_, err = client.GetMessages(ctx, queue, -1, "")
	require.ErrorIs(t, err, contracts.ErrInvalidQueueMessagesLimit)
}

// TestStreamQueueAdapter_GetMessages_CapsAndTotals — the same contract for the stream adapter:
// XRANGE goes with COUNT, the length comes from XLEN (O(1)), not from the response size.
//
// Route: XADD ×N -> GetMessages(limit) -> ≤ limit entries, total=XLEN, truncated.
func TestStreamQueueAdapter_GetMessages_CapsAndTotals(t *testing.T) {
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

	page, err := client.GetMessages(ctx, queue, 2, "")
	require.NoError(t, err)

	assert.Len(t, page.Messages, 2, "XRANGE with COUNT honours limit")
	assert.Equal(t, int64(entries), page.Total, "total — the full stream length (XLEN)")
	assert.True(t, page.Truncated, "2 of 5 — the page is truncated")
	assert.Equal(t, int64(2), page.Limit)

	full, err := client.GetMessages(ctx, queue, entries, "")
	require.NoError(t, err)
	assert.Len(t, full.Messages, entries)
	assert.False(t, full.Truncated, "limit covers the stream — no truncation")
}
