package worker

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_k8s "github.com/kretto-io/kretto/internal/testutil/k8s"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
	k8s "github.com/kretto-io/kretto/kubernetes"
	redisclient "github.com/kretto-io/kretto/redis"
)

// TestWorker_ProcessValidTask checks how the main worker handles a queue message.
// After the message is received a job must be created in k8s.
//
// Route: Add task to queue -> Run worker -> Check has job in k8s and len queue = 0
func TestWorker_ProcessValidTask(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, fakeK8s, limiter, _, obsManager, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			pauseCh := make(chan bool)

			metrics := testutil_observability.NewTestMetrics(t)
			worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), metrics, actionProvider, testutil.NewTestLogger(t), pauseCh)

			err := limiter.Init(ctx, actionProvider)
			require.NoError(t, err)

			task := &contracts.JobTask{
				ID:      "test-123",
				Type:    "test-action",
				UserID:  "user-456",
				Payload: json.RawMessage(`{"command":"echo hello"}`),
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			err = q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON)
			require.NoError(t, err)

			go worker.Run(ctx)

			time.Sleep(100 * time.Millisecond)

			// Check that the Job is created in k8s
			jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			assert.Equal(t, 1, len(jobs.Items), "1 Job must exist in k8s")
			assert.Equal(t, task.ID, jobs.Items[0].Name, "the Job name in k8s must match the template")

			// Check that the task is removed from the queue
			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), queueLen, "the queue must be empty")

			// Check that the received-task metrics are incremented on receipt
			assert.Equal(t, float64(1), promtest.ToFloat64(metrics.TasksTotal.WithLabelValues(task.Type)),
				"kretto_tasks_total must count the received tasks per action")

			// The created-Jobs counter is written by the Job informer (kubernetes/controller/job.go),
			// not the worker: otherwise the count would double and CronJob/kubectl Jobs would be missed
			assert.Equal(t, float64(0), promtest.ToFloat64(metrics.TasksCreated), "the worker must not write kretto_tasks_created_total")
		})
	}
}

// TestWorker_InvalidJSON checks how the main worker handles a queue message with invalid JSON.
// After the message is received the entry must be moved to the DLQ.
//
// Route: Add task to queue -> Run worker -> Check len dlq = 1 and queue = 0
func TestWorker_InvalidJSON(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, fakeK8s, limiter, _, obsManager, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			pauseCh := make(chan bool)

			worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), pauseCh)

			invalidJSON := `{"invalid": json, "missing": quotes}`
			err := q.Enqueue(ctx, redisclient.QueueJobs, "", []byte(invalidJSON))
			require.NoError(t, err)

			go worker.Run(ctx)
			time.Sleep(100 * time.Millisecond)

			// Check that the task is moved to the DLQ
			dlqLen, err := q.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(1), dlqLen, "the DLQ must hold 1 message")

			// Check that the main queue is empty
			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), queueLen, "the main queue must be empty")
		})
	}
}

// TestWorker_UnknownActionType checks how the main worker handles a queue message
// with an unconfigured action. After the message is received the entry must be moved to the DLQ.
//
// Route: Add task to queue -> Run worker -> Check len dlq = 1 and queue = 0
func TestWorker_UnknownActionType(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, fakeK8s, limiter, _, obsManager, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			pauseCh := make(chan bool)

			worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), pauseCh)

			task := &contracts.JobTask{
				ID:      "test-123",
				Type:    "unknown-action",
				UserID:  "user-456",
				Payload: json.RawMessage(`{"command":"echo hello"}`),
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			err = q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON)
			require.NoError(t, err)

			go worker.Run(ctx)
			time.Sleep(100 * time.Millisecond)

			// Check that the task is moved to the DLQ
			dlqLen, err := q.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(1), dlqLen, "the DLQ must hold 1 message")

			// Check that the main queue is empty
			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), queueLen, "the main queue must be empty")
		})
	}
}

// TestWorker_MissingRequiredFields checks how the main worker handles a queue message
// with missing fields. After the message is received the entry must be moved to the DLQ.
//
// Route: Add task to queue -> Run worker -> Check len dlq = 1 and queue = 0
func TestWorker_MissingRequiredFields(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, fakeK8s, limiter, _, obsManager, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			pauseCh := make(chan bool)

			worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), pauseCh)

			task := &contracts.JobTask{
				ID:      "test-123",
				UserID:  "user-456",
				Payload: json.RawMessage(`{"command":"echo hello"}`),
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			err = q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON)
			require.NoError(t, err)

			go worker.Run(ctx)
			time.Sleep(100 * time.Millisecond)

			// Check that the task is moved to the DLQ
			dlqLen, err := q.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(1), dlqLen, "the DLQ must hold 1 message")

			// Check that the main queue is empty
			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), queueLen, "the main queue must be empty")
		})
	}
}

