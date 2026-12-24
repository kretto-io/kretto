package worker

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/actiondiff"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	testutilk8s "github.com/kretto-io/kretto/internal/testutil/k8s"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
	testutilredis "github.com/kretto-io/kretto/internal/testutil/redis"
	k8s "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/limiter"
	redisclient "github.com/kretto-io/kretto/redis"
	"github.com/kretto-io/kretto/system"
	"github.com/kretto-io/kretto/system/health"
	"github.com/kretto-io/kretto/system/observability"
)

func setupTest(t *testing.T, queueType string) (*Manager, *testutilredis.TestRedis, *fake.Clientset, *limiter.Limiter, *testutil.TestConfig, *observability.Manager, contracts.ActionProvider) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())

	config := testutil.NewTestConfig(t)
	config.Setup()
	config.WithQueueType(queueType)

	testK8s := testutilk8s.NewTestK8s(t)
	actionProvider := testutil.NewTestActionProvider(config, testK8s.Client)
	testRedis := testutilredis.NewTestRedis(t, ctx, actionProvider)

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

	limiter := limiter.NewTaskLimiter(0)
	obsManager := observability.NewObservabilityManager(testutil.NewTestLogger(t))
	manager := NewWorkerManager(ctx, testK8s.Client, testRedis.Client, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), testutil.NewTestLogger(t))
	health.InitHealthManager()

	t.Cleanup(func() {
		cancel()

		// Wait for all goroutines (workers) to finish before stopping Redis
		// with a timeout so the test never hangs
		done := make(chan struct{})
		go func() {
			system.GetWaitGroup().Wait()
			close(done)
		}()

		select {
		case <-done:
			// All goroutines finished cleanly

		case <-time.After(5 * time.Second):
			t.Log("WARNING: timeout waiting for goroutines to finish after context cancellation")
		}

		waitManagerStopped(t, manager)
		config.Cleanup()
	})

	return manager, testRedis, testK8s.Client, limiter, config, obsManager, actionProvider
}

// waitManagerStopped blocks until the worker manager finishes its shutdown sequence. The manager
// marks itself unhealthy as the last step of stop(), after its workers have exited; waiting for
// that boundary keeps config.Cleanup and the next test's InitHealthManager free of concurrent
// reads from a stopping manager (caught by `go test -race`).
func waitManagerStopped(t *testing.T, manager *Manager) {
	t.Helper()

	hm := health.GetHealthManager()
	if _, ok := hm.GetStatus(manager.Name()); !ok {
		// The test never started the manager: nothing is shutting down.
		return
	}

	require.Eventually(t, func() bool {
		status, ok := hm.GetStatus(manager.Name())
		return ok && status == health.StatusUnhealthy
	}, 5*time.Second, 10*time.Millisecond, "worker manager did not finish shutdown")
}

// queueLengthReader is the minimal queue interface needed by the wait helpers in tests
type queueLengthReader interface {
	GetQueueLength(ctx context.Context, queueType, action string) (int64, error)
}

// requireQueueLen requires the queue length to reach want and to stay there for several
// consecutive polls. A single sample is not enough: a message moves between queues
// non-atomically (taken from the DLQ → put into the main queue), so "empty" can be caught in an
// intermediate moment while the next queue still holds the message.
func requireQueueLen(t *testing.T, q queueLengthReader, ctx context.Context, queueType, action string, want int64) {
	t.Helper()

	const (
		stablePolls = 3
		pollPeriod  = 50 * time.Millisecond
	)

	matches := 0

	require.Eventually(t, func() bool {
		length, err := q.GetQueueLength(ctx, queueType, action)
		if err != nil {
			return false
		}

		if length == want {
			matches++
		} else {
			matches = 0
		}

		return matches >= stablePolls
	}, 10*time.Second, pollPeriod,
		"queue %s (action=%q) must settle at %d", queueType, action, want)
}

// renderableAction is an Action with a filled template (container + init + sidecar) and extractFields:
// the basis for checking which changes must wake the DLQ worker and which must not
func renderableAction() *v1alpha1.Action {
	return &v1alpha1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "test-action"},
		Spec: v1alpha1.ActionSpec{
			Params: &v1alpha1.ParamsConfig{
				Enabled:       true,
				Limit:         1,
				ExtractFields: []v1alpha1.ExtractConfig{{Targets: []string{"env"}, FieldPaths: []string{"payload.id"}, Name: "TASK_ID"}},
			},
			Cron: &v1alpha1.CronConfig{Schedule: ""},
			Spec: &v1alpha1.SpecConfig{
				Container:      &v1alpha1.Container{Name: "main", Image: "image:1"},
				InitContainers: []v1alpha1.Container{{Name: "init", Image: "init:1"}},
				Sidecars:       []v1alpha1.Container{{Name: "side", Image: "side:1"}},
				NodeSelector:   map[string]string{},
			},
		},
	}
}

