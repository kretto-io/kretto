package hub

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	actiondiff "github.com/kretto-io/kretto/internal/actiondiff"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	testutilk8s "github.com/kretto-io/kretto/internal/testutil/k8s"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
	testutilredis "github.com/kretto-io/kretto/internal/testutil/redis"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/limiter"
	redisclient "github.com/kretto-io/kretto/redis"
	"github.com/kretto-io/kretto/system/health"
	"github.com/kretto-io/kretto/system/observability"
	"github.com/kretto-io/kretto/worker"
)

func setupHub(t *testing.T) (*Hub, *worker.Manager, *testutilredis.TestRedis, *testutil.TestConfig, *observability.Manager, contracts.ActionProvider) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())

	config := testutil.NewTestConfig(t)
	config.Setup()
	config.WithQueueType("list")

	testK8s := testutilk8s.NewTestK8s(t)

	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "test-action",
			},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{
					Enabled: true,
					Limit:   5,
				},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "old-action-1",
			},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{
					Enabled: true,
					Limit:   1,
				},
			},
		},
	})

	// Create the action provider
	actionProvider := testutil.NewTestActionProvider(config, testK8s.Client)

	testRedis := testutilredis.NewTestRedis(t, ctx, actionProvider)
	q := testRedis.Client

	limiter := limiter.NewTaskLimiter(0)
	err := limiter.Init(context.Background(), actionProvider)
	require.NoError(t, err)

	obsManager := observability.NewObservabilityManager(testutil.NewTestLogger(t))
	workerManager := worker.NewWorkerManager(ctx, testK8s.Client, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), testutil.NewTestLogger(t))
	health.InitHealthManager()

	hub := NewHub(testutil.NewTestLogger(t), testutil_observability.NewTestMetrics(t))

	t.Cleanup(func() {
		cancel()
		waitWorkersStopped(t, workerManager)
		config.Cleanup()
	})

	return hub, workerManager, testRedis, config, obsManager, actionProvider
}

// waitWorkersStopped blocks until the worker manager finishes its shutdown sequence. The manager
// marks itself unhealthy as the last step of stop(), after its workers have exited; waiting for
// that boundary keeps config.Cleanup and the next test's InitHealthManager free of concurrent
// reads from a worker that is still polling the queue (caught by `go test -race`).
func waitWorkersStopped(t *testing.T, wm *worker.Manager) {
	t.Helper()

	hm := health.GetHealthManager()
	if _, ok := hm.GetStatus(wm.Name()); !ok {
		// The test never started the worker manager: nothing is shutting down.
		return
	}

	require.Eventually(t, func() bool {
		status, ok := hm.GetStatus(wm.Name())
		return ok && status == health.StatusUnhealthy
	}, 5*time.Second, 10*time.Millisecond, "worker manager did not finish shutdown")
}

// TestHub_JobEvents_DecreaseLimiterAndNotify checks the JobEvents channel scenario.
// Per the scenario we add an action to the limiter, increase its value and then, by sending a message through the channel,
// decrease the limiter value.
//
// Route: Add action to limiter -> Increase limiter to 2 -> Run hub -> Send message to hub -> Check limiter = 1
func TestHub_JobEvents_DecreaseLimiterAndNotify(t *testing.T) {
	hub, workerManager, _, _, _, _ := setupHub(t)

	workerManager.AddActionToLimiter("test-action")

	workerManager.AcquireLimiter("test-action", "job-1", 1)
	workerManager.AcquireLimiter("test-action", "job-2", 1)

	ctx, hubCancel := context.WithCancel(context.Background())
	defer hubCancel()

	go hub.Run(ctx)
	hub.SubscribeToJobEvents(workerManager)

	jobEvent := &contracts.JobStatusChange{
		Name:      "job-1",
		JobType:   "test-action",
		NewStatus: kube.JobSucceeded,
	}

	hub.JobEvents <- jobEvent

	time.Sleep(50 * time.Millisecond)

	counter, _ := workerManager.GetCounterLimiter("test-action")
	assert.Equal(t, 1, counter, "the counter must decrease to 1")
}