// TestWorker_LimitExceeded checks that with a full limiter counter the entry is
// moved to Delayed and no Job is created in k8s
//
// Route: Init limiter -> Fill limiter -> Add task to queue -> Run worker -> Check len delay = 1 and queue = 0 ->
// -> Check empty jobs in k8s
func TestWorker_LimitExceeded(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, fakeK8s, limiter, _, obsManager, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			pauseCh := make(chan bool)

			worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), pauseCh)

			err := limiter.Init(ctx, actionProvider)
			require.NoError(t, err)

			for i := 0; i < 5; i++ {
				limiter.Acquire("test-action", "active-job-"+strconv.Itoa(i), 1)
			}

			task := &contracts.JobTask{
				ID:      "test-123",
				Type:    "test-action",
				UserID:  "user-456",
				Payload: json.RawMessage(`{"command":"echo hello"}`),
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			err = q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON)
			require.NoError(t, err)

			go worker.Run(ctx)
			time.Sleep(100 * time.Millisecond)

			// Check that the task is moved to the delay queue
			delayLen, err := q.GetQueueLength(ctx, redisclient.DelayJobs, task.Type)
			require.NoError(t, err)
			assert.Equal(t, int64(1), delayLen, "the delay queue for test-action must hold 1 message")

			// Check that the main queue is empty
			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), queueLen, "the main queue must be empty")

			// Check that the Job is NOT created in k8s
			jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			assert.Equal(t, 0, len(jobs.Items), "there must be no created Jobs in k8s")
		})
	}
}

// TestWorker_JobAlreadyExists checks that no Job with an existing name is created in k8s
//
// Route: Add task to queue -> Add Job to k8s -> Run worker -> Check len queue = 0 ->
// -> Check count Jobs = 1 in k8s
func TestWorker_JobAlreadyExists(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, fakeK8s, limiter, _, obsManager, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			pauseCh := make(chan bool)

			worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), pauseCh)

			err := limiter.Init(ctx, actionProvider)
			require.NoError(t, err)

			task := &contracts.JobTask{
				ID:      "test-123",
				Type:    "test-action",
				UserID:  "user-456",
				Payload: json.RawMessage(`{"command":"echo hello"}`),
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			existingJob := &batchv1.Job{
				ObjectMeta: metav1.ObjectMeta{
					Name:      task.ID,
					Namespace: conf.Config.Kubernetes.Namespace,
				},
			}

			// Create the job beforehand
			_, err = fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(ctx, existingJob, metav1.CreateOptions{})
			require.NoError(t, err)

			err = q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON)
			require.NoError(t, err)

			go worker.Run(ctx)
			time.Sleep(100 * time.Millisecond)

			// Check that the main queue is empty
			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), queueLen, "the main queue must be empty")

			// Check that no second Job is created in k8s
			jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			assert.Equal(t, 1, len(jobs.Items), "exactly 1 Job must exist in k8s")
		})
	}
}

// TestWorker_ContextCancellation checks that a worker whose context is already cancelled does not
// take a task: the message stays in the queue and no Job is created.
//
// Route: Add task to queue -> Cancel context -> Run worker -> Queue len = 1, no Job
func TestWorker_ContextCancellation(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, fakeK8s, limiter, _, obsManager, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			pauseCh := make(chan bool)

			worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), pauseCh)

			task := &contracts.JobTask{
				ID:      "test-123",
				Type:    "test-action",
				UserID:  "user-456",
				Payload: json.RawMessage(`{"command":"echo hello"}`),
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			require.NoError(t, q.Enqueue(context.Background(), redisclient.QueueJobs, "", taskJSON))

			// Cancel before the worker starts: the Run loop sees Done and exits without dequeuing.
			// Cancelling after `go worker.Run(ctx)` raced with the first dequeue — under load the
			// worker could take the task and ack it before cancel() ran.
			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			stopped := make(chan struct{})
			go func() {
				worker.Run(ctx)
				close(stopped)
			}()

			select {
			case <-stopped:
			case <-time.After(3 * time.Second):
				t.Fatal("the worker did not stop on a cancelled context")
			}

			requireQueueLen(t, q, context.Background(), redisclient.QueueJobs, "", 1)

			jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(context.Background(), metav1.ListOptions{})
			require.NoError(t, err)
			assert.Empty(t, jobs.Items, "no Job must be created")
		})
	}
}

// TestWorker_Pause_BlockProcessing checks the worker pause and resume
// after the matching message arrives on the channel.
//
// Route: Run Worker ->  Pause worker -> Add task to queue -> Check len queue = 1 and count jobs k8s = 0 ->
// -> Resume worker -> Check len queue = 0 and count jobs k8s = 1
func TestWorker_Pause_BlockProcessing(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, fakeK8s, limiter, _, obsManager, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			pauseCh := make(chan bool)

			worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), pauseCh)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			limiter.Init(ctx, actionProvider)

			go worker.Run(ctx)
			time.Sleep(100 * time.Millisecond)

			// Pause the worker
			pauseCh <- true

			// Add a task to the main queue
			task := &contracts.JobTask{
				ID:     "123",
				Type:   "test-action",
				UserID: "user1",
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			err = q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON)
			require.NoError(t, err)

			time.Sleep(100 * time.Millisecond)

			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(1), queueLen, "the task must stay in the main queue")

			jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			assert.Equal(t, 0, len(jobs.Items), "the Job must not exist in k8s")

			// Resume the worker
			pauseCh <- false
			time.Sleep(150 * time.Millisecond)

			queueLen, err = q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), queueLen, "the main queue must be empty after the pause is lifted")

			jobs, err = fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			assert.Equal(t, 1, len(jobs.Items), "1 Job must exist in k8s after the pause is lifted")
		})
	}
}

