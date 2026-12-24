package dispatcher

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
	redisclient "github.com/kretto-io/kretto/redis"
)

// *redisclient.RedisClient — the QueueBackend port implementation.
var _ QueueBackend = (*redisclient.RedisClient)(nil)

// fakeQueueBackend — QueueBackend without Redis: we embed the interface and replace only the needed
// method, the rest panic when called — the test catches extra transport calls.
type fakeQueueBackend struct {
	QueueBackend

	queueType string
	action    string
	limit     int64
	cursor    string
	messages  []contracts.QueueMessage
	total     int64
	next      string
	err       error
}

func (f *fakeQueueBackend) GetQueueMessages(_ context.Context, queueType, action string, limit int64, cursor string) (contracts.QueueMessages, error) {
	f.queueType = queueType
	f.action = action
	f.limit = limit
	f.cursor = cursor

	return contracts.QueueMessages{
		Messages:   f.messages,
		Total:      f.total,
		Truncated:  f.next != "",
		Limit:      limit,
		NextCursor: f.next,
	}, f.err
}

// TestDispatcher_GetQueueMessages_UsesQueueBackendPort — the dispatcher works through the port, not
// through a concrete client; the payload goes into the response as is (losing Data = empty entries in the DLQ UI),
// and total/truncated/limit and the next-page cursor are kept from the adapter page.
// Route: Dispatcher.GetQueueMessages → QueueBackend.GetQueueMessages.
func TestDispatcher_GetQueueMessages_UsesQueueBackendPort(t *testing.T) {
	backend := &fakeQueueBackend{
		messages: []contracts.QueueMessage{{ID: "m-1", Data: []byte(`{"id":"job-1"}`)}},
		total:    5000,
		next:     "200",
	}

	d := &Dispatcher{redisClient: backend, tracing: testutil_observability.NewTestTracing(t).SpanHelper}

	page, err := d.GetQueueMessages(context.Background(), redisclient.DeadLetterJobs, "act", 200, "199")
	require.NoError(t, err)
	require.Len(t, page.Messages, 1)
	assert.JSONEq(t, `{"id":"job-1"}`, string(page.Messages[0]))
	assert.Equal(t, int64(5000), page.Total, "total must reach the UI response")
	assert.True(t, page.Truncated, "next_cursor is present — the page is truncated")
	assert.Equal(t, "200", page.NextCursor, "the next-page cursor reaches the UI")
	assert.Equal(t, int64(200), page.Limit)
	assert.Equal(t, redisclient.DeadLetterJobs, backend.queueType)
	assert.Equal(t, "act", backend.action)
	assert.Equal(t, int64(200), backend.limit, "limit must reach the port")
	assert.Equal(t, "199", backend.cursor, "cursor must reach the port")
}