// TestWorkerManager_HandleActionEvent_WakesDLQOnRenderingChange checks the narrow trigger: the DLQ
// is woken only if something changed that the Job is rendered from and that affects task validity
// (the container/initContainers/sidecars template and extractFields). Otherwise every DLQ pass would
// be triggered by a limit, schedule or nodeSelector edit, although task validity does not depend on them.
//
// Route: CompareActions(old, new) -> HandleActionEvent -> a signal to the DLQ worker only for render fields
func TestWorkerManager_HandleActionEvent_WakesDLQOnRenderingChange(t *testing.T) {
	tests := []struct {
		name   string
		change func(action *v1alpha1.Action)
		want   bool
	}{
		{
			name:   "container image",
			change: func(action *v1alpha1.Action) { action.Spec.Spec.Container.Image = "image:2" },
			want:   true,
		},
		{
			name:   "container env",
			change: func(action *v1alpha1.Action) { action.Spec.Spec.Container.Args = []string{"--new"} },
			want:   true,
		},
		{
			name:   "init container",
			change: func(action *v1alpha1.Action) { action.Spec.Spec.InitContainers[0].Image = "init:2" },
			want:   true,
		},
		{
			name:   "sidecar",
			change: func(action *v1alpha1.Action) { action.Spec.Spec.Sidecars[0].Image = "side:2" },
			want:   true,
		},
		{
			name: "extractFields",
			change: func(action *v1alpha1.Action) {
				action.Spec.Params.ExtractFields = []v1alpha1.ExtractConfig{{Targets: []string{"env"}, FieldPaths: []string{"meta.id"}, Name: "TASK_ID"}}
			},
			want: true,
		},
		{
			name:   "limit only",
			change: func(action *v1alpha1.Action) { action.Spec.Params.Limit = 42 },
			want:   false,
		},
		{
			name:   "node selector",
			change: func(action *v1alpha1.Action) { action.Spec.Spec.NodeSelector = map[string]string{"pool": "batch"} },
			want:   false,
		},
		{
			name:   "cron schedule",
			change: func(action *v1alpha1.Action) { action.Spec.Cron.Schedule = "*/5 * * * *" },
			want:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manager, _, _, _, _, _, _ := setupTest(t, "list")

			oldAction := renderableAction()
			newAction := renderableAction()
			tt.change(newAction)

			manager.HandleActionEvent(actiondiff.CompareActions(oldAction, newAction))

			select {
			case <-manager.deadLetterBatchShotSignalCh:
				assert.True(t, tt.want, "DLQ woken by a change that does not affect task validity")
			default:
				assert.False(t, tt.want, "a template/extractFields change must wake the DLQ")
			}
		})
	}
}

// TestWorkerManager_HandleJobEvent_LimiterAccounting checks how the limiter increment is split
// by launch source:
//   - add from api/redis/manual (the slot is already reserved by the worker) does not increment;
//   - add from schedule does increment;
//   - terminal decrements.
func TestWorkerManager_HandleJobEvent_LimiterAccounting(t *testing.T) {
	manager, _, _, limiter, _, _, actionProvider := setupTest(t, "list")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := limiter.Init(ctx, actionProvider)
	require.NoError(t, err)

	counter, ok := limiter.GetActionCounter("test-action")
	require.True(t, ok)
	require.Equal(t, 0, counter)

	// 1. add api -> does not increment (the slot is already reserved by the worker)
	manager.HandleJobEvent(&contracts.JobStatusChange{
		JobType:   "test-action",
		EventType: "add",
		Trigger:   contracts.TriggerAPI,
		NewStatus: k8s.JobCreated,
	})
	counter, _ = limiter.GetActionCounter("test-action")
	assert.Equal(t, 0, counter, "add from api must not increment the limiter")

	// 1a. add redis -> does not increment (the slot is already reserved by the worker)
	manager.HandleJobEvent(&contracts.JobStatusChange{
		JobType:   "test-action",
		EventType: "add",
		Trigger:   contracts.TriggerRedis,
		NewStatus: k8s.JobCreated,
	})
	counter, _ = limiter.GetActionCounter("test-action")
	assert.Equal(t, 0, counter, "add from redis must not increment the limiter")

	// 2. add schedule -> +1
	manager.HandleJobEvent(&contracts.JobStatusChange{
		JobType:   "test-action",
		EventType: "add",
		Trigger:   contracts.TriggerSchedule,
		NewStatus: k8s.JobCreated,
	})
	counter, _ = limiter.GetActionCounter("test-action")
	assert.Equal(t, 1, counter, "add from schedule must increment the limiter")

	// 3. add manual -> does not increment (the slot is already reserved by the worker)
	manager.HandleJobEvent(&contracts.JobStatusChange{
		JobType:   "test-action",
		EventType: "add",
		Trigger:   contracts.TriggerManual,
		NewStatus: k8s.JobCreated,
	})
	counter, _ = limiter.GetActionCounter("test-action")
	assert.Equal(t, 1, counter, "add from manual must not increment the limiter")

	// 4. terminal -> -1
	manager.HandleJobEvent(&contracts.JobStatusChange{
		JobType:   "test-action",
		EventType: "update",
		Trigger:   contracts.TriggerSchedule,
		NewStatus: k8s.JobSucceeded,
	})
	counter, _ = limiter.GetActionCounter("test-action")
	assert.Equal(t, 0, counter, "terminal must decrement the limiter")
}

