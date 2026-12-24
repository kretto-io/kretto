package limiter

import (
	"context"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/actionrules"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	testutilk8s "github.com/kretto-io/kretto/internal/testutil/k8s"
)

func setupLimiterTest(t *testing.T) (*Limiter, *fake.Clientset, *testutil.TestConfig, contracts.ActionProvider) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()

	testK8s := testutilk8s.NewTestK8s(t)

	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "test-action"},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{Enabled: true, Limit: 5},
			},
		},
	})

	actionProvider := testutil.NewTestActionProvider(config, testK8s.Client)

	t.Cleanup(func() {
		config.Cleanup()
	})

	return NewTaskLimiter(0), testK8s.Client, config, actionProvider
}

// TestLimiter_AddAction checks that adding an action does not corrupt already known ones.
//
// Route: Init limiter -> Add action -> Check new action = 0 -> Check old action = 0
func TestLimiter_AddAction(t *testing.T) {
	limiter, _, _, actionProvider := setupLimiterTest(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := limiter.Init(ctx, actionProvider)
	require.NoError(t, err)

	limiter.AddAction("new-action")

	counter, ok := limiter.GetActionCounter("new-action")
	assert.True(t, ok)
	assert.Equal(t, 0, counter)

	counter, ok = limiter.GetActionCounter("test-action")
	assert.True(t, ok)
	assert.Equal(t, 0, counter)
}

// TestLimiter_DeleteAction checks that deleting an action frees the capacity it occupies.
//
// Route: Init -> Acquire 3 pods -> DeleteAction -> total = 0, action unknown
func TestLimiter_DeleteAction(t *testing.T) {
	limiter, _, _, actionProvider := setupLimiterTest(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := limiter.Init(ctx, actionProvider)
	require.NoError(t, err)

	require.True(t, limiter.Acquire("test-action", "job-1", 3))
	require.Equal(t, 3, limiter.GetTotalPods())

	limiter.DeleteAction("test-action")

	_, ok := limiter.GetActionCounter("test-action")
	assert.False(t, ok)
	assert.Equal(t, 0, limiter.GetTotalPods(), "a deleted action does not occupy capacity")
	assert.False(t, limiter.CanAcquire("test-action", 1))
}

// TestLimiter_AcquireAndRelease checks the main loop: pods acquired — released by key.
//
// Route: Acquire j1 -> Acquire j2 -> counter = 2 -> Release j1 -> counter = 1 -> Release twice -> false
func TestLimiter_AcquireAndRelease(t *testing.T) {
	limiter, _, _, actionProvider := setupLimiterTest(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := limiter.Init(ctx, actionProvider)
	require.NoError(t, err)

	assert.True(t, limiter.Acquire("test-action", "job-1", 1))
	assert.True(t, limiter.Acquire("test-action", "job-2", 1))

	counter, ok := limiter.GetActionCounter("test-action")
	require.True(t, ok)
	assert.Equal(t, 2, counter)
	assert.Equal(t, 2, limiter.GetActionExecutions("test-action"), "two Jobs occupy capacity")

	assert.True(t, limiter.Release("test-action", "job-1"))

	counter, _ = limiter.GetActionCounter("test-action")
	assert.Equal(t, 1, counter)

	assert.True(t, limiter.Release("test-action", "job-2"))
	assert.False(t, limiter.Release("test-action", "job-2"), "a repeated release changes nothing")

	counter, _ = limiter.GetActionCounter("test-action")
	assert.Equal(t, 0, counter)
	assert.Equal(t, 0, limiter.GetActionExecutions("test-action"))
}

// TestLimiter_Acquire_ReservesParallelism — an execution occupies as many pods as it declared.
//
// Route: limit=5 -> Acquire 3 (ok) -> Acquire 3 (fail) -> Acquire 2 (ok) -> Acquire 1 (fail) -> counter=5
func TestLimiter_Acquire_ReservesParallelism(t *testing.T) {
	limiter, _, _, actionProvider := setupLimiterTest(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := limiter.Init(ctx, actionProvider)
	require.NoError(t, err)

	assert.True(t, limiter.Acquire("test-action", "job-1", 3))
	assert.False(t, limiter.Acquire("test-action", "job-2", 3), "3 + 3 do not fit into limit 5")
	assert.True(t, limiter.Acquire("test-action", "job-2", 2))
	assert.False(t, limiter.Acquire("test-action", "job-3", 1), "limit 5 is already fully occupied")

	counter, _ := limiter.GetActionCounter("test-action")
	assert.Equal(t, 5, counter, "the counter does not exceed the limit")
	assert.Equal(t, 2, limiter.GetActionExecutions("test-action"))
}

// TestLimiter_Acquire_IdempotentByKey — re-acquiring the same Job does not occupy capacity twice.
//
// Route: Acquire j1 (3) -> Acquire j1 (3) again -> counter=3, executions=1
func TestLimiter_Acquire_IdempotentByKey(t *testing.T) {
	limiter, _, _, actionProvider := setupLimiterTest(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := limiter.Init(ctx, actionProvider)
	require.NoError(t, err)

	assert.True(t, limiter.Acquire("test-action", "job-1", 3))
	assert.True(t, limiter.Acquire("test-action", "job-1", 3))

	counter, _ := limiter.GetActionCounter("test-action")
	assert.Equal(t, 3, counter)
	assert.Equal(t, 1, limiter.GetActionExecutions("test-action"))
}

// TestLimiter_Acquire_AboveLimit — parallelism above the limit never fits.
//
// Route: limit=2 -> Acquire parallelism=3 -> false -> CanEverFit=false
func TestLimiter_Acquire_AboveLimit(t *testing.T) {
	limiter, _, config, actionProvider := setupLimiterTest(t)

	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "limited-action"},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{Enabled: true, Limit: 2},
			},
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := limiter.Init(ctx, actionProvider)
	require.NoError(t, err)

	assert.False(t, limiter.Acquire("limited-action", "job-1", 3))
	assert.False(t, limiter.CanEverFit("limited-action", 3), "the configuration is infeasible")
	assert.True(t, limiter.CanEverFit("limited-action", 2))
}

// TestLimiter_AcquireUnlimited — limit=0 means "no per-Action limit".
//
// Route: limit=0 -> Acquire 50 pods -> ok
func TestLimiter_AcquireUnlimited(t *testing.T) {
	limiter, _, config, actionProvider := setupLimiterTest(t)

	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "unlimited-action"},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{Enabled: true, Limit: 0},
			},
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := limiter.Init(ctx, actionProvider)
	require.NoError(t, err)

	assert.True(t, limiter.Acquire("unlimited-action", "job-1", 50))
	assert.True(t, limiter.CanAcquire("unlimited-action", 10))
	assert.True(t, limiter.CanEverFit("unlimited-action", 1000))
}

// TestLimiter_CanAcquire — a check without taking capacity.
//
// Route: limit=5 -> CanAcquire(3)=true, CanAcquire(6)=false, the counter does not change
func TestLimiter_CanAcquire(t *testing.T) {
	limiter, _, _, actionProvider := setupLimiterTest(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := limiter.Init(ctx, actionProvider)
	require.NoError(t, err)

	assert.True(t, limiter.CanAcquire("test-action", 3))
	assert.False(t, limiter.CanAcquire("test-action", 6))
	assert.False(t, limiter.CanAcquire("unknown-action", 1), "an unknown action is unavailable")

	counter, _ := limiter.GetActionCounter("test-action")
	assert.Equal(t, 0, counter, "CanAcquire does not take capacity")
}

// TestLimiter_GlobalCap — the platform-wide pod ceiling applies on top of per-Action limits.
//
// Route: maxTotalPods=5 -> Acquire 3 (ok) -> Acquire 2 (ok) -> Acquire 1 (fail) -> Release 2 -> Acquire 1 (ok)
func TestLimiter_GlobalCap(t *testing.T) {
	_, _, config, actionProvider := setupLimiterTest(t)

	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "action-a"},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{Enabled: true, Limit: 0},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "action-b"},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{Enabled: true, Limit: 0},
			},
		},
	})

	limiter := NewTaskLimiter(5)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := limiter.Init(ctx, actionProvider)
	require.NoError(t, err)

	assert.True(t, limiter.Acquire("action-a", "job-a", 3))
	assert.True(t, limiter.Acquire("action-b", "job-b", 2))
	assert.False(t, limiter.Acquire("action-b", "job-c", 1), "the global ceiling is exhausted")
	assert.Equal(t, 5, limiter.GetTotalPods())

	assert.True(t, limiter.Release("action-b", "job-b"))
	assert.True(t, limiter.Acquire("action-b", "job-c", 1))
	assert.Equal(t, 4, limiter.GetTotalPods())
}