// TestWorker_ActionExecutionAlreadyExists checks that the Worker does not create a Job
// when an ActionExecution exists already (even when there is no Job in k8s).
//
// Route: Set HasActionExecutionResult=true -> Add task to queue -> Run worker ->
// -> Check count jobs = 0 and queue = 0
func TestWorker_ActionExecutionAlreadyExists(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, fakeK8s, limiter, _, obsManager, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			pauseCh := make(chan bool)

			worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), pauseCh)

			err := limiter.Init(ctx, actionProvider)
			require.NoError(t, err)

			// Set that the ActionExecution exists already
			testAP := actionProvider.(*testutil.TestActionProvider)
			testAP.HasActionExecutionResult = true

			task := &contracts.JobTask{
				ID:      "test-123",
				Type:    "test-action",
				UserID:  "user-456",
				Payload: json.RawMessage(`{"command":"echo hello"}`),
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			err = q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON)
			require.NoError(t, err)

			go worker.Run(ctx)
			time.Sleep(100 * time.Millisecond)

			// Check that no Job is created in k8s
			jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			assert.Equal(t, 0, len(jobs.Items), "there must be no created Jobs in k8s: the ActionExecution already exists")

			// Check that the main queue is empty (the message is handled)
			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), queueLen, "the main queue must be empty")
		})
	}
}

// TestWorker_ManualRunCronJob_DisabledActionCreatesJob checks that a manual run
// A CronJob with enabled=false and manualRun=true creates a Job (it does not go to the DLQ).
//
// Route: Add cron action (enabled=false, manualRun=true) -> Create CronJob in k8s ->
// -> Init limiter -> Add task to queue -> Run worker -> Check 1 Job created and queue = 0
func TestWorker_ManualRunCronJob_DisabledActionCreatesJob(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, fakeK8s, limiter, config, obsManager, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			config.WithActions([]v1alpha1.Action{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "test-action",
					},
					Spec: v1alpha1.ActionSpec{
						Params: &v1alpha1.ParamsConfig{
							Enabled:   false,
							Limit:     5,
							ManualRun: true,
						},
						Spec: &v1alpha1.SpecConfig{
							Container: &v1alpha1.Container{
								Image: "alpine:latest",
							},
							ActiveDeadlineSeconds: 300,
						},
						Cron: &v1alpha1.CronConfig{
							Schedule: "*/5 * * * *",
						},
					},
				},
			})

			testutil_k8s.CreateCronJobForManualRun(t, fakeK8s, "test-action")

			pauseCh := make(chan bool)
			worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), pauseCh)

			err := limiter.Init(ctx, actionProvider)
			require.NoError(t, err)

			task := &contracts.JobTask{
				ID:      "test-123",
				Type:    "test-action",
				UserID:  "user-456",
				Payload: json.RawMessage(`{"command":"echo hello"}`),
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			err = q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON)
			require.NoError(t, err)

			go worker.Run(ctx)
			time.Sleep(100 * time.Millisecond)

			jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			assert.Equal(t, 1, len(jobs.Items), "a manual run of a disabled CronJob must create a Job")

			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), queueLen, "the main queue must be empty")
		})
	}
}

// TestWorker_ManualRunCronJob_ManualRunDisabled checks that a manual CronJob run
// with manualRun=false goes to the DLQ with the manual_run_disabled reason.
//
// Route: Add cron action (manualRun=false) -> Init limiter -> Add task to queue ->
// -> Run worker -> Check DLQ = 1, queue = 0, no Job
func TestWorker_ManualRunCronJob_ManualRunDisabled(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, fakeK8s, limiter, config, obsManager, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			config.WithActions([]v1alpha1.Action{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "test-action",
					},
					Spec: v1alpha1.ActionSpec{
						Params: &v1alpha1.ParamsConfig{
							Enabled:   true,
							Limit:     5,
							ManualRun: false,
						},
						Spec: &v1alpha1.SpecConfig{
							Container: &v1alpha1.Container{
								Image: "alpine:latest",
							},
							ActiveDeadlineSeconds: 300,
						},
						Cron: &v1alpha1.CronConfig{
							Schedule: "*/5 * * * *",
						},
					},
				},
			})

			pauseCh := make(chan bool)
			worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), pauseCh)

			err := limiter.Init(ctx, actionProvider)
			require.NoError(t, err)

			task := &contracts.JobTask{
				ID:      "test-123",
				Type:    "test-action",
				UserID:  "user-456",
				Payload: json.RawMessage(`{"command":"echo hello"}`),
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			err = q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON)
			require.NoError(t, err)

			go worker.Run(ctx)
			time.Sleep(100 * time.Millisecond)

			dlqLen, err := q.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(1), dlqLen, "the DLQ must hold 1 message")

			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), queueLen, "the main queue must be empty")

			jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			assert.Equal(t, 0, len(jobs.Items), "the Job must not be created")
		})
	}
}

// TestWorker_NonCronAction_Disabled checks that a regular (non-cron) action
// with enabled=false goes to the DLQ with the action_disabled reason.
//
// Route: Add non-cron action (enabled=false) -> Init limiter -> Add task to queue ->
// -> Run worker -> Check DLQ = 1, queue = 0, no Job
func TestWorker_NonCronAction_Disabled(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, fakeK8s, limiter, config, obsManager, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			config.WithActions([]v1alpha1.Action{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "test-action",
					},
					Spec: v1alpha1.ActionSpec{
						Params: &v1alpha1.ParamsConfig{
							Enabled: false,
							Limit:   5,
						},
						Spec: &v1alpha1.SpecConfig{
							Container: &v1alpha1.Container{
								Image: "alpine:latest",
							},
							ActiveDeadlineSeconds: 300,
						},
					},
				},
			})

			pauseCh := make(chan bool)
			worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), pauseCh)

			err := limiter.Init(ctx, actionProvider)
			require.NoError(t, err)

			task := &contracts.JobTask{
				ID:      "test-123",
				Type:    "test-action",
				UserID:  "user-456",
				Payload: json.RawMessage(`{"command":"echo hello"}`),
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			err = q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON)
			require.NoError(t, err)

			go worker.Run(ctx)
			time.Sleep(100 * time.Millisecond)

			dlqLen, err := q.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(1), dlqLen, "the DLQ must hold 1 message")

			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), queueLen, "the main queue must be empty")

			jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			assert.Equal(t, 0, len(jobs.Items), "the Job must not be created")

			// The DLQ trace: without it the poll API would answer 404 and the failure reason would stay invisible
			hint, ok := q.GetDLQHint(ctx, "test-123")
			require.True(t, ok, "the DLQ trace must be recorded")
			assert.Equal(t, contracts.DeadLetterReasonActionDisabled, hint.Reason)
			assert.Equal(t, "test-action", hint.Action)
		})
	}
}