// TestWorkerManager_HandleJobEvent_RecoveryReacquiresLimiter checks that after
// a terminal status (FailedCreate) recovery to a non-terminal one (Running)
// re-takes the limiter slot.
//
// Route: add schedule (+1) -> FailedCreate (-1) -> FailedCreate -> Running (+1)
func TestWorkerManager_HandleJobEvent_RecoveryReacquiresLimiter(t *testing.T) {
	manager, _, _, limiter, _, _, actionProvider := setupTest(t, "list")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := limiter.Init(ctx, actionProvider)
	require.NoError(t, err)

	counter, ok := limiter.GetActionCounter("test-action")
	require.True(t, ok)
	require.Equal(t, 0, counter)

	// 1. add schedule -> +1
	manager.HandleJobEvent(&contracts.JobStatusChange{
		JobType:   "test-action",
		EventType: "add",
		Trigger:   contracts.TriggerSchedule,
		NewStatus: k8s.JobCreated,
	})
	counter, _ = limiter.GetActionCounter("test-action")
	assert.Equal(t, 1, counter)

	// 2. FailedCreate (terminal) -> -1
	manager.HandleJobEvent(&contracts.JobStatusChange{
		JobType:   "test-action",
		EventType: "update",
		Trigger:   contracts.TriggerSchedule,
		OldStatus: k8s.JobCreated,
		NewStatus: k8s.JobFailedCreate,
	})
	counter, _ = limiter.GetActionCounter("test-action")
	assert.Equal(t, 0, counter, "the terminal FailedCreate must free the slot")

	// 3. Recovery FailedCreate -> Running -> +1 (re-acquire)
	manager.HandleJobEvent(&contracts.JobStatusChange{
		JobType:   "test-action",
		EventType: "update",
		Trigger:   contracts.TriggerSchedule,
		OldStatus: k8s.JobFailedCreate,
		NewStatus: k8s.JobRunning,
	})
	counter, _ = limiter.GetActionCounter("test-action")
	assert.Equal(t, 1, counter, "recovery FailedCreate -> Running must re-take the slot")
}

// TestWorkerManager_HandleJobEvent_NoReacquireForNonTerminalTransition checks that
// an ordinary non-terminal transition (Running -> Running) does not increment the limiter.
func TestWorkerManager_HandleJobEvent_NoReacquireForNonTerminalTransition(t *testing.T) {
	manager, _, _, limiter, _, _, actionProvider := setupTest(t, "list")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := limiter.Init(ctx, actionProvider)
	require.NoError(t, err)

	// add schedule -> +1
	manager.HandleJobEvent(&contracts.JobStatusChange{
		JobType:   "test-action",
		EventType: "add",
		Trigger:   contracts.TriggerSchedule,
		NewStatus: k8s.JobCreated,
	})
	counter, _ := limiter.GetActionCounter("test-action")
	assert.Equal(t, 1, counter)

	// Created -> Running: both non-terminal — re-acquire must not fire
	manager.HandleJobEvent(&contracts.JobStatusChange{
		JobType:   "test-action",
		EventType: "update",
		Trigger:   contracts.TriggerSchedule,
		OldStatus: k8s.JobCreated,
		NewStatus: k8s.JobRunning,
	})
	counter, _ = limiter.GetActionCounter("test-action")
	assert.Equal(t, 1, counter, "a non-terminal transition must not change the limiter")
}