// TestLimiter_CanEverFit_GlobalCap — an execution above the global ceiling is infeasible.
func TestLimiter_CanEverFit_GlobalCap(t *testing.T) {
	_, _, _, actionProvider := setupLimiterTest(t)

	limiter := NewTaskLimiter(4)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := limiter.Init(ctx, actionProvider)
	require.NoError(t, err)

	assert.False(t, limiter.CanEverFit("test-action", 5))
	assert.True(t, limiter.CanEverFit("test-action", 4))
}

// TestLimiter_Init_RestoresUsage — usage is restored from unfinished Jobs taking parallelism into account.
//
// Route: Job running parallelism=2 + Job running parallelism=1 + a completed Job + a Job without action ->
// -> Init -> limited-action = 2, unlimited-action = 1, total = 3
func TestLimiter_Init_RestoresUsage(t *testing.T) {
	limiter, fakeK8s, config, actionProvider := setupLimiterTest(t)

	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "limited-action"},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{Enabled: true, Limit: 2},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "unlimited-action"},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{Enabled: true, Limit: 0},
			},
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	startTime := metav1.Now()
	completionTime := metav1.Now()
	ready := int32(1)

	jobs := []*batchv1.Job{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "job-1", Namespace: conf.Config.Kubernetes.Namespace,
				Labels: map[string]string{"owner": "kretto", "job_type": "limited-action"},
			},
			Spec:   batchv1.JobSpec{Parallelism: ptr.To(int32(2))},
			Status: batchv1.JobStatus{StartTime: &startTime, Active: 2, Ready: &ready},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "job-2", Namespace: conf.Config.Kubernetes.Namespace,
				Labels: map[string]string{"owner": "kretto", "job_type": "unlimited-action"},
			},
			Spec:   batchv1.JobSpec{Parallelism: ptr.To(int32(1))},
			Status: batchv1.JobStatus{StartTime: &startTime, Active: 1, Ready: &ready},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "job-done", Namespace: conf.Config.Kubernetes.Namespace,
				Labels: map[string]string{"owner": "kretto", "job_type": "limited-action"},
			},
			Spec: batchv1.JobSpec{Parallelism: ptr.To(int32(2))},
			Status: batchv1.JobStatus{
				StartTime:      &startTime,
				CompletionTime: &completionTime,
				Succeeded:      2,
				Conditions: []batchv1.JobCondition{
					{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
				},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "job-foreign", Namespace: conf.Config.Kubernetes.Namespace,
				Labels: map[string]string{"owner": "someone-else"},
			},
			Spec:   batchv1.JobSpec{Parallelism: ptr.To(int32(3))},
			Status: batchv1.JobStatus{StartTime: &startTime, Active: 3, Ready: &ready},
		},
	}

	for _, job := range jobs {
		_, err := fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(ctx, job, metav1.CreateOptions{})
		require.NoError(t, err)
	}

	require.NoError(t, limiter.Init(ctx, actionProvider))

	counters := limiter.GetAllCounters()
	assert.Equal(t, 2, counters["limited-action"], "a Job with parallelism=2 occupies two pods")
	assert.Equal(t, 1, counters["unlimited-action"])
	assert.Equal(t, 3, limiter.GetTotalPods(), "a completed and a foreign Job do not occupy capacity")

	assert.False(t, limiter.Acquire("limited-action", "job-new", 1), "limit 2 is fully occupied")
	assert.True(t, limiter.Acquire("unlimited-action", "job-new", 1))
}

