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

// xrangeRecorder — a go-redis hook recording the arguments of every XRANGE. Needed so the guard can
// check the command itself rather than the read result: how many entries the move asks Redis for.
type xrangeRecorder struct {
	mu   sync.Mutex
	args [][]interface{}
}

func (h *xrangeRecorder) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h *xrangeRecorder) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func (h *xrangeRecorder) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		args := cmd.Args()
		if len(args) > 0 {
			if name, ok := args[0].(string); ok && strings.EqualFold(name, "xrange") {
				h.mu.Lock()
				h.args = append(h.args, append([]interface{}(nil), args...))
				h.mu.Unlock()
			}
		}

		return next(ctx, cmd)
	}
}

// captured — a copy of the recorded XRANGE calls.
func (h *xrangeRecorder) captured() [][]interface{} {
	h.mu.Lock()
	defer h.mu.Unlock()

	out := make([][]interface{}, len(h.args))
	copy(out, h.args)

	return out
}

// TestStreamQueueAdapter_MoveReadsSingleEntry — the single-entry guard:
// `MoveMessageTransactional` moves EXACTLY ONE entry (the first in the stream), so reading the
// source must use `COUNT 1`. Without COUNT Redis returns the whole stream: with 20k delayed
// tasks that is megabytes over the wire and milliseconds of CPU per move, and a move happens on every
// message signal — O(N) was paid on the hot path.
//
// Route: delay stream of N entries -> MoveMessageTransactional -> every source XRANGE with COUNT 1,
// exactly one entry moved (XLEN = N-1).
func TestStreamQueueAdapter_MoveReadsSingleEntry(t *testing.T) {
	queueClient, _, rdb := setupStreamAdapterTest(t)

	client, ok := queueClient.(*StreamQueueAdapter)
	require.True(t, ok, "setupStreamAdapterTest returns the stream adapter")

	ctx := context.Background()

	delayStream, err := getQueueOrStreamName(client.GetTypeClient(), DelayJobs, "test-action")
	require.NoError(t, err)
	queueStream, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
	require.NoError(t, err)

	// The delayed stream: dozens of entries — the move must still read only the head.
	const entries = 50
	for i := 0; i < entries; i++ {
		require.NoError(t, rdb.XAdd(ctx, &redis.XAddArgs{
			Stream: delayStream,
			Values: map[string]interface{}{
				"data":         fmt.Sprintf(`{"id":"move-%d","type":"test-action"}`, i),
				"_action":      "test-action",
				"_enqueued_at": "1",
				"_attempts":    "0",
			},
		}).Err())
	}

	// The hook is installed on the same client the adapter holds (setupStreamAdapterTest returns env.RawClient).
	recorder := &xrangeRecorder{}
	rdb.AddHook(recorder)

	moved, err := client.MoveMessageTransactional(ctx, DelayJobs, delayStream, QueueJobs, queueStream)
	require.NoError(t, err)
	require.True(t, moved, "the move must succeed")

	calls := recorder.captured()
	require.NotEmpty(t, calls, "the move must read the stream head with XRANGE")

	for _, args := range calls {
		// The command shape: xrange <key> <start> <end> [COUNT <n>].
		require.Len(t, args, 6,
			"XRANGE without COUNT reads the whole stream: %v", args)
		assert.Equal(t, "count", strings.ToLower(fmt.Sprint(args[4])),
			"XRANGE without COUNT reads the whole stream: %v", args)
		assert.Equal(t, "1", fmt.Sprint(args[5]),
			"the move takes one entry — COUNT must be 1: %v", args)
	}

	// The move still moves exactly one entry, the rest stay in the delayed queue.
	left, err := rdb.XLen(ctx, delayStream).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(entries-1), left, "moving one entry must not take the rest")
}