// TestWorkerManager_FullFlow checks how the workers handle configured and unconfigured actions
// from different queues. Per the scenario jobs are created beforehand in different queues. After init the configured
// actions must be handled and unconfigured ones must stay in place.
//
// Route: Add action to conf -> Init limiter -> Prepare jobs to queue: dlq = 3, delay = 3, queue = 1 -> Run worker manager (init inside) ->
// -> Check len delay = 1 (for one non-configurable action), dlq = 1 and queue = 0 -> Check count jobs = 5 in k8s -> Check two limiters: 4 and 1
func TestWorkerManager_FullFlow(t *testing.T) {

	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			manager, testRedis, fakeK8s, limiter, config, _, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			config.AddAction(v1alpha1.Action{
				ObjectMeta: metav1.ObjectMeta{
					Name: "another-action",
				},
				Spec: v1alpha1.ActionSpec{
					Params: &v1alpha1.ParamsConfig{
						Enabled: true,
						Limit:   2,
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
			})

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			err := limiter.Init(ctx, actionProvider)
			require.NoError(t, err)

			expectedJobNames := make(map[string]bool)

			// 1. Add DLQ tasks (2 must be moved on init, 1 must stay)
			action := "test-action"
			for i := 0; i <= 2; i++ {
				if i == 2 {
					action = "test-action-fake"
				}

				str := strconv.Itoa(i)
				dlqTask := contracts.JobTask{
					ID:      "dlq-" + str,
					Type:    action,
					UserID:  "user3",
					Payload: json.RawMessage(`{"command":"echo dlq-` + str + `"}`),
				}
				dlqTaskStr, err := json.Marshal(dlqTask)
				require.NoError(t, err)

				_, err = q.EnqueueToDeadLetter(ctx, string(dlqTaskStr), contracts.ErrUndefinedTypeTask)
				require.NoError(t, err)

				if i < 2 {
					expectedJobNames[dlqTask.ID] = false
				}
			}

			// 2. Add delayed tasks (2 items from queue #1 must be moved on init, 1 item from queue #2 must stay)
			action = "test-action"
			for i := 0; i <= 2; i++ {
				if i == 2 {
					action = "test-action-fake"
				}

				str := strconv.Itoa(i)
				delayedTask := contracts.JobTask{
					ID:      "delayed-" + str,
					Type:    action,
					UserID:  "user1",
					Payload: json.RawMessage(`{"command":"echo delayed-` + str + `"}`),
				}
				taskJSON, err := json.Marshal(delayedTask)
				require.NoError(t, err)

				err = q.Enqueue(ctx, redisclient.DelayJobs, delayedTask.Type, taskJSON)
				require.NoError(t, err)

				if i < 2 {
					expectedJobNames[delayedTask.ID] = false
				}
			}

			// 3. Add a task to the main queue. It is processed immediately on init
			activeTask := contracts.JobTask{
				ID:      "active",
				Type:    "another-action",
				UserID:  "user2",
				Payload: json.RawMessage(`{"command":"echo active"}`),
			}
			expectedJobNames[activeTask.ID] = false
			taskJSON, err := json.Marshal(activeTask)
			require.NoError(t, err)

			err = q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON)
			require.NoError(t, err)

			// Start the manager
			initCompleteCh := make(chan bool)
			go manager.Run(actionProvider, testutil.NewTestLogManager(t), initCompleteCh)

			// Wait for init to finish
			select {
			case <-initCompleteCh:
				//t.Log("Initialization complete")

			case <-time.After(3 * time.Second):
				t.Fatal("Timeout waiting for initialization")
			}
			close(initCompleteCh)

			// Wait for the workers to drain the main queue and create the Jobs.
			// A fixed sleep is unreliable: in a full run (`go test ./...`) the package runs under load.
			require.Eventually(t, func() bool {
				queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
				if err != nil {
					return false
				}

				jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
				if err != nil {
					return false
				}

				return queueLen == 0 && len(jobs.Items) == 5
			}, 10*time.Second, 50*time.Millisecond, "the workers did not drain the main queue in time")

			// Check queue state. Emptiness is checked steadily (requireQueueLen):
			// a single sample may land while a message is moving between queues
			requireQueueLen(t, q, ctx, redisclient.QueueJobs, "", 0)
			requireQueueLen(t, q, ctx, redisclient.DelayJobs, "test-action", 0)

			queueLen, err := q.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(1), queueLen, "The DLQ queue must contain 1 message")

			queueLen, err = q.GetQueueLength(ctx, redisclient.DelayJobs, "test-action-fake")
			require.NoError(t, err)
			assert.Equal(t, int64(1), queueLen, "The Delay queue for test-action-fake must contain 1 message")

			// Check the created Jobs in k8s
			jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)

			// 5 jobs must be created
			assert.Equal(t, 5, len(jobs.Items), "5 jobs must be created in k8s")

			actions, err := actionProvider.GetAllActions(ctx, contracts.ActionListFilter{})
			require.NoError(t, err)

			images := make(map[string]string)
			for _, action := range actions.Items {
				images[action.Name] = action.Spec.Spec.Container.Image
			}

			// Check that all expected jobs exist
			for _, job := range jobs.Items {
				assert.Equal(t, conf.Config.Kubernetes.Namespace, job.Namespace, "Namespace must match the one configured")

				// Job name = task id: we check the schema invariant
				assert.Equal(t, job.Labels["job_id"], job.Name, "Job name must match the task id")
				assert.NotEmpty(t, job.Labels["job_type"], "The Job must carry the job_type label")

				// Record the found names
				if _, exists := expectedJobNames[job.Name]; exists {
					expectedJobNames[job.Name] = true
				}

				// Check that the job has the right image: the action is taken from the `job_type` label,
				// not from the name (the Job name = task id and does not contain the action name)
				if len(job.Spec.Template.Spec.Containers) > 0 {
					jobAction := job.Labels["job_type"]
					require.Contains(t, images, jobAction, "The Job must have a known action")
					assert.Equal(t, images[jobAction], job.Spec.Template.Spec.Containers[0].Image,
						"Image must match the one configured")
				}
			}

			// Check that all expected jobs were created
			for jobName, found := range expectedJobNames {
				assert.True(t, found, "Job %s was not created", jobName)
			}

			// Check the number of limiter counters
			counters := manager.GetAllCountersLimiter()
			assert.Equal(t, 2, len(counters), "The number of limiter counters must equal the number of actions")

			// test-action must have 4 tasks
			testActionCount, ok := manager.GetCounterLimiter("test-action")
			assert.True(t, ok)
			assert.Equal(t, 4, testActionCount, "The test-action counter must have 4 tasks")

			// another-action must have 1 task
			anotherActionCount, ok := manager.GetCounterLimiter("another-action")
			assert.True(t, ok)
			assert.Equal(t, 1, anotherActionCount, "The another-action counter must have 1 task")
		})
	}
}