// TestLimiter_Init_NoRunningJobs — with no Jobs all counters are zero, including a disabled action.
//
// Route: Add actions -> Init -> counters = 0
func TestLimiter_Init_NoRunningJobs(t *testing.T) {
	limiter, _, config, actionProvider := setupLimiterTest(t)

	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "limited-action"},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{Enabled: true, Limit: 2},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "enabled-action"},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{Enabled: false, Limit: 3},
			},
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	require.NoError(t, limiter.Init(ctx, actionProvider))

	counters := limiter.GetAllCounters()
	assert.Equal(t, 2, len(counters))
	assert.Equal(t, 0, counters["limited-action"])
	assert.Equal(t, 0, counters["enabled-action"], "a disabled action is visible to the limiter too")
	assert.Equal(t, 0, limiter.GetTotalPods())
}

// TestLimiter_Init_CreatesCounterForDisabledAction — a disabled action is not skipped.
func TestLimiter_Init_CreatesCounterForDisabledAction(t *testing.T) {
	limiter, _, config, actionProvider := setupLimiterTest(t)

	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "disabled-action"},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{Enabled: false, Limit: 2},
			},
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	require.NoError(t, limiter.Init(ctx, actionProvider))

	counter, ok := limiter.GetActionCounter("disabled-action")
	assert.True(t, ok, "a disabled action is present in the limiter")
	assert.Equal(t, 0, counter)
}