// TestWorker_ManualRunCronJob_ForbidBlocksRun checks that a manual CronJob run
// with concurrencyPolicy=Forbid while a Job is active goes to the DLQ instead of creating a Job.
//
// Route: Add cron action (manualRun=true, concurrencyPolicy=Forbid) ->
// -> Init limiter -> reserve the slot (emulating an active Job) ->
// -> Add task to queue -> Run worker -> Check DLQ=1, queue=0, Jobs=0
func TestWorker_ManualRunCronJob_ForbidBlocksRun(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, fakeK8s, limiter, config, obsManager, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			config.WithActions([]v1alpha1.Action{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "test-action",
					},
					Spec: v1alpha1.ActionSpec{
						Params: &v1alpha1.ParamsConfig{
							Enabled:   true,
							Limit:     5,
							ManualRun: true,
						},
						Spec: &v1alpha1.SpecConfig{
							Container: &v1alpha1.Container{
								Image: "alpine:latest",
							},
							ActiveDeadlineSeconds: 300,
						},
						Cron: &v1alpha1.CronConfig{
							Schedule:          "*/5 * * * *",
							ConcurrencyPolicy: v1alpha1.ConcurrencyPolicyForbid,
						},
					},
				},
			})

			pauseCh := make(chan bool)
			worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), pauseCh)

			err := limiter.Init(ctx, actionProvider)
			require.NoError(t, err)

			// Emulate an already active Job for this action.
			require.True(t, limiter.Acquire("test-action", "active-job", 1))

			task := &contracts.JobTask{
				ID:      "test-123",
				Type:    "test-action",
				UserID:  "user-456",
				Payload: json.RawMessage(`{"command":"echo hello"}`),
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			err = q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON)
			require.NoError(t, err)

			go worker.Run(ctx)
			time.Sleep(100 * time.Millisecond)

			dlqLen, err := q.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(1), dlqLen, "a task with Forbid while a Job is active must go to the DLQ")

			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), queueLen, "the main queue must be empty")

			jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			assert.Equal(t, 0, len(jobs.Items), "the Job must not be created with Forbid")
		})
	}
}

// TestWorker_ManualRunCronJob_ReplaceReplacesActiveJob checks that a manual CronJob run
// with concurrencyPolicy=Replace while a Job is active deletes it and creates a new one (no DLQ).
//
// Route: Add cron action (manualRun=true, concurrencyPolicy=Replace, limit=1) ->
// -> Create a CronJob plus an active Job in k8s -> Init limiter (counter=1) ->
// -> Add task to queue -> Run worker -> Check the active Job is deleted, the new one created, counter=1, DLQ=0
func TestWorker_ManualRunCronJob_ReplaceReplacesActiveJob(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, fakeK8s, limiter, config, obsManager, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			config.WithActions([]v1alpha1.Action{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "test-action",
					},
					Spec: v1alpha1.ActionSpec{
						Params: &v1alpha1.ParamsConfig{
							Enabled:   true,
							Limit:     1,
							ManualRun: true,
						},
						Spec: &v1alpha1.SpecConfig{
							Container: &v1alpha1.Container{
								Image: "alpine:latest",
							},
							ActiveDeadlineSeconds: 300,
						},
						Cron: &v1alpha1.CronConfig{
							Schedule:          "*/5 * * * *",
							ConcurrencyPolicy: v1alpha1.ConcurrencyPolicyReplace,
						},
					},
				},
			})

			// The CronJob whose template the worker uses to create a new Job
			testutil_k8s.CreateCronJobForManualRun(t, fakeK8s, "test-action")

			// The active Job that Replace must delete
			activeJob := &batchv1.Job{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "active-job",
					Namespace: conf.Config.Kubernetes.Namespace,
					Labels: map[string]string{
						"owner":      "kretto",
						"job_type":   "test-action",
						"trigger-by": contracts.TriggerAPI,
						"job_id":     "old-123",
					},
				},
				Status: batchv1.JobStatus{
					Active:    1,
					Ready:     ptr.To(int32(1)),
					StartTime: &metav1.Time{Time: time.Now()},
				},
			}
			_, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(ctx, activeJob, metav1.CreateOptions{})
			require.NoError(t, err)

			pauseCh := make(chan bool)
			worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), pauseCh)

			err = limiter.Init(ctx, actionProvider)
			require.NoError(t, err)
			counter, _ := limiter.GetActionCounter("test-action")
			assert.Equal(t, 1, counter, "Init must count the active Job")

			task := &contracts.JobTask{
				ID:      "test-123",
				Type:    "test-action",
				UserID:  "user-456",
				Payload: json.RawMessage(`{"command":"echo hello"}`),
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			err = q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON)
			require.NoError(t, err)

			go worker.Run(ctx)
			time.Sleep(100 * time.Millisecond)

			// The active Job is deleted, only the new Job remains
			jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			require.Equal(t, 1, len(jobs.Items), "Replace must leave the new Job only")
			assert.NotEqual(t, "active-job", jobs.Items[0].Name, "the active Job must be deleted")

			// The limiter counter stayed 1 (one new active Job)
			counter, _ = limiter.GetActionCounter("test-action")
			assert.Equal(t, 1, counter, "the limiter counter must stay 1 after Replace")

			// The task did not go to the DLQ and the queue is empty
			dlqLen, err := q.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), dlqLen, "Replace must not send the task to the DLQ")

			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), queueLen, "the main queue must be empty")
		})
	}
}