// TestWorkerManager_FlowWithLimit checks how the main worker handles an action with a configured limit.
// Per the scenario the action limit = 1 and 3 jobs are created beforehand. After init only 1 job must be created in k8s.
// The remaining jobs must move to the delayed queue
//
// Route: Add action to conf with limit 1 -> Init limiter -> Prepare jobs to queue -> Run worker manager (init inside) ->
// -> Check len delay = 2, dlq = 0 and queue = 0 -> Check count jobs = 1 in k8s -> Check limiter = 1
func TestWorkerManager_FlowWithLimit(t *testing.T) {

	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			manager, testRedis, fakeK8s, limiter, config, _, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			config.AddAction(v1alpha1.Action{
				ObjectMeta: metav1.ObjectMeta{
					Name: "limit-action",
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
			})

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			err := limiter.Init(ctx, actionProvider)
			require.NoError(t, err)

			expectedJobNames := make(map[string]bool)

			// Add 3 tasks to the main queue. They are processed immediately on init.
			// 1 task must be created, 2 move to delayed
			for i := 0; i <= 2; i++ {
				str := strconv.Itoa(i)
				activeTask := contracts.JobTask{
					ID:      "active-" + str,
					Type:    "limit-action",
					UserID:  "user2",
					Payload: json.RawMessage(`{"command":"echo active-` + str + `"}`),
				}
				taskJSON, err := json.Marshal(activeTask)
				require.NoError(t, err)

				err = q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON)
				require.NoError(t, err)

				expectedJobNames[activeTask.ID] = false
			}

			// Start the manager
			initCompleteCh := make(chan bool)
			go manager.Run(actionProvider, testutil.NewTestLogManager(t), initCompleteCh)

			// Wait for init to finish
			select {
			case <-initCompleteCh:
				//t.Log("Initialization complete")

			case <-time.After(3 * time.Second):
				t.Fatal("Timeout waiting for initialization")
			}
			close(initCompleteCh)

			// Wait for the workers to drain the main queue and move the excess tasks to delayed
			// (a fixed sleep is unreliable in a full run — see TestWorkerManager_FullFlow)
			require.Eventually(t, func() bool {
				queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
				if err != nil {
					return false
				}

				delayedLen, err := q.GetQueueLength(ctx, redisclient.DelayJobs, "limit-action")
				if err != nil {
					return false
				}

				jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
				if err != nil {
					return false
				}

				return queueLen == 0 && delayedLen == 2 && len(jobs.Items) == 1
			}, 10*time.Second, 50*time.Millisecond, "the workers did not drain the queue in time")

			// Check queue state (emptiness is checked steadily, see requireQueueLen)
			requireQueueLen(t, q, ctx, redisclient.QueueJobs, "", 0)
			requireQueueLen(t, q, ctx, redisclient.DeadLetterJobs, "", 0)

			queueLen, err := q.GetQueueLength(ctx, redisclient.DelayJobs, "limit-action")
			require.NoError(t, err)
			assert.Equal(t, int64(2), queueLen, "The Delay queue for limit-action must contain 2 messages")

			// Check the created Jobs in k8s
			jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)

			// 1 job must be created
			assert.Equal(t, 1, len(jobs.Items), "1 job must be created in k8s")

			actions, err := actionProvider.GetAllActions(ctx, contracts.ActionListFilter{})
			require.NoError(t, err)

			images := make(map[string]string)
			for _, action := range actions.Items {
				images[action.Name] = action.Spec.Spec.Container.Image
			}

			// Check that all expected jobs exist
			for _, job := range jobs.Items {
				assert.Equal(t, conf.Config.Kubernetes.Namespace, job.Namespace, "Namespace must match the one configured")

				// Job name = task id: we check the schema invariant
				assert.Equal(t, job.Labels["job_id"], job.Name, "Job name must match the task id")
				assert.NotEmpty(t, job.Labels["job_type"], "The Job must carry the job_type label")

				// Record the found names
				if _, exists := expectedJobNames[job.Name]; exists {
					expectedJobNames[job.Name] = true
				}

				// Check that the job has the right image: the action is taken from the `job_type` label
				if len(job.Spec.Template.Spec.Containers) > 0 {
					jobAction := job.Labels["job_type"]
					require.Contains(t, images, jobAction, "The Job must have a known action")
					assert.Equal(t, images[jobAction], job.Spec.Template.Spec.Containers[0].Image,
						"Image must match the one configured")
				}
			}

			// Check the number of limiter counters
			counters := manager.GetAllCountersLimiter()
			assert.Equal(t, 2, len(counters), "The number of limiter counters must equal the number of actions")

			// limit-action must have 1 task
			limitActionCount, ok := manager.GetCounterLimiter("limit-action")
			assert.True(t, ok)
			assert.Equal(t, 1, limitActionCount, "The limit-action counter must have 1 task")
		})
	}
}