// TestLimiter_Acquire_UnknownAction — an unknown action gets no capacity.
func TestLimiter_Acquire_UnknownAction(t *testing.T) {
	limiter, _, _, actionProvider := setupLimiterTest(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	require.NoError(t, limiter.Init(ctx, actionProvider))

	assert.False(t, limiter.Acquire("unknown-action", "job-1", 1))
	assert.False(t, limiter.CanAcquire("unknown-action", 1))
	assert.False(t, limiter.CanEverFit("unknown-action", 1))
}

// TestLimiter_UpdateActionCache — the limit is updated without losing occupied capacity.
func TestLimiter_UpdateActionCache(t *testing.T) {
	limiter, _, _, actionProvider := setupLimiterTest(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	require.NoError(t, limiter.Init(ctx, actionProvider))

	require.True(t, limiter.Acquire("test-action", "job-1", 3))

	limiter.UpdateActionCache("test-action", ptr.To(int32(3)))

	assert.False(t, limiter.CanAcquire("test-action", 1), "3 of 3 occupied")

	limiter.UpdateActionCache("test-action", ptr.To(int32(10)))

	assert.True(t, limiter.CanAcquire("test-action", 1))
	assert.Equal(t, 3, limiter.GetTotalPods(), "updating the limit does not touch usage")
}

// TestLimiter_Reconcile_FiltersByState — reconciliation takes only unfinished Jobs with a non-empty
// Action (terminal, FailedCreate and actionless Jobs do not hold capacity).
func TestLimiter_Reconcile_FiltersByState(t *testing.T) {
	limiter, _, _, actionProvider := setupLimiterTest(t)

	provider, ok := actionProvider.(*testutil.TestActionProvider)
	require.True(t, ok)

	provider.JobsPage = contracts.JobPage{Items: []contracts.JobResponse{
		{Name: "running", Action: "test-action", StateKube: contracts.JobRunning, Parallelism: 3},
		{Name: "done", Action: "test-action", StateKube: contracts.JobSucceeded, Terminal: true, Parallelism: 3},
		{Name: "failed-create", Action: "test-action", StateKube: contracts.JobFailedCreate, Parallelism: 3},
		{Name: "no-action", StateKube: contracts.JobRunning, Parallelism: 3},
	}}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	require.NoError(t, limiter.Init(ctx, actionProvider))

	assert.Equal(t, 3, limiter.GetTotalPods(), "only an unfinished Job of a known Action is counted")
	assert.Equal(t, 1, limiter.GetActionExecutions("test-action"))
}

// TestLimiter_Release_RemovesWholeWeight — release removes the whole execution weight, not one pod.
//
// Route: Acquire parallelism=3 -> counter=3 -> Release -> counter=0, total=0
func TestLimiter_Release_RemovesWholeWeight(t *testing.T) {
	limiter, _, _, actionProvider := setupLimiterTest(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	require.NoError(t, limiter.Init(ctx, actionProvider))
	require.True(t, limiter.Acquire("test-action", "job-1", 3))

	assert.True(t, limiter.Release("test-action", "job-1"))

	counter, _ := limiter.GetActionCounter("test-action")
	assert.Equal(t, 0, counter, "the whole execution weight is released")
	assert.Equal(t, 0, limiter.GetTotalPods())
}

// TestLimiter_AcquireRejection — the rejection distinguishes the reason: unknown Action, Action limit, global ceiling.
//
// Route: limit=2/global=5 -> none -> action_limit with numbers -> global_limit with numbers -> unknown_action
func TestLimiter_AcquireRejection(t *testing.T) {
	_, _, config, actionProvider := setupLimiterTest(t)

	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "limited-action"},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{Enabled: true, Limit: 2},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "unlimited-action"},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{Enabled: true, Limit: 0},
			},
		},
	})

	limiter := NewTaskLimiter(5)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	require.NoError(t, limiter.Init(ctx, actionProvider))

	assert.Equal(t, contracts.LimitRejectionNone, limiter.AcquireRejection("limited-action", 2).Reason)
	assert.Equal(t, contracts.LimitRejectionUnknownAction, limiter.AcquireRejection("unknown-action", 1).Reason)

	require.True(t, limiter.Acquire("limited-action", "job-1", 2))

	actionLimit := limiter.AcquireRejection("limited-action", 1)
	assert.Equal(t, contracts.LimitRejectionActionLimit, actionLimit.Reason)
	assert.Equal(t, 1, actionLimit.Requested)
	assert.Equal(t, int32(2), actionLimit.ActionLimit)
	assert.Equal(t, 2, actionLimit.ActionPods)

	require.True(t, limiter.Acquire("unlimited-action", "job-2", 3))

	globalLimit := limiter.AcquireRejection("unlimited-action", 1)
	assert.Equal(t, contracts.LimitRejectionGlobalLimit, globalLimit.Reason)
	assert.Equal(t, int32(5), globalLimit.GlobalLimit)
	assert.Equal(t, 5, globalLimit.TotalPods)
	assert.Equal(t, 1, globalLimit.Requested)
}

