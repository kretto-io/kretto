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

// TestDelayedWorker_Init checks that the Delay worker initializes on startup without errors.
// A task is added to the Delay queue and the init signal is sent; the worker must move the task
// to the main queue.
//
// Route: Run Delay-worker -> Add task to DelayQueue -> Init Delay-Worker -> Check len delay = 0 and queue = 1
func TestDelayedWorker_Init(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, _, _, _, obsManager, _ := setupTest(t, queueType)
			q := testRedis.Client

			// Create the channels
			oneShotCh := make(chan string, 10)
			initCh := make(chan string, 10)
			ackCh := make(chan string, 10)
			batchShotCh := make(chan string, 10)
			pauseCh := make(chan bool)

			delayedWorker := NewDelayedWorker(q, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), testutil.NewTestLogger(t), oneShotCh, initCh, ackCh, batchShotCh, pauseCh)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			readyCh := make(chan struct{})
			go delayedWorker.Run(ctx, readyCh)
			<-readyCh

			// Add delayed tasks
			task := &contracts.JobTask{
				ID:     "123",
				Type:   "test_action",
				UserID: "user1",
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			err = q.Enqueue(ctx, redisclient.DelayJobs, "test_action", taskJSON)
			require.NoError(t, err)

			initCh <- "test_action"

			select {
			case ack := <-ackCh:
				assert.Equal(t, "test_action", ack)

			case <-time.After(1 * time.Second):
				t.Fatal("Timeout waiting for ack")
			}

			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(1), queueLen, "the message must be in the main queue after worker init")

			delayLen, err := q.GetQueueLength(ctx, redisclient.DelayJobs, "test_action")
			require.NoError(t, err)
			assert.Equal(t, int64(0), delayLen, "the Delay queue must be empty after worker init")
		})
	}
}

// TestDelayedWorker_OneShot checks that a message is moved from the Delay queue to the main queue after a message arrives on the channel.
//
// Route: Run Delay-worker -> Add task to Delay -> Send message to oneShotCh -> Check len delay = 0 and queue = 1
func TestDelayedWorker_OneShot(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, _, _, _, obsManager, _ := setupTest(t, queueType)
			q := testRedis.Client

			// Create the channels
			oneShotCh := make(chan string, 10)
			initCh := make(chan string, 10)
			ackCh := make(chan string, 10)
			batchShotCh := make(chan string, 10)
			pauseCh := make(chan bool)

			delayedWorker := NewDelayedWorker(q, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), testutil.NewTestLogger(t), oneShotCh, initCh, ackCh, batchShotCh, pauseCh)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			readyCh := make(chan struct{})
			go delayedWorker.Run(ctx, readyCh)
			<-readyCh

			// Add a delayed task
			task := &contracts.JobTask{
				ID:     "123",
				Type:   "test_action",
				UserID: "user1",
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			err = q.Enqueue(ctx, redisclient.DelayJobs, "test_action", taskJSON)
			require.NoError(t, err)

			oneShotCh <- "test_action"
			time.Sleep(100 * time.Millisecond)

			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(1), queueLen, "the main queue must have 1 message")

			delayLen, err := q.GetQueueLength(ctx, redisclient.DelayJobs, "test_action")
			require.NoError(t, err)
			assert.Equal(t, int64(0), delayLen, "the Delay queue must be empty")
		})
	}
}

// TestDelayedworker_BatchShot checks that a batch-shot signal moves all messages from the Delay queue to the main queue.
//
// Route: Run Delay-worker -> Add 3 tasks to Delay -> Send message to batchShotCh -> Check len delay = 0 and queue = 3
func TestDelayedworker_BatchShot(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, _, _, _, obsManager, _ := setupTest(t, queueType)
			q := testRedis.Client

			// Create the channels
			oneShotCh := make(chan string, 10)
			initCh := make(chan string, 10)
			ackCh := make(chan string, 10)
			batchShotCh := make(chan string, 10)
			pauseCh := make(chan bool)

			delayedWorker := NewDelayedWorker(q, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), testutil.NewTestLogger(t), oneShotCh, initCh, ackCh, batchShotCh, pauseCh)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			readyCh := make(chan struct{})
			go delayedWorker.Run(ctx, readyCh)
			<-readyCh

			// Add tasks to the Delay queue
			for i := 0; i < 3; i++ {
				str := string(rune('0' + i))
				task := &contracts.JobTask{
					ID:     "Delay-" + str,
					Type:   "test_action",
					UserID: "user1",
				}
				taskJSON, err := json.Marshal(task)
				require.NoError(t, err)

				err = q.Enqueue(ctx, redisclient.DelayJobs, "test_action", taskJSON)
				require.NoError(t, err)
			}

			batchShotCh <- "test_action"
			time.Sleep(100 * time.Millisecond)

			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(3), queueLen, "the main queue must have 3 messages")

			delayLen, err := q.GetQueueLength(ctx, redisclient.DelayJobs, "test_action")
			require.NoError(t, err)
			assert.Equal(t, int64(0), delayLen, "the Delay queue must be empty")
		})
	}
}

// TestDelayedWorker_Pause_BlockProcessing checks the worker pause and resume
// after the matching message arrives on the channel.
//
// Route: Run Delay-worker -> Add task to Delay -> Pause worker -> Send message to oneShotCh -> Check len delay = 1 and queue = 0 ->
// -> Resume worker -> Send message to oneShotCh -> Check len delay = 0 and queue = 1
func TestDelayedWorker_Pause_BlockProcessing(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, _, _, _, obsManager, _ := setupTest(t, queueType)
			q := testRedis.Client

			// Create the channels
			oneShotCh := make(chan string, 10)
			initCh := make(chan string, 10)
			ackCh := make(chan string, 10)
			batchShotCh := make(chan string, 10)
			pauseCh := make(chan bool)

			delayedWorker := NewDelayedWorker(q, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), testutil.NewTestLogger(t), oneShotCh, initCh, ackCh, batchShotCh, pauseCh)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			readyCh := make(chan struct{})
			go delayedWorker.Run(ctx, readyCh)
			<-readyCh

			// Add a delayed task
			task := &contracts.JobTask{
				ID:     "123",
				Type:   "test-action",
				UserID: "user1",
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			err = q.Enqueue(ctx, redisclient.DelayJobs, "test-action", taskJSON)
			require.NoError(t, err)

			// Pause the worker
			pauseCh <- true
			time.Sleep(50 * time.Millisecond)

			// Try to process - must be ignored
			oneShotCh <- "test-action"
			time.Sleep(100 * time.Millisecond)

			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), queueLen, "the task must not be moved to the main queue")

			delayLen, err := q.GetQueueLength(ctx, redisclient.DelayJobs, "test-action")
			require.NoError(t, err)
			assert.Equal(t, int64(1), delayLen, "the task must stay in the Delay queue")

			// Resume the worker
			pauseCh <- false
			time.Sleep(50 * time.Millisecond)

			// Try to process
			oneShotCh <- "test-action"
			time.Sleep(100 * time.Millisecond)

			queueLen, err = q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(1), queueLen, "the task must be moved to the main queue")

			delayLen, err = q.GetQueueLength(ctx, redisclient.DelayJobs, "test-action")
			require.NoError(t, err)
			assert.Equal(t, int64(0), delayLen, "the Delay queue must be empty")
		})
	}
}