// TestWorkerManager_FlowWithEnabled checks how the workers handle enabled and disabled actions.
// Scenario: 1 action enabled, 2 disabled. Beforehand 2 jobs for the enabled action and 1 for the disabled action-1 are added to the main queue.
// In the delay queue: 1 job for the disabled action-2. After init the job for the disabled action-1 must be moved to the dlq.
// Then we enable action-1 and the job from the dlq must be handled. Then we enable action-2 and the job from delayed must be handled.
//
// Route: Add 2 actions to conf with enabled false -> Init limiter -> Prepare jobs to queues -> Run worker manager (init inside) ->
// -> Check len queue = 0, delay = 1 and dlq = 1 -> Enable action-1 -> Check len queue = 0 and dlq = 0 -> Enable action-2 ->
// -> Check len queue = 0 and delay = 0 -> Check count jobs = 4 in k8s -> Check limiter for 3 actions
func TestWorkerManager_FlowWithEnabled(t *testing.T) {

	var testQueueTypes = []string{"list", "stream"}
	for _, queueType := range testQueueTypes {
		t.Run(queueType, func(t *testing.T) {
			manager, testRedis, fakeK8s, limiter, config, _, actionProvider := setupTest(t, queueType)
			q := testRedis.Client

			config.AddAction(v1alpha1.Action{
				ObjectMeta: metav1.ObjectMeta{
					Name: "enabled-action-1",
				},
				Spec: v1alpha1.ActionSpec{
					Params: &v1alpha1.ParamsConfig{
						Enabled: false,
						Limit:   3,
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
			})

			config.AddAction(v1alpha1.Action{
				ObjectMeta: metav1.ObjectMeta{
					Name: "enabled-action-2",
				},
				Spec: v1alpha1.ActionSpec{
					Params: &v1alpha1.ParamsConfig{
						Enabled: false,
						Limit:   3,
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
			})

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			err := limiter.Init(ctx, actionProvider)
			require.NoError(t, err)

			expectedJobNames := make(map[string]bool)

			// 1. Add tasks to the queues.
			// Add 3 tasks to the main queue. They are processed immediately on init.
			// 2 tasks must be created, 1 moves to the dlq
			action := "test-action"
			for i := 0; i <= 2; i++ {
				if i == 2 {
					action = "enabled-action-1"
				}

				str := strconv.Itoa(i)
				activeTask := contracts.JobTask{
					ID:      "active-" + str,
					Type:    action,
					UserID:  "user2",
					Payload: json.RawMessage(`{"command":"echo active-` + str + `"}`),
				}
				taskJSON, err := json.Marshal(activeTask)
				require.NoError(t, err)

				err = q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON)
				require.NoError(t, err)

				expectedJobNames[activeTask.ID] = false
			}

			// Add 1 task to the delayed queue
			delayedTask := contracts.JobTask{
				ID:      "delayed-1",
				Type:    "enabled-action-2",
				UserID:  "user2",
				Payload: json.RawMessage(`{"command":"echo active-1"}`),
			}
			expectedJobNames[delayedTask.ID] = false
			taskJSON, err := json.Marshal(delayedTask)
			require.NoError(t, err)

			err = q.Enqueue(ctx, redisclient.DelayJobs, delayedTask.Type, taskJSON)
			require.NoError(t, err)

			// Start the manager
			initCompleteCh := make(chan bool)
			go manager.Run(actionProvider, testutil.NewTestLogManager(t), initCompleteCh)

			// Wait for init to finish
			select {
			case <-initCompleteCh:
				//t.Log("Initialization complete")

			case <-time.After(3 * time.Second):
				t.Fatal("Timeout waiting for initialization")
			}
			close(initCompleteCh)

			// Wait for the main queue to drain (see requireQueueLen)
			requireQueueLen(t, q, ctx, redisclient.QueueJobs, "", 0)

			queueLen, err := q.GetQueueLength(ctx, redisclient.DelayJobs, "enabled-action-2")
			require.NoError(t, err)
			assert.Equal(t, int64(1), queueLen, "The Delay queue for enabled-action-2 must contain 1 message")

			queueLen, err = q.GetQueueLength(ctx, redisclient.DeadLetterJobs, "")
			require.NoError(t, err)
			assert.Equal(t, int64(1), queueLen, "The DLQ queue must contain 1 message")

			// 2. Enable the disabled action and notify the DLQ worker
			config.WithEnabled("enabled-action-1", true)
			limiter.AddAction("enabled-action-1")

			manager.deadLetterWorker.batchShotCh <- struct{}{}

			// Wait for the DLQ worker to handle the message. The move is not atomic (taken from DLQ →
			// put into the main queue), so "both empty" can be true in an intermediate
			// moment: we require every queue to drain steadily
			requireQueueLen(t, q, ctx, redisclient.DeadLetterJobs, "", 0)
			requireQueueLen(t, q, ctx, redisclient.QueueJobs, "", 0)

			// 3. Enable the next disabled action and notify the Delay worker
			config.WithEnabled("enabled-action-2", true)
			limiter.AddAction("enabled-action-2")

			manager.delayedWorker.batchShotCh <- "enabled-action-2"

			// Wait for the delayed worker to handle the delayed task and create a Job
			require.Eventually(t, func() bool {
				queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
				if err != nil {
					return false
				}

				delayedLen, err := q.GetQueueLength(ctx, redisclient.DelayJobs, "enabled-action-2")
				if err != nil {
					return false
				}

				jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
				if err != nil {
					return false
				}

				return queueLen == 0 && delayedLen == 0 && len(jobs.Items) == 4
			}, 10*time.Second, 50*time.Millisecond, "the delayed worker did not handle the task in time")

			// Check queue state — steadily, see requireQueueLen
			requireQueueLen(t, q, ctx, redisclient.QueueJobs, "", 0)
			requireQueueLen(t, q, ctx, redisclient.DelayJobs, "enabled-action-2", 0)

			// Check the created Jobs in k8s
			jobs, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)

			// 4 jobs must be created
			assert.Equal(t, 4, len(jobs.Items), "4 jobs must be created in k8s")

			actions, err := actionProvider.GetAllActions(ctx, contracts.ActionListFilter{})
			require.NoError(t, err)

			// Check that all expected jobs exist
			for _, job := range jobs.Items {
				assert.Equal(t, conf.Config.Kubernetes.Namespace, job.Namespace, "Namespace must match the one configured")

				// Job name = task id: we check the schema invariant
				assert.Equal(t, job.Labels["job_id"], job.Name, "Job name must match the task id")
				assert.NotEmpty(t, job.Labels["job_type"], "The Job must carry the job_type label")

				// Record the found names
				if _, exists := expectedJobNames[job.Name]; exists {
					expectedJobNames[job.Name] = true
				}

				// Check that the job has the right image: the action is taken from the `job_type` label
				if len(job.Spec.Template.Spec.Containers) > 0 {
					jobAction := job.Labels["job_type"]

					var actionImage string
					for _, action := range actions.Items {
						if action.Spec.Spec != nil && action.Name == jobAction {
							actionImage = action.Spec.Spec.Container.Image
						}
					}

					require.NotEmpty(t, actionImage, "The Job must have a known action")
					assert.Equal(t, actionImage, job.Spec.Template.Spec.Containers[0].Image,
						"Image must match the one configured")
				}
			}

			// Check the number of limiter counters
			counters := manager.GetAllCountersLimiter()
			assert.Equal(t, 3, len(counters), "The number of limiter counters must equal the number of actions")

			// test-action must have 2 tasks
			testActionCount, ok := manager.GetCounterLimiter("test-action")
			assert.True(t, ok)
			assert.Equal(t, 2, testActionCount, "The test-action counter must have 2 tasks")

			// enabled-action-1 must have 1 task
			enabledActionCount, ok := manager.GetCounterLimiter("enabled-action-1")
			assert.True(t, ok)
			assert.Equal(t, 1, enabledActionCount, "The enabled-action-1 counter must have 1 task")

			// enabled-action-2 must have 1 task
			enabledActionCount, ok = manager.GetCounterLimiter("enabled-action-2")
			assert.True(t, ok)
			assert.Equal(t, 1, enabledActionCount, "The enabled-action-2 counter must have 1 task")
		})
	}
}

// TestWorkerManager_HandleJobEvent_TerminalToTerminalKeepsSlot checks that the transition
// terminal → terminal does not free the limiter slot a second time: otherwise one Job decrements
// the counter twice, and the limiter lets through more tasks than limit allows.
//
// FailedCreate → FailedInfra is the standard infra-failure path (the watchdog finalises FailedCreate),
// Succeeded → Deleted and Failed → FailedDeadline are ordinary completions.
func TestWorkerManager_HandleJobEvent_TerminalToTerminalKeepsSlot(t *testing.T) {
	tests := []struct {
		name string
		old  contracts.JobStatus
		new  contracts.JobStatus
		// The `Failed` event carries the retry budget and the number of failed pods (set by the status engine):
		// finality follows the k8s rule `failed > backoffLimit`, so 0/0 is not terminal.
		failedCount  int32
		backoffLimit int32
	}{
		{name: "failed create to failed infra", old: k8s.JobFailedCreate, new: k8s.JobFailedInfra},
		{name: "succeeded to deleted", old: k8s.JobSucceeded, new: k8s.JobDeleted},
		{name: "failed to failed deadline", old: k8s.JobFailed, new: k8s.JobFailedDeadline, failedCount: 3, backoffLimit: 2},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			manager, _, _, limiter, _, _, actionProvider := setupTest(t, "list")

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			require.NoError(t, limiter.Init(ctx, actionProvider))

			// Two busy slots: one Job finishes, the second keeps running.
			// The Job name is the limiter reservation key, so the events have different names.
			for _, jobName := range []string{"job-1", "job-2"} {
				manager.HandleJobEvent(&contracts.JobStatusChange{
					Name:      jobName,
					JobType:   "test-action",
					EventType: "add",
					Trigger:   contracts.TriggerSchedule,
					NewStatus: k8s.JobCreated,
				})
			}

			manager.HandleJobEvent(&contracts.JobStatusChange{
				Name: "job-1", JobType: "test-action", EventType: "update", NewStatus: tc.old,
				FailedCount: tc.failedCount, FailedPods: tc.failedCount, BackoffLimit: tc.backoffLimit,
			})
			counter, _ := limiter.GetActionCounter("test-action")
			require.Equal(t, 1, counter, "the first terminal status frees the slot")

			manager.HandleJobEvent(&contracts.JobStatusChange{
				Name: "job-1", JobType: "test-action", EventType: "update", OldStatus: tc.old, NewStatus: tc.new,
				FailedCount: tc.failedCount, FailedPods: tc.failedCount, BackoffLimit: tc.backoffLimit,
			})
			counter, _ = limiter.GetActionCounter("test-action")
			assert.Equal(t, 1, counter, "a second terminal status does not touch the slot")
		})
	}
}