// TestHub_JobEvents_MultipleEvents checks the JobEvents channel scenario with several messages.
// Per the scenario we add an action to the limiter, increase its value to 3 and then, by sending messages through the channel,
// decrease the limiter value to 0.
//
// Route: Add action to limiter -> Increase limiter to 3 -> Run hub -> Send 3 messages to hub -> Check limiter = 0
func TestHub_JobEvents_MultipleEvents(t *testing.T) {
	hub, workerManager, _, _, _, _ := setupHub(t)

	workerManager.AddActionToLimiter("test-action")

	workerManager.AcquireLimiter("test-action", "job-1", 1)
	workerManager.AcquireLimiter("test-action", "job-2", 1)
	workerManager.AcquireLimiter("test-action", "job-3", 1)

	ctx, hubCancel := context.WithCancel(context.Background())
	defer hubCancel()

	go hub.Run(ctx)
	hub.SubscribeToJobEvents(workerManager)

	for i := 0; i < 3; i++ {
		hub.JobEvents <- &contracts.JobStatusChange{
			Name:      "job-" + strconv.Itoa(i+1),
			JobType:   "test-action",
			NewStatus: kube.JobSucceeded,
		}
	}

	time.Sleep(50 * time.Millisecond)

	counter, _ := workerManager.GetCounterLimiter("test-action")
	assert.Equal(t, 0, counter, "the counter must decrease to 0")
}

// TestHub_ActionEvents_AddedActions checks the ActionEvents channel scenario.
// Per the scenario we simulate adding 2 new actions to the config and then, by sending messages through the channel,
// check that the actions were added to the limiter.
//
// Route: Run hub -> Add action to config -> Send messages to hub -> Check limiter = 0
func TestHub_ActionEvents_AddedActions(t *testing.T) {
	hub, workerManager, _, _, _, _ := setupHub(t)

	ctx, hubCancel := context.WithCancel(context.Background())
	defer hubCancel()

	go hub.Run(ctx)
	hub.SubscribeToActionEvents(workerManager)

	diffResult := &actiondiff.ActionCRDDiff{
		AddedAction: "new-action-1",
	}
	hub.ActionEvents <- diffResult

	diffResult = &actiondiff.ActionCRDDiff{
		AddedAction: "new-action-2",
	}
	hub.ActionEvents <- diffResult

	time.Sleep(50 * time.Millisecond)

	counter, ok := workerManager.GetCounterLimiter("new-action-1")
	assert.True(t, ok)
	assert.Equal(t, 0, counter, "")

	counter, ok = workerManager.GetCounterLimiter("new-action-2")
	assert.True(t, ok)
	assert.Equal(t, 0, counter)
}

// TestHub_ActionEvents_RemovedActions checks the ActionEvents channel scenario.
// Per the scenario we simulate adding 2 new actions to the config, increase 1 of the new actions and then, by
// sending messages through the channel, remove them from the limiter.
//
// Route: Add 2 actions to config -> Increase 1 action -> Run hub -> Send messages to hub -> Check limiter than not found
func TestHub_ActionEvents_RemovedActions(t *testing.T) {
	hub, workerManager, _, _, _, _ := setupHub(t)

	workerManager.AddActionToLimiter("old-action-1")
	workerManager.AddActionToLimiter("old-action-2")
	workerManager.AcquireLimiter("old-action-1", "old-job-1", 1)

	ctx, hubCancel := context.WithCancel(context.Background())
	defer hubCancel()

	go hub.Run(ctx)
	hub.SubscribeToActionEvents(workerManager)

	diffResult := &actiondiff.ActionCRDDiff{
		RemovedAction: "old-action-1",
	}
	hub.ActionEvents <- diffResult

	diffResult = &actiondiff.ActionCRDDiff{
		RemovedAction: "old-action-2",
	}
	hub.ActionEvents <- diffResult

	time.Sleep(50 * time.Millisecond)

	_, ok := workerManager.GetCounterLimiter("old-action-1")
	assert.False(t, ok)

	_, ok = workerManager.GetCounterLimiter("old-action-2")
	assert.False(t, ok)
}

// TestHub_ActionEvents_AddedAndRemovedActions checks the combined ActionEvents channel scenario.
// Per the scenario we simulate adding a new action to the config, then by sending a message we remove the new action
// and add another one. Then we check the limiter.
//
// Route: Add action to config -> Run hub -> Send message to hub -> Check limiter that one action not found and another action = 0
func TestHub_ActionEvents_AddedAndRemovedActions(t *testing.T) {
	hub, workerManager, _, _, _, _ := setupHub(t)

	workerManager.AddActionToLimiter("old-action-1")

	ctx, hubCancel := context.WithCancel(context.Background())
	defer hubCancel()

	go hub.Run(ctx)
	hub.SubscribeToActionEvents(workerManager)

	diffResult := &actiondiff.ActionCRDDiff{
		AddedAction: "new-action",
	}
	hub.ActionEvents <- diffResult

	diffResult = &actiondiff.ActionCRDDiff{
		RemovedAction: "old-action-1",
	}
	hub.ActionEvents <- diffResult

	time.Sleep(50 * time.Millisecond)

	_, ok := workerManager.GetCounterLimiter("old-action-1")
	assert.False(t, ok)

	counter, ok := workerManager.GetCounterLimiter("new-action")
	assert.True(t, ok)
	assert.Equal(t, 0, counter)
}