// TestWorker_Integration_SingleLimiterAcquire checks that after a manual Job is created
// and the following "add" event from the job controller the limiter counter grows exactly once.
//
// Route: Init limiter -> Add task -> Run worker (creates the Job, increments the limiter) ->
// -> Emulate a hub add -> Check counter == 1
func TestWorker_Integration_SingleLimiterAcquire(t *testing.T) {
	manager, testRedis, fakeK8s, limiter, _, obsManager, actionProvider := setupTest(t, "list")
	q := testRedis.Client

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	pauseCh := make(chan bool)
	worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), pauseCh)

	err := limiter.Init(ctx, actionProvider)
	require.NoError(t, err)

	task := &contracts.JobTask{
		ID:      "test-123",
		Type:    "test-action",
		UserID:  "user-456",
		Payload: json.RawMessage(`{"command":"echo hello"}`),
	}
	taskJSON, err := json.Marshal(task)
	require.NoError(t, err)

	err = q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON)
	require.NoError(t, err)

	go worker.Run(ctx)
	time.Sleep(100 * time.Millisecond)

	counter, ok := limiter.GetActionCounter("test-action")
	require.True(t, ok)
	assert.Equal(t, 1, counter, "after the Job is created the limiter counter must be 1")

	// Emulate an "add" event from the job controller (the Kubernetes watch saw a new Job).
	// The Job was created by the worker, so the trigger source is "api".
	manager.HandleJobEvent(&contracts.JobStatusChange{
		Name:      task.ID,
		JobType:   task.Type,
		EventType: "add",
		Trigger:   contracts.TriggerAPI,
		NewStatus: k8s.JobCreated,
	})

	counter, ok = limiter.GetActionCounter("test-action")
	require.True(t, ok)
	assert.Equal(t, 1, counter, "the increment must not be duplicated by the job controller")
}

// TestWorker_DeduplicationTransferID checks the message deduplication in the stream queue
// by the _transfer_id field. Two messages with the same transfer_id: the first is handled
// and creates a Job, the second is recognised as a duplicate (ack without creating a Job).
// The list queue has no deduplication and creates both Jobs.
//
// Route: Enqueue 2 tasks with same _transfer_id -> Run worker ->
// -> Check count jobs = 1 and queue = 0 and business:processed key exists
func TestWorker_DeduplicationTransferID(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, fakeK8s, limiter, _, obsManager, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			pauseCh := make(chan bool)
			worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), pauseCh)

			err := limiter.Init(ctx, actionProvider)
			require.NoError(t, err)

			sharedTransferID := "transfer-abc-123"

			task1 := &contracts.JobTask{
				ID:      "task-1",
				Type:    "test-action",
				UserID:  "user-456",
				Payload: json.RawMessage(`{"command":"echo first"}`),
			}
			task1JSON, err := json.Marshal(task1)
			require.NoError(t, err)

			task2 := &contracts.JobTask{
				ID:      "task-2",
				Type:    "test-action",
				UserID:  "user-456",
				Payload: json.RawMessage(`{"command":"echo second"}`),
			}
			task2JSON, err := json.Marshal(task2)
			require.NoError(t, err)

			if queueType == "stream" {
				// Use direct Redis access to add with _transfer_id
				streamName := conf.Config.Kubernetes.Namespace + ":streams:queued"

				_, err = testRedis.XAddTaskToQueue(ctx, redisclient.QueueJobs, streamName, "test-action", task1JSON, map[string]interface{}{
					"_transfer_id": sharedTransferID,
				})
				require.NoError(t, err)

				_, err = testRedis.XAddTaskToQueue(ctx, redisclient.QueueJobs, streamName, "test-action", task2JSON, map[string]interface{}{
					"_transfer_id": sharedTransferID,
				})
				require.NoError(t, err)
			} else {
				err = q.Enqueue(ctx, redisclient.QueueJobs, "", task1JSON)
				require.NoError(t, err)

				err = q.Enqueue(ctx, redisclient.QueueJobs, "", task2JSON)
				require.NoError(t, err)
			}

			go worker.Run(ctx)
			time.Sleep(100 * time.Millisecond)

			jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)

			if queueType == "stream" {
				require.Equal(t, 1, len(jobs.Items), "the stream queue must create only 1 Job (deduplication by _transfer_id)")
				assert.Equal(t, task1.ID, jobs.Items[0].Name, "The first task must have created a Job")
			} else {
				assert.Equal(t, 2, len(jobs.Items), "the list queue must create 2 Jobs (no deduplication)")
			}

			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), queueLen, "the main queue must be empty")

			// Check that the business:processed key is set for the stream
			if queueType == "stream" {
				processed, err := q.IsBusinessProcessed(ctx, sharedTransferID)
				require.NoError(t, err)
				assert.True(t, processed, "The business:processed key must be set for the processed transfer_id")
			}
		})
	}
}

