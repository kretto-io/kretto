package worker

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
	redisclient "github.com/kretto-io/kretto/redis"
)

// TestDeadLetterWorker_Init checks that the DL worker initializes on startup without errors.
// A task in DLQ format is added to the DLQ and the init signal is sent; the worker must move the task
// to the main queue in the standard format.
//
// Route: Run DL-worker -> Add dlqTask to DLQ -> Init DL-Worker -> Check len dlq = 0 and queue = 1
func TestDeadLetterWorker_Init(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, _, _, _, obsManager, _ := setupTest(t, queueType)
			q := testRedis.Client

			// Create the channels
			batchShotCh := make(chan struct{}, 10)
			initCh := make(chan struct{}, 10)
			ackCh := make(chan struct{}, 10)
			pauseCh := make(chan bool)

			deadLetterWorker := newDeadLetterWorker(q, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), testutil.NewTestLogger(t), batchShotCh, initCh, ackCh, pauseCh, nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			readyCh := make(chan struct{})
			go deadLetterWorker.run(ctx, readyCh)
			<-readyCh

			// Add a task to the DLQ
			dlqTask := contracts.JobTask{
				ID:      "dlq-1",
				Type:    "test-action",
				UserID:  "user3",
				Payload: json.RawMessage(`{"command":"echo dlq-1"}`),
			}
			dlqTaskStr, err := json.Marshal(dlqTask)
			require.NoError(t, err)

			_, err = q.EnqueueToDeadLetter(ctx, string(dlqTaskStr), contracts.ErrUndefinedTypeTask)
			require.NoError(t, err)

			initCh <- struct{}{}

			select {
			case <-ackCh:
				// OK

			case <-time.After(1 * time.Second):
				t.Fatal("Timeout waiting for ack")
			}

			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(1), queueLen, "the message must be in the main queue after worker init")

			dlqLen, err := q.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), dlqLen, "the DLQ must be empty after worker init")
		})
	}
}

// TestDeadLetterWorker_BatchShot checks that messages are moved from the DLQ to the main queue after a message arrives on the channel.
//
// Route: Run DL-worker -> Add 3 tasks to DLQ -> Send message to batchShotCh -> Check len dlq = 0 and queue = 3
func TestDeadLetterWorker_BatchShot(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, _, _, _, obsManager, _ := setupTest(t, queueType)
			q := testRedis.Client

			// Create the channels
			batchShotCh := make(chan struct{}, 10)
			initCh := make(chan struct{}, 10)
			ackCh := make(chan struct{}, 10)
			pauseCh := make(chan bool)

			deadLetterWorker := newDeadLetterWorker(q, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), testutil.NewTestLogger(t), batchShotCh, initCh, ackCh, pauseCh, nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			readyCh := make(chan struct{})
			go deadLetterWorker.run(ctx, readyCh)
			<-readyCh

			// Add tasks to the DLQ
			for i := 0; i < 3; i++ {
				str := string(rune('0' + i))
				dlqTask := contracts.JobTask{
					ID:      "dlq-" + str,
					Type:    "test-action",
					UserID:  "user3",
					Payload: json.RawMessage(`{"command":"echo dlq-` + str + `"}`),
				}
				dlqTaskStr, err := json.Marshal(dlqTask)
				require.NoError(t, err)

				_, err = q.EnqueueToDeadLetter(ctx, string(dlqTaskStr), contracts.ErrUndefinedTypeTask)
				require.NoError(t, err)
			}

			batchShotCh <- struct{}{}
			time.Sleep(150 * time.Millisecond)

			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(3), queueLen, "the main queue must have 3 messages")

			dlqLen, err := q.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), dlqLen, "the DLQ must be empty")
		})
	}
}

// TestDeadLetterWorker_Pause_BlockProcessing checks the worker pause and resume
// after the matching message arrives on the channel.
//
// Route: Run DL-worker -> Add dlqTask to DLQ -> Pause worker -> Send message to batchShotCh -> Check len dlq = 1 and queue = 0 ->
// -> Resume worker -> Send message to batchShotCh -> Check len dlq = 0 and queue = 1
func TestDeadLetterWorker_Pause_BlockProcessing(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, _, _, _, obsManager, _ := setupTest(t, queueType)
			q := testRedis.Client

			batchShotCh := make(chan struct{}, 10)
			initCh := make(chan struct{}, 10)
			ackCh := make(chan struct{}, 10)
			pauseCh := make(chan bool)

			deadLetterWorker := newDeadLetterWorker(q, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), testutil.NewTestLogger(t), batchShotCh, initCh, ackCh, pauseCh, nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			readyCh := make(chan struct{})
			go deadLetterWorker.run(ctx, readyCh)
			<-readyCh

			// Add a task to the DLQ
			dlqTask := contracts.JobTask{
				ID:      "dlq-pause-1",
				Type:    "test-action",
				UserID:  "user3",
				Payload: json.RawMessage(`{"command":"echo dlq-1"}`),
			}
			dlqTaskStr, err := json.Marshal(dlqTask)
			require.NoError(t, err)

			_, err = q.EnqueueToDeadLetter(ctx, string(dlqTaskStr), contracts.ErrUndefinedTypeTask)
			require.NoError(t, err)

			// Pause the worker
			pauseCh <- true
			time.Sleep(50 * time.Millisecond)

			// Try to process - must be ignored
			batchShotCh <- struct{}{}
			time.Sleep(100 * time.Millisecond)

			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), queueLen, "tasks must not be moved to the main queue")

			dlqLen, err := q.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(1), dlqLen, "the task must stay in the DLQ")

			// Resume the worker
			pauseCh <- false
			time.Sleep(50 * time.Millisecond)

			// Try to process
			batchShotCh <- struct{}{}
			time.Sleep(100 * time.Millisecond)

			queueLen, err = q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(1), queueLen, "tasks must be moved to the main queue after the pause is lifted")

			dlqLen, err = q.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), dlqLen, "the DLQ must be empty")
		})
	}
}