// TestHub_ActionEvents_NotifyDeadLetterWorker checks the ActionEvents channel scenario.
// Per the scenario we add a message to the DLQ, then by sending a new-action message we notify the DLQ worker
// that the queue needs processing.
//
// Route: Add job to DLQ -> Run workermanager -> Run hub -> Send message to hub -> Check len dlq = 0 and queue = 0
func TestHub_ActionEvents_NotifyDeadLetterWorker(t *testing.T) {
	hub, workerManager, _, config, obsManager, actionProvider := setupHub(t)

	ctx, hubCancel := context.WithCancel(context.Background())
	defer hubCancel()

	logMgr := testutil.NewTestLogManager(t)

	q, err := redisclient.NewRedisClient(ctx, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), logMgr)
	require.NoError(t, err)

	dlqTask := contracts.JobTask{
		ID:      "dlq-1",
		Type:    "test-action-new",
		UserID:  "user3",
		Payload: json.RawMessage(`{"command":"echo dlq-1"}`),
	}
	dlqTaskStr, _ := json.Marshal(dlqTask)

	q.Init(actionProvider)

	_, err = q.EnqueueToDeadLetter(ctx, string(dlqTaskStr), contracts.ErrUndefinedTypeTask)
	require.NoError(t, err)

	initCh := make(chan bool)
	go workerManager.Run(actionProvider, logMgr, initCh)
	<-initCh

	go hub.Run(ctx)
	hub.SubscribeToActionEvents(workerManager)

	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "test-action-new",
			},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{
					Enabled: true,
					Limit:   1,
				},
				Spec: &v1alpha1.SpecConfig{
					Container: &v1alpha1.Container{
						Image: "alpine:latest",
					},
					ActiveDeadlineSeconds: 300,
				},
				Cron: &v1alpha1.CronConfig{
					Schedule: "",
				},
			},
		},
	})

	diffResult := &actiondiff.ActionCRDDiff{
		AddedAction: "test-action-new",
	}
	hub.ActionEvents <- diffResult

	time.Sleep(50 * time.Millisecond)

	queueLen, _ := q.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
	assert.Equal(t, queueLen, int64(0), "the DLQ must be empty")

	queueLen, _ = q.GetQueueLength(ctx, redisclient.QueueJobs, "")
	assert.Equal(t, queueLen, int64(0), "the main queue must be empty")
}

// TestHub_StopAndGoEvents_Pause checks the StopAndGoEvent channel scenario.
// Per the scenario we send a pause message to the channel, check the worker statuses and then cancel the pauses
// and check the worker statuses afterwards.
//
// Route: Run workermanager -> Run hub -> Send messages to hub -> Check statuses of workers = Paused ->
// -> Send messages to hub -> Check statuses of workers = Healthy
func TestHub_StopAndGoEvents_Pause(t *testing.T) {
	hub, workerManager, _, testConfig, _, actionProvider := setupHub(t)

	testConfig.WithLongPolling(1 * time.Second)

	ctx, hubCancel := context.WithCancel(context.Background())
	defer hubCancel()

	initCh := make(chan bool)
	go workerManager.Run(actionProvider, testutil.NewTestLogManager(t), initCh)
	<-initCh

	go hub.Run(ctx)
	hub.SubscribeToStopGoEvents(workerManager)

	hub.StopAndGoEvent <- true
	// Wait until the long-polling of the worker passes.
	// go-redis does not support a long-polling threshold below 1 second.
	time.Sleep(1500 * time.Millisecond)

	status, ok := health.GetHealthManager().GetStatus(worker.WorkerComponentName)
	assert.True(t, ok)
	assert.Equal(t, health.StatusPaused, status, "")

	status, ok = health.GetHealthManager().GetStatus(worker.WorkerDelayedComponentName)
	assert.True(t, ok)
	assert.Equal(t, health.StatusPaused, status, "")

	status, ok = health.GetHealthManager().GetStatus(worker.WorkerDeadLetterComponentName)
	assert.True(t, ok)
	assert.Equal(t, health.StatusPaused, status, "")

	hub.StopAndGoEvent <- false
	time.Sleep(50 * time.Millisecond)

	status, ok = health.GetHealthManager().GetStatus(worker.WorkerComponentName)
	assert.True(t, ok)
	assert.Equal(t, health.StatusHealthy, status, "")

	status, ok = health.GetHealthManager().GetStatus(worker.WorkerDelayedComponentName)
	assert.True(t, ok)
	assert.Equal(t, health.StatusHealthy, status, "")

	status, ok = health.GetHealthManager().GetStatus(worker.WorkerDeadLetterComponentName)
	assert.True(t, ok)
	assert.Equal(t, health.StatusHealthy, status, "")
}