// TestLimiter_Init_ActionWithoutParams — `params` is an optional field: an Action without params must not
// crash the limiter with a nil dereference; the schema default (10) applies, not "unlimited".
//
// Route: Init (Action without params) -> CanAcquire (ok) -> Acquire × ParamsLimit -> CanAcquire (fail)
func TestLimiter_Init_ActionWithoutParams(t *testing.T) {
	limiter, _, config, actionProvider := setupLimiterTest(t)

	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "no-params-action",
			},
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	require.NoError(t, limiter.Init(ctx, actionProvider))

	assert.True(t, limiter.CanAcquire("no-params-action", 1))

	for i := int32(0); i < actionrules.ParamsLimit; i++ {
		require.True(t, limiter.Acquire("no-params-action", "job-"+strconv.Itoa(int(i)), 1), "slot %d of the default %d", i+1, actionrules.ParamsLimit)
	}

	assert.False(t, limiter.CanAcquire("no-params-action", 1), "the default limit must bound")
}

// TestLimiter_UpdateActionCache_ReportsCapacityIncrease — the transition report: true only when
// capacity grew (the limit was raised or removed). The delayed-worker signal relies on this.
//
// Route: 5→3 false -> 3→10 true -> 10→10 false -> 10→0 true -> 0→5 false -> a new one false
func TestLimiter_UpdateActionCache_ReportsCapacityIncrease(t *testing.T) {
	limiter, _, _, actionProvider := setupLimiterTest(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	require.NoError(t, limiter.Init(ctx, actionProvider))

	assert.False(t, limiter.UpdateActionCache("test-action", ptr.To(int32(3))), "lowering the limit does not grow capacity")
	assert.True(t, limiter.UpdateActionCache("test-action", ptr.To(int32(10))), "raising the limit — capacity growth")
	assert.False(t, limiter.UpdateActionCache("test-action", ptr.To(int32(10))), "unchanged — not growth")
	assert.True(t, limiter.UpdateActionCache("test-action", ptr.To(int32(0))), "removing the limit — capacity growth")
	assert.False(t, limiter.UpdateActionCache("test-action", ptr.To(int32(5))), "setting a limit from 0 — narrowing")
	assert.False(t, limiter.UpdateActionCache("unknown-action", ptr.To(int32(5))), "a new Action — AddAction reports it")
}