// TestWorker_IngestRetrySameJobIDCreatesSingleJob checks that an ingest retry is safe:
// a producer that got 503 + Retry-After repeats POST /jobs with the same id — no second Job
// must appear. The guarantee is not deduplication by `_transfer_id` (it exists only for stream
// and only for internal moves) but the deterministic Job name: the worker sees an existing Job
// with name = task id and acknowledges the message without a second run (createKubernetesJob).
//
// Route: Enqueue the same task id ×2 -> Run worker -> 1 Job (name = id), queue = 0, dlq = 0
func TestWorker_IngestRetrySameJobIDCreatesSingleJob(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}

	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, fakeK8s, limiter, _, obsManager, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), make(chan bool))

			err := limiter.Init(ctx, actionProvider)
			require.NoError(t, err)

			task := &contracts.JobTask{
				ID:      "retry-123",
				Type:    "test-action",
				UserID:  "user-456",
				Payload: json.RawMessage(`{"command":"echo retry"}`),
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			// The first producer attempt and the retry after 503 + Retry-After share the same id
			require.NoError(t, q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON))
			require.NoError(t, q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON))

			go worker.Run(ctx)

			// Both messages must be acknowledged (the second as a duplicate by Job name)
			require.Eventually(t, func() bool {
				queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
				return err == nil && queueLen == 0
			}, 5*time.Second, 50*time.Millisecond, "both messages must be acknowledged (ack)")

			// Exactly one Job is created and its name is the task id
			jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			require.Equal(t, 1, len(jobs.Items), "a repeated ingest must not create a second Job")
			assert.Equal(t, task.ID, jobs.Items[0].Name, "the Job name is deterministic: name = task id")

			// A repeat is not an error: it does not go to the DLQ
			dlqLen, err := q.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), dlqLen, "a repeated ingest must not go to the DLQ")
		})
	}
}

// TestWorker_K8sValidationErrorMovesToDLQ checks that on a validation error
// on Job creation (Reason=Invalid) the message goes to the DLQ instead of returning
// into the main queue for an endless retry.
//
// Route: Add task to queue -> Run worker -> Create returns Invalid -> Check dlq = 1, queue = 0
func TestWorker_K8sValidationErrorMovesToDLQ(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}

	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, fakeK8s, limiter, _, obsManager, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			fakeK8s.PrependReactor("create", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewInvalid(
					schema.GroupKind{Group: "batch", Kind: "Job"},
					"test-job",
					field.ErrorList{
						field.Invalid(field.NewPath("spec", "template", "labels"), "test-job", "must be no more than 63 characters"),
					},
				)
			})

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			pauseCh := make(chan bool)

			worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), pauseCh)

			err := limiter.Init(ctx, actionProvider)
			require.NoError(t, err)

			task := &contracts.JobTask{
				ID:      "test-123",
				Type:    "test-action",
				UserID:  "user-456",
				Payload: json.RawMessage(`{"command":"echo hello"}`),
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			err = q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON)
			require.NoError(t, err)

			go worker.Run(ctx)

			time.Sleep(100 * time.Millisecond)

			// Check that the job is moved to the DLQ
			dlqLen, err := q.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(1), dlqLen, "the DLQ must hold 1 message")

			// Check that the main queue is empty
			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), queueLen, "the main queue must be empty")

			// Check that no Job is created
			jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			assert.Equal(t, 0, len(jobs.Items), "the Job must not be created")
		})
	}
}

// TestWorker_K8sForbiddenErrorMovesToDLQ checks that when Job creation is forbidden
// (Reason=Forbidden, an admission webhook or RBAC refusal for example) the message goes to the DLQ,
// rather than returning to the main queue for an endless retry.
//
// Route: Add task to queue -> Run worker -> Create returns Forbidden -> Check dlq = 1, queue = 0
func TestWorker_K8sForbiddenErrorMovesToDLQ(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}

	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, fakeK8s, limiter, _, obsManager, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			fakeK8s.PrependReactor("create", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewForbidden(
					schema.GroupResource{Group: "batch", Resource: "jobs"},
					"test-job",
					errors.New("admission webhook denied the request"),
				)
			})

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			pauseCh := make(chan bool)

			// Metrics to check the DLQ move counter (kretto_tasks_moved_total)
			metrics := testutil_observability.NewTestMetrics(t)

			worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), metrics, actionProvider, testutil.NewTestLogger(t), pauseCh)

			err := limiter.Init(ctx, actionProvider)
			require.NoError(t, err)

			task := &contracts.JobTask{
				ID:      "test-123",
				Type:    "test-action",
				UserID:  "user-456",
				Payload: json.RawMessage(`{"command":"echo hello"}`),
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			err = q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON)
			require.NoError(t, err)

			// For list: pre-fill the attempts hash — the DLQ branch must clear it (Ack → HDEL).
			// The value is below --redis-max-attempts-for-move-to-dlq, otherwise the message goes to the DLQ in Dequeue already.
			if queueType == "list" {
				attemptsTableKey := conf.Config.Dispatcher.PrefixQueue + ":queued:attempts"
				require.NoError(t, testRedis.RawClient.HSet(ctx, attemptsTableKey, task.ID, 1).Err())
			}

			go worker.Run(ctx)

			time.Sleep(100 * time.Millisecond)

			// Check that the job is moved to the DLQ
			dlqLen, err := q.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(1), dlqLen, "the DLQ must hold 1 message")

			// The DLQ message body: the move reason and the original payload (what the operator inspects)
			assertDeadLetterMessage(t, ctx, q, "admission webhook denied the request", task.ID)

			// The DLQ move metric
			assert.Equal(t, 1.0, promtest.ToFloat64(metrics.TasksMoved.WithLabelValues(
				strings.ToLower(redisclient.QueueJobs), strings.ToLower(redisclient.DeadLetterJobs))),
				"kretto_tasks_moved_total{source=queuejobs,target=deadletterjobs} must grow")

			// list: the in-flight list and the attempts hash are cleared after Ack in the DLQ branch
			if queueType == "list" {
				queuedKey := conf.Config.Dispatcher.PrefixQueue + ":queued"

				processingLen, err := testRedis.RawClient.LLen(ctx, queuedKey+":processing").Result()
				require.NoError(t, err)
				assert.Equal(t, int64(0), processingLen, "the processing list must be empty")

				attemptsLen, err := testRedis.RawClient.HLen(ctx, queuedKey+":attempts").Result()
				require.NoError(t, err)
				assert.Equal(t, int64(0), attemptsLen, "the attempt counter must be cleared by the DLQ move")
			}

			// Check that the main queue is empty
			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), queueLen, "the main queue must be empty")

			// Check that no Job is created
			jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			assert.Equal(t, 0, len(jobs.Items), "the Job must not be created")
		})
	}
}