// TestWorkerManager_HandleJobEvent_TerminalAddDoesNotTakeSlot checks that `add` of an already
// finished Job (the informer replay after a restart) does not take the slot: there is no work, and
// there will be nothing to free it with — the delete event arrives as terminal → terminal.
func TestWorkerManager_HandleJobEvent_TerminalAddDoesNotTakeSlot(t *testing.T) {
	tests := []struct {
		status       contracts.JobStatus
		failedCount  int32
		backoffLimit int32
	}{
		// `Failed` is terminal by the k8s rule: failed pods exceed the retry budget
		{status: k8s.JobSucceeded},
		{status: k8s.JobFailed, failedCount: 3, backoffLimit: 2},
		{status: k8s.JobFailedCreate},
	}

	for _, tc := range tests {
		t.Run(string(tc.status), func(t *testing.T) {
			manager, _, _, limiter, _, _, actionProvider := setupTest(t, "list")

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			require.NoError(t, limiter.Init(ctx, actionProvider))

			manager.HandleJobEvent(&contracts.JobStatusChange{
				JobType:      "test-action",
				EventType:    "add",
				Trigger:      contracts.TriggerSchedule,
				NewStatus:    tc.status,
				FailedCount:  tc.failedCount,
				FailedPods:   tc.failedCount,
				BackoffLimit: tc.backoffLimit,
			})

			counter, _ := limiter.GetActionCounter("test-action")
			require.Equal(t, 0, counter, "a finished Job does not hold the slot")

			manager.HandleJobEvent(&contracts.JobStatusChange{
				JobType:      "test-action",
				EventType:    "delete",
				OldStatus:    tc.status,
				NewStatus:    k8s.JobDeleted,
				FailedCount:  tc.failedCount,
				FailedPods:   tc.failedCount,
				BackoffLimit: tc.backoffLimit,
			})

			counter, _ = limiter.GetActionCounter("test-action")
			assert.Equal(t, 0, counter, "the slot must not leak")
		})
	}
}

