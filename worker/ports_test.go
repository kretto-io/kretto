package worker

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
	redisclient "github.com/kretto-io/kretto/redis"
)

// *redisclient.RedisClient is the production port implementation: if a port method disappears
// from the client, the build breaks, not the run.
var _ QueueTransport = (*redisclient.RedisClient)(nil)

// fakeMessageQueue is a MessageQueue port implementation without Redis: exactly the seam the
// contract is declared at the consumer for.
type fakeMessageQueue struct {
	dequeueCalls []string
	msg          *contracts.QueueMessage
	err          error
}

func (f *fakeMessageQueue) Dequeue(_ context.Context, queueType string) (*contracts.QueueMessage, error) {
	f.dequeueCalls = append(f.dequeueCalls, queueType)

	return f.msg, f.err
}

func (f *fakeMessageQueue) EnqueueToDelay(_ context.Context, _, _ string) error { return nil }

func (f *fakeMessageQueue) EnqueueToDeadLetter(_ context.Context, _ string, _ error) (bool, error) {
	return true, nil
}

func (f *fakeMessageQueue) IsBusinessProcessed(_ context.Context, _ string) (bool, error) {
	return false, nil
}

func (f *fakeMessageQueue) MarkBusinessProcessed(_ context.Context, _ string) error { return nil }

func (f *fakeMessageQueue) ClearDLQHint(_ context.Context, _ string) error { return nil }

// TestWorker_PollQueue_UsesMessageQueuePort — the worker receives a message through the port, without Redis,
// and reads QueueJobs specifically: reading DelayJobs/DLQ would execute delayed and "dead" tasks
// as new ones, and the main queue would stall.
// Route: Worker.pollQueue → MessageQueue.Dequeue(queueType=QueueJobs).
func TestWorker_PollQueue_UsesMessageQueuePort(t *testing.T) {
	queue := &fakeMessageQueue{msg: &contracts.QueueMessage{ID: "job-1"}}
	tracingService := testutil_observability.NewTestTracing(t).Manager.GetTracingService()

	w := NewWorker(nil, queue, nil, tracingService, nil, nil, testutil.NewTestLogger(t), nil)

	msg, _, _, err := w.pollQueue(context.Background())
	require.NoError(t, err)
	require.NotNil(t, msg)
	assert.Equal(t, "job-1", msg.ID)
	assert.Equal(t, []string{redisclient.QueueJobs}, queue.dequeueCalls)
}