// TestWorker_TransientK8sErrorKeepsInQueue checks that a transient error
// on Job creation (not Reason=Invalid) returns the message to the main queue,
// instead of sending it to the DLQ.
//
// Route: Add task to queue -> Run worker -> Create returns InternalError -> Check queue = 1, dlq = 0
func TestWorker_TransientK8sErrorKeepsInQueue(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}

	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, fakeK8s, limiter, _, obsManager, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			fakeK8s.PrependReactor("create", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewInternalError(errors.New("transient boom"))
			})

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			pauseCh := make(chan bool)

			// Metrics to check that the DLQ move counter does NOT grow
			metrics := testutil_observability.NewTestMetrics(t)

			worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), metrics, actionProvider, testutil.NewTestLogger(t), pauseCh)

			err := limiter.Init(ctx, actionProvider)
			require.NoError(t, err)

			task := &contracts.JobTask{
				ID:      "test-123",
				Type:    "test-action",
				UserID:  "user-456",
				Payload: json.RawMessage(`{"command":"echo hello"}`),
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			err = q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON)
			require.NoError(t, err)

			go worker.Run(ctx)

			time.Sleep(100 * time.Millisecond)

			// Check that the message returned to the main queue
			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(1), queueLen, "the message must return to the main queue")

			// Check that the DLQ stayed empty
			dlqLen, err := q.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), dlqLen, "the DLQ must stay empty")

			// The DLQ move counter must not grow: the message returned to the queue
			assert.Equal(t, 0.0, promtest.ToFloat64(metrics.TasksMoved.WithLabelValues(
				strings.ToLower(redisclient.QueueJobs), strings.ToLower(redisclient.DeadLetterJobs))),
				"kretto_tasks_moved_total{queuejobs->deadletterjobs} must not grow")

			// Check that no Job is created
			jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			assert.Equal(t, 0, len(jobs.Items), "the Job must not be created")
		})
	}
}

// TestWorker_IDReusedForAnotherAction checks that a task whose id is taken by a Job
// another action goes to the DLQ with the id_reused reason: by contract the id is unique in the namespace,
// and the Job name = id, so a second Job with that name cannot be created.
//
// Route: Create Job(name=id, job_type="other-action") -> Enqueue task with the same id and
// type="test-action" -> Run worker -> Check jobs=1, DLQ=1, main queue=0
func TestWorker_IDReusedForAnotherAction(t *testing.T) {
	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			_, testRedis, fakeK8s, limiter, _, obsManager, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			pauseCh := make(chan bool)
			worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), pauseCh)

			require.NoError(t, limiter.Init(ctx, actionProvider))

			task := &contracts.JobTask{
				ID:      "reused-1",
				Type:    "test-action",
				UserID:  "user-1",
				Payload: json.RawMessage(`{"command":"echo reused"}`),
			}
			taskJSON, err := json.Marshal(task)
			require.NoError(t, err)

			// A Job with the same name (= id) exists already but belongs to another action
			existingJob := &batchv1.Job{
				ObjectMeta: metav1.ObjectMeta{
					Name:      task.ID,
					Namespace: conf.Config.Kubernetes.Namespace,
					Labels: map[string]string{
						"owner":    "kretto",
						"job_id":   task.ID,
						"job_type": "other-action",
					},
				},
			}

			_, err = fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(ctx, existingJob, metav1.CreateOptions{})
			require.NoError(t, err)

			require.NoError(t, q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON))

			go worker.Run(ctx)
			time.Sleep(100 * time.Millisecond)

			// A second Job is not created
			jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			assert.Equal(t, 1, len(jobs.Items), "a second Job must not be created")

			// The task is moved to the DLQ
			dlqLen, err := q.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(1), dlqLen, "the task must be moved to the DLQ")

			// The reason is the id reuse under another action
			dlqPage, err := q.GetQueueMessages(ctx, redisclient.DeadLetterJobs, "", contracts.QueueMessagesLimitDefault, "")
			require.NoError(t, err)
			require.Len(t, dlqPage.Messages, 1)
			assert.Equal(t, int64(1), dlqPage.Total, "total must match the DLQ length")
			assert.False(t, dlqPage.Truncated, "a single record with the default limit is not truncated")
			assert.Contains(t, string(dlqPage.Messages[0].Data), "existing_action=other-action",
				"the DLQ must record the id_reused reason")

			// The main queue is empty: the message is acknowledged
			queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(0), queueLen, "the main queue must be empty")
		})
	}
}