// TestWorkerManager_HandleJobEvent_AttemptFailedKeepsSlot checks that an attempt failure
// does not free the limiter slot: if the slot were freed on `Failed` and re-taken on retry,
// an extra task of the same Action would be accepted in that window (at limit=1 two tasks run
// at the same time).
func TestWorkerManager_HandleJobEvent_AttemptFailedKeepsSlot(t *testing.T) {
	manager, _, _, limiter, _, _, actionProvider := setupTest(t, "list")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	require.NoError(t, limiter.Init(ctx, actionProvider))

	// add schedule -> +1
	manager.HandleJobEvent(&contracts.JobStatusChange{
		JobType:   "test-action",
		EventType: "add",
		Trigger:   contracts.TriggerSchedule,
		NewStatus: k8s.JobCreated,
	})

	counter, ok := limiter.GetActionCounter("test-action")
	require.True(t, ok)
	require.Equal(t, 1, counter)

	// Attempt failure: the retry budget is not exhausted -> the slot stays busy
	manager.HandleJobEvent(&contracts.JobStatusChange{
		JobType:      "test-action",
		EventType:    "update",
		Trigger:      contracts.TriggerSchedule,
		OldStatus:    k8s.JobRunning,
		NewStatus:    k8s.JobFailed,
		FailedCount:  1,
		FailedPods:   1,
		BackoffLimit: 2,
	})

	counter, _ = limiter.GetActionCounter("test-action")
	assert.Equal(t, 1, counter, "while a retry is ahead, the slot is not freed")

	// Final failure -> the slot is freed
	manager.HandleJobEvent(&contracts.JobStatusChange{
		JobType:      "test-action",
		EventType:    "update",
		Trigger:      contracts.TriggerSchedule,
		OldStatus:    k8s.JobRunning,
		NewStatus:    k8s.JobFailed,
		FailedCount:  3,
		FailedPods:   3,
		BackoffLimit: 2,
	})

	counter, _ = limiter.GetActionCounter("test-action")
	assert.Equal(t, 0, counter, "the final failure frees the slot")
}

// TestWorkerManager_HandleJobEvent_KeepsSlotUntilBudgetExhausted checks the slot through the whole
// attempt chain: at `params.limit: 1` the slot is held and freed exactly once — on the failure
// after which the failed pods are MORE than backoffLimit (the k8s rule). A Job returning to work
// between attempts does not re-take the slot: otherwise there is a `-1/+1` churn window and an extra task slips through.
//
// The threshold is strict (`>`), not `>=`: on `failed == backoffLimit` the slot would be freed
// before k8s does, and on `Failed → Running` re-taken — in that window a second task of the same
// Action would be accepted.
func TestWorkerManager_HandleJobEvent_KeepsSlotUntilBudgetExhausted(t *testing.T) {
	manager, _, _, limiter, _, _, actionProvider := setupTest(t, "list")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	require.NoError(t, limiter.Init(ctx, actionProvider))

	counterNow := func() int {
		t.Helper()

		counter, ok := limiter.GetActionCounter("test-action")
		require.True(t, ok, "the Action counter must exist")

		return counter
	}

	transit := func(from, to contracts.JobStatus, failed int32) {
		t.Helper()

		manager.HandleJobEvent(&contracts.JobStatusChange{
			JobType:      "test-action",
			EventType:    "update",
			Trigger:      contracts.TriggerSchedule,
			OldStatus:    from,
			NewStatus:    to,
			FailedCount:  failed,
			FailedPods:   failed,
			BackoffLimit: 2,
		})
	}

	// add schedule -> the slot is taken
	manager.HandleJobEvent(&contracts.JobStatusChange{
		JobType:   "test-action",
		EventType: "add",
		Trigger:   contracts.TriggerSchedule,
		NewStatus: k8s.JobCreated,
	})
	require.Equal(t, 1, counterNow(), "add schedule takes the slot")

	// Failures 1 and 2 of 3 (the second exactly at the budget boundary): the slot stays busy
	for _, failed := range []int32{1, 2} {
		transit(k8s.JobRunning, k8s.JobFailed, failed)
		assert.Equal(t, 1, counterNow(), "failure %d: the slot is held, k8s will retry", failed)

		transit(k8s.JobFailed, k8s.JobRunning, failed)
		assert.Equal(t, 1, counterNow(), "retry after failure %d: the slot is not re-taken (no churn)", failed)
	}

	// The third failure exceeds the budget: the slot is freed once.
	//
	// The raw FailedCount here is 2 (k8s has not counted the last pod yet), while FailedPods = 3 — as in
	// a real event on the boundary. Finality must be computed from FailedPods: otherwise the slot
	// will stay busy forever — there will be no next `Failed` event (the status does not change).
	manager.HandleJobEvent(&contracts.JobStatusChange{
		JobType:      "test-action",
		EventType:    "update",
		Trigger:      contracts.TriggerSchedule,
		OldStatus:    k8s.JobRunning,
		NewStatus:    k8s.JobFailed,
		FailedCount:  2,
		FailedPods:   3,
		BackoffLimit: 2,
	})
	assert.Equal(t, 0, counterNow(), "the final failure frees the slot")
}