// assertDeadLetterMessage checks the DLQ message body: the move reason (JobDeadLetterTask.Error)
// and the stored original task payload — what the operator reads in the UI to investigate an incident.
//
// wantError == "" checks that the reason is non-empty only; wantPayloadID == "" skips the payload check.
//
// Route: GetQueueMessages(DeadLetterJobs) -> JobDeadLetterTask{id, error, task, created_at, updated_at}
func assertDeadLetterMessage(t *testing.T, ctx context.Context, q *redisclient.RedisClient, wantError, wantPayloadID string) {
	t.Helper()

	messages, err := q.GetQueueMessages(ctx, redisclient.DeadLetterJobs, "", contracts.QueueMessagesLimitDefault, "")
	require.NoError(t, err)
	require.Len(t, messages.Messages, 1, "the DLQ must hold exactly one message")

	var dlqTask contracts.JobDeadLetterTask
	require.NoError(t, json.Unmarshal(messages.Messages[0].Data, &dlqTask),
		"the DLQ message must be a valid JobDeadLetterTask")

	assert.NotEmpty(t, dlqTask.ID, "the DLQ message must have its own id")
	assert.NotNil(t, dlqTask.Task, "the DLQ must keep the original task payload")

	if wantError != "" {
		assert.Contains(t, dlqTask.Error, wantError, "the DLQ must carry the move reason")
	} else {
		assert.NotEmpty(t, dlqTask.Error, "the move reason must not be empty")
	}

	if wantPayloadID != "" {
		assert.Contains(t, string(messages.Messages[0].Data), wantPayloadID,
			"the DLQ must keep the original task payload")
	}
}

// TestReturnInFlight_NoPenalty: an already taken message on process shutdown (or worker pause)
// returns to the queue without penalty: RequeueFunc, not Nack, otherwise shutdown spends
// the attempt budget and brings the task closer to the `attempts_exhausted` DLQ.
func TestReturnInFlight_NoPenalty(t *testing.T) {
	t.Run("RequeueFunc is set: it is used, Nack is untouched", func(t *testing.T) {
		var requeued, nacked int

		msg := &contracts.QueueMessage{
			RequeueFunc: func() error { requeued++; return nil },
			NackFunc:    func() error { nacked++; return nil },
		}

		require.NoError(t, returnInFlight(msg))
		assert.Equal(t, 1, requeued)
		assert.Equal(t, 0, nacked, "Nack spends an attempt: not allowed on shutdown")
	})

	t.Run("RequeueFunc is unset: fallback to NackFunc", func(t *testing.T) {
		var nacked int

		msg := &contracts.QueueMessage{
			NackFunc: func() error { nacked++; return nil },
		}

		require.NoError(t, returnInFlight(msg))
		assert.Equal(t, 1, nacked)
	})
}

// TestAsRetryable: a transient API/webhook unavailability is wrapped into RetryableError
// with a class from the contract (the loop returns the message without spending an attempt); terminal errors pass through as is.
func TestAsRetryable(t *testing.T) {
	t.Run("a transient error becomes RetryableError", func(t *testing.T) {
		err := asRetryable(&apierrors.StatusError{ErrStatus: metav1.Status{Reason: metav1.StatusReasonInternalError}})

		var retryable *contracts.RetryableError
		require.ErrorAs(t, err, &retryable)
		assert.Equal(t, contracts.RetryClassInfraTransient, retryable.Class)
	})

	t.Run("a terminal error is not wrapped", func(t *testing.T) {
		err := asRetryable(&apierrors.StatusError{ErrStatus: metav1.Status{Reason: metav1.StatusReasonInvalid}})

		var retryable *contracts.RetryableError
		require.False(t, errors.As(err, &retryable))
		assert.True(t, apierrors.IsInvalid(err), "the terminal error classification must be preserved")
	})

	t.Run("nil stays nil", func(t *testing.T) {
		assert.NoError(t, asRetryable(nil))
	})
}

// TestRequeueForRetry: the single path for "we cannot handle it now" — the message goes
// to the queue through RequeueFunc (no attempt is spent), and on shutdown the loop ends.
func TestRequeueForRetry(t *testing.T) {
	newRetryWorker := func(t *testing.T) *Worker {
		t.Helper()

		return NewWorker(nil, nil, nil, testutil_observability.NewTestTracing(t).Manager.GetTracingService(),
			testutil_observability.NewTestMetrics(t), nil, testutil.NewTestLogger(t), nil)
	}

	newMsg := func(requeued, nacked *int) *contracts.QueueMessage {
		return &contracts.QueueMessage{
			RequeueFunc: func() error { (*requeued)++; return nil },
			NackFunc:    func() error { (*nacked)++; return nil },
		}
	}

	t.Run("active process: the message is returned, the loop continues", func(t *testing.T) {
		var requeued, nacked int

		stop := newRetryWorker(t).requeueForRetry(context.Background(), newMsg(&requeued, &nacked), nil, contracts.RetryClassInfraTransient, nil)

		assert.False(t, stop)
		assert.Equal(t, 1, requeued)
		assert.Equal(t, 0, nacked, "Nack spends an attempt: not allowed for a penalty-free return")
	})

	t.Run("process shutdown: the message is returned, the loop ends", func(t *testing.T) {
		var requeued, nacked int

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		stop := newRetryWorker(t).requeueForRetry(ctx, newMsg(&requeued, &nacked), nil, contracts.RetryClassPausedOrShutdown, nil)

		assert.True(t, stop)
		assert.Equal(t, 1, requeued)
		assert.Equal(t, 0, nacked)
	})
}
