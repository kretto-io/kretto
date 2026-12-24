package actionexecution

import (
	"context"
	"testing"
	"time"

	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
	kube "github.com/kretto-io/kretto/kubernetes"
)

// setupJobEventHandler creates a JobEventHandler with a controller-runtime fake client.
func setupJobEventHandler(t *testing.T, objects ...runtime.Object) *JobEventHandler {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, actionv1.AddToScheme(scheme))
	require.NoError(t, clientgoscheme.AddToScheme(scheme))

	config := testutil.NewTestConfig(t)
	config.Setup()

	for _, obj := range objects {
		switch o := obj.(type) {
		case *actionv1.Action:
			o.Namespace = conf.Config.Kubernetes.Namespace
		case *actionv1.ActionExecution:
			o.Namespace = conf.Config.Kubernetes.Namespace
		case *batchv1.Job:
			o.Namespace = conf.Config.Kubernetes.Namespace
		}
	}

	ctrlClient := testutil.NewFakeClientBuilder().
		WithScheme(scheme).
		WithRuntimeObjects(objects...).
		WithStatusSubresource(&actionv1.ActionExecution{}).
		Build()

	return &JobEventHandler{
		client:    ctrlClient,
		apiReader: ctrlClient,
		logger:    testutil.NewTestLogger(t),
	}
}

// TestHandleJob_CreateNewExecution - checks creation of a new ActionExecution on receiving a Job completion event.
func TestHandleJob_CreateNewExecution(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
	}

	handler := setupJobEventHandler(t, action)

	event := &contracts.JobStatusChange{
		TaskID:    "task-123",
		Name:      "test-job-1",
		JobType:   "test-action",
		NewStatus: kube.JobSucceeded,
		StartTime: time.Now().Add(-5 * time.Minute),
		Duration:  5 * time.Minute,
	}

	handler.HandleJobEvent(event)

	// Check that the execution is created
	var exec actionv1.ActionExecution
	err := handler.client.Get(context.Background(), types.NamespacedName{
		Name:      "test-job-1",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &exec)

	require.NoError(t, err)
	assert.Equal(t, "task-123", exec.Spec.ID)
	assert.Equal(t, "test-action", exec.Spec.ParentRef.Name)
	assert.Equal(t, "test-job-1", exec.Spec.JobName)
	assert.Equal(t, actionv1.ExecutionSucceeded, exec.Status.State)
}

// TestHandleJobEvent_UpdateExistingExecution - checks updating the status of an existing ActionExecution.
func TestHandleJobEvent_UpdateExistingExecution(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
	}

	existingStartTime := metav1.NewTime(time.Now().Add(-10 * time.Minute))
	existingExec := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job-1",
		},
		Spec: actionv1.ActionExecutionSpec{
			ID:      "task-123",
			JobName: "test-job-1",
			ParentRef: corev1.LocalObjectReference{
				Name: "test-action",
			},
		},
		Status: actionv1.ActionExecutionStatus{
			State:         actionv1.ExecutionInProgress,
			LastStartTime: &existingStartTime,
		},
	}

	// Add a job with BackoffLimit=0 for an immediate Failed
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job-1",
		},
		Spec: batchv1.JobSpec{
			BackoffLimit: ptr.To[int32](0),
		},
		Status: batchv1.JobStatus{
			Failed: 1,
		},
	}

	handler := setupJobEventHandler(t, action, existingExec, job)

	newStartTime := time.Now().Add(-5 * time.Minute)
	event := &contracts.JobStatusChange{
		TaskID:      "task-123",
		Name:        "test-job-1",
		JobType:     "test-action",
		NewStatus:   kube.JobFailed,
		StartTime:   newStartTime,
		Duration:    5 * time.Minute,
		FailedCount: 1,
	}

	handler.HandleJobEvent(event)

	// Check that the status is updated
	var exec actionv1.ActionExecution
	err := handler.client.Get(context.Background(), types.NamespacedName{
		Name:      "test-job-1",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &exec)

	require.NoError(t, err)
	assert.Equal(t, actionv1.ExecutionFailed, exec.Status.State)
	// StartTime must be updated, since event.StartTime is not zero-value
	assert.NotNil(t, exec.Status.LastStartTime)
	assert.Equal(t, newStartTime.Unix(), exec.Status.LastStartTime.Time.Unix())
}

// TestHandleJobEvent_UpdateExistingExecution_KeepStartTime checks
// that StartTime is not overwritten if event.StartTime is zero-value.
func TestHandleJobEvent_UpdateExistingExecution_KeepStartTime(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
	}

	originalStartTime := metav1.NewTime(time.Now().Add(-10 * time.Minute))
	existingExec := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job-1",
		},
		Spec: actionv1.ActionExecutionSpec{
			ID:      "task-123",
			JobName: "test-job-1",
			ParentRef: corev1.LocalObjectReference{
				Name: "test-action",
			},
		},
		Status: actionv1.ActionExecutionStatus{
			State:         actionv1.ExecutionInProgress,
			LastStartTime: &originalStartTime,
		},
	}

	// JobSucceeded needs no Job read — it is resolved by the regular switch
	handler := setupJobEventHandler(t, action, existingExec)

	event := &contracts.JobStatusChange{
		TaskID:      "task-123",
		Name:        "test-job-1",
		JobType:     "test-action",
		NewStatus:   kube.JobSucceeded,
		StartTime:   time.Time{}, // zero-value
		Duration:    5 * time.Minute,
		FailedCount: 0,
	}

	handler.HandleJobEvent(event)

	var exec actionv1.ActionExecution
	err := handler.client.Get(context.Background(), types.NamespacedName{
		Name:      "test-job-1",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &exec)

	require.NoError(t, err)
	assert.Equal(t, actionv1.ExecutionSucceeded, exec.Status.State)
	// StartTime must be kept from the existing record
	assert.NotNil(t, exec.Status.LastStartTime)
	assert.Equal(t, originalStartTime.Unix(), exec.Status.LastStartTime.Time.Unix())
}

// TestHandleJobEvent_AttemptNumber checks that AttemptNumber is filled.
func TestHandleJobEvent_AttemptNumber(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
	}

	handler := setupJobEventHandler(t, action)

	event := &contracts.JobStatusChange{
		TaskID:      "task-123",
		Name:        "test-job-1",
		JobType:     "test-action",
		NewStatus:   kube.JobRetrying,
		StartTime:   time.Now(),
		Duration:    0,
		FailedCount: 2, // 2 failures → attempt 3
	}

	handler.HandleJobEvent(event)

	var exec actionv1.ActionExecution
	err := handler.client.Get(context.Background(), types.NamespacedName{
		Name:      "test-job-1",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &exec)

	require.NoError(t, err)
	assert.Equal(t, actionv1.ExecutionInProgress, exec.Status.State)
	assert.NotNil(t, exec.Status.AttemptNumber)
	assert.Equal(t, int32(3), *exec.Status.AttemptNumber)
}

// TestHandleJobEvent_PhaseKeepsRecordAndInProgress - a Job phase (Pending) does not lose the execution record:
// the ActionExecution is created (it is needed by the worker dedup and delivery), but the outcome stays InProgress —
// AE has no Job phases, the live state is looked up in the Job API.
func TestHandleJobEvent_PhaseKeepsRecordAndInProgress(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
	}

	handler := setupJobEventHandler(t, action)

	event := &contracts.JobStatusChange{
		TaskID:    "task-ignore",
		Name:      "test-job-1",
		JobType:   "test-action",
		NewStatus: kube.JobPending,
	}

	handler.HandleJobEvent(event)

	var exec actionv1.ActionExecution
	err := handler.client.Get(context.Background(), types.NamespacedName{
		Name:      "test-job-1",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &exec)

	require.NoError(t, err, "a phase must not lose the record: previously the event was dropped entirely")
	assert.Equal(t, actionv1.ExecutionInProgress, exec.Status.State)
	assert.Nil(t, exec.Status.Outcome, "a phase does not record the result")
}

// TestHandleJobEvent_CreateInProgressOnJobCreated checks creating an ActionExecution with the InProgress outcome on JobCreated
func TestHandleJobEvent_CreateInProgressOnJobCreated(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
	}

	handler := setupJobEventHandler(t, action)

	event := &contracts.JobStatusChange{
		TaskID:    "task-123",
		Name:      "test-job-1",
		JobType:   "test-action",
		NewStatus: kube.JobCreated,
	}

	handler.HandleJobEvent(event)

	var exec actionv1.ActionExecution
	err := handler.client.Get(context.Background(), types.NamespacedName{
		Name:      "test-job-1",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &exec)

	require.NoError(t, err)
	assert.Equal(t, actionv1.ExecutionInProgress, exec.Status.State)
	assert.Equal(t, "task-123", exec.Spec.ID)
	assert.Equal(t, "test-action", exec.Spec.ParentRef.Name)
}

// TestHandleJobEvent_CreateInProgressOnJobRunning checks creating an ActionExecution with the InProgress outcome on JobRunning
func TestHandleJobEvent_CreateInProgressOnJobRunning(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
	}

	handler := setupJobEventHandler(t, action)

	event := &contracts.JobStatusChange{
		TaskID:    "task-456",
		Name:      "test-job-2",
		JobType:   "test-action",
		NewStatus: kube.JobRunning,
	}

	handler.HandleJobEvent(event)

	var exec actionv1.ActionExecution
	err := handler.client.Get(context.Background(), types.NamespacedName{
		Name:      "test-job-2",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &exec)

	require.NoError(t, err)
	assert.Equal(t, actionv1.ExecutionInProgress, exec.Status.State)
}

// TestHandleJobEvent_JobFailedWithRetry checks that on JobFailed with BackoffLimit > 0 and attempts remaining
// the outcome stays InProgress — there is no result yet, k8s will run a retry (uses the controller-runtime fake client).
func TestHandleJobEvent_JobFailedWithRetry(t *testing.T) {
	backoffLimit := int32(6)
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job-1",
		},
		Spec: batchv1.JobSpec{
			BackoffLimit: &backoffLimit,
		},
		Status: batchv1.JobStatus{
			Failed: 1,
		},
	}

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
	}

	handler := setupJobEventHandler(t, action, job)

	event := &contracts.JobStatusChange{
		TaskID:      "task-123",
		Name:        "test-job-1",
		JobType:     "test-action",
		NewStatus:   kube.JobFailed,
		FailedCount: 1,
	}

	handler.HandleJobEvent(event)

	var exec actionv1.ActionExecution
	err := handler.client.Get(context.Background(), types.NamespacedName{
		Name:      "test-job-1",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &exec)

	require.NoError(t, err)
	assert.Equal(t, actionv1.ExecutionInProgress, exec.Status.State, "must be InProgress — backoffLimit is not exhausted yet, there is no result")
}

// TestHandleJobEvent_JobFailedExhausted checks that on BackoffLimit exhaustion ExecutionFailed is set
func TestHandleJobEvent_JobFailedExhausted(t *testing.T) {
	backoffLimit := int32(6)
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job-1",
		},
		Spec: batchv1.JobSpec{
			BackoffLimit: &backoffLimit,
		},
		Status: batchv1.JobStatus{
			Failed: 7,
		},
	}

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
	}

	handler := setupJobEventHandler(t, action, job)

	event := &contracts.JobStatusChange{
		TaskID:      "task-123",
		Name:        "test-job-1",
		JobType:     "test-action",
		NewStatus:   kube.JobFailed,
		FailedCount: 7,
	}

	handler.HandleJobEvent(event)

	var exec actionv1.ActionExecution
	err := handler.client.Get(context.Background(), types.NamespacedName{
		Name:      "test-job-1",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &exec)

	require.NoError(t, err)
	assert.Equal(t, actionv1.ExecutionFailed, exec.Status.State, "must be Failed — backoffLimit is exhausted")
}

// TestHandleJobEvent_JobFailedNoBackoffLimit checks that with BackoffLimit == 0 ExecutionFailed is set right away
func TestHandleJobEvent_JobFailedNoBackoffLimit(t *testing.T) {
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job-1",
		},
		Spec: batchv1.JobSpec{
			BackoffLimit: nil,
		},
		Status: batchv1.JobStatus{
			// A Failed condition does not appear in the cluster without failed pods: a nil budget means
			// "no retries" (BackoffLimitOf(nil) == 0), so a single failure is enough
			Failed: 1,
		},
	}

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
	}

	handler := setupJobEventHandler(t, action, job)

	event := &contracts.JobStatusChange{
		TaskID:      "task-123",
		Name:        "test-job-1",
		JobType:     "test-action",
		NewStatus:   kube.JobFailed,
		FailedCount: 0,
	}

	handler.HandleJobEvent(event)

	var exec actionv1.ActionExecution
	err := handler.client.Get(context.Background(), types.NamespacedName{
		Name:      "test-job-1",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &exec)

	require.NoError(t, err)
	assert.Equal(t, actionv1.ExecutionFailed, exec.Status.State, "must be Failed — BackoffLimit == 0")
}

// TestHandleJobEvent_ActionNotFound checks that a job event for an already deleted Action is
// ignored: no ActionExecution is created and no panic occurs. Late job events must not
// resurrect history for a deleted Action (and the NotFound case stays out of ERROR logs).
func TestHandleJobEvent_ActionNotFound(t *testing.T) {
	handler := setupJobEventHandler(t) // no Action

	event := &contracts.JobStatusChange{
		TaskID:    "task-notfound",
		Name:      "test-job-1",
		JobType:   "non-existent-action",
		NewStatus: kube.JobSucceeded,
	}

	assert.NotPanics(t, func() {
		handler.HandleJobEvent(event)
	})

	var exec actionv1.ActionExecution
	err := handler.client.Get(context.Background(), types.NamespacedName{
		Name:      event.Name,
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &exec)

	assert.True(t, k8s_errors.IsNotFound(err), "deleted Action must not produce an ActionExecution")
}

// TestHandleJobEvent_FailedCreate checks that JobFailedCreate (a pod creation error,
// e.g. a missing ServiceAccount) does not record the result: the pod may be created later,
// so the outcome stays InProgress.
func TestHandleJobEvent_FailedCreate(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "test-action"},
	}

	handler := setupJobEventHandler(t, action)

	event := &contracts.JobStatusChange{
		TaskID:    "task-123",
		Name:      "test-job-1",
		JobType:   "test-action",
		NewStatus: kube.JobFailedCreate,
		NewReason: `Error creating: pods "x" is forbidden: error looking up service account dispatcher/temporary: serviceaccount "temporary" not found`,
		StartTime: time.Now().Add(-5 * time.Minute),
	}

	handler.HandleJobEvent(event)

	var exec actionv1.ActionExecution
	err := handler.client.Get(context.Background(), types.NamespacedName{
		Name:      "test-job-1",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &exec)

	require.NoError(t, err)
	assert.Equal(t, actionv1.ExecutionInProgress, exec.Status.State)
	assert.Nil(t, exec.Status.Outcome, "the pod was not created — that is not a result")
}

// TestHandleJobEvent_OutcomeFromSucceededEvent checks that the final event records
// the result passport (Outcome) with the actual Job duration from the event, even if the StartTime
// of this event is earlier than the already stored LastStartTime (the job controller sends CreationTimestamp,
// while the pod controller sends pod.Status.StartTime).
//
// Route: HandleJobEvent(Running, start=now) -> HandleJobEvent(Succeeded, start=now-10m, duration=5m) -> outcome.duration == 5m
func TestHandleJobEvent_OutcomeFromSucceededEvent(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
	}

	handler := setupJobEventHandler(t, action)

	// 1) pod controller: a later StartTime (pod.Status.StartTime)
	handler.HandleJobEvent(&contracts.JobStatusChange{
		Name:      "test-job-1",
		JobType:   "test-action",
		NewStatus: kube.JobRunning,
		StartTime: time.Now(),
	})

	// 2) job controller: completion; StartTime = CreationTimestamp (earlier), but the actual duration is present
	handler.HandleJobEvent(&contracts.JobStatusChange{
		Name:      "test-job-1",
		JobType:   "test-action",
		NewStatus: kube.JobSucceeded,
		StartTime: time.Now().Add(-10 * time.Minute),
		Duration:  5 * time.Minute,
	})

	var exec actionv1.ActionExecution
	err := handler.client.Get(context.Background(), types.NamespacedName{
		Name:      "test-job-1",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &exec)

	require.NoError(t, err)
	assert.Equal(t, actionv1.ExecutionSucceeded, exec.Status.State)
	require.NotNil(t, exec.Status.Outcome, "the final event must record the result")
	require.NotNil(t, exec.Status.Outcome.Duration)
	assert.InDelta(t, (5 * time.Minute).Seconds(), exec.Status.Outcome.Duration.Duration.Seconds(), 0.001,
		"outcome.duration must take the actual Job duration from the event")
}

// TestHandleJobEvent_DeletedWithoutOutcome checks that a Job deletion event without a preceding
// terminal result yields the Unknown outcome (+ deletedAt): there will be no result anymore.
//
// Route: HandleJobEvent(Running) -> HandleJobEvent(Deleted, empty StartTime/Duration) -> state == Unknown, outcome == nil
func TestHandleJobEvent_DeletedWithoutOutcome(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
	}

	handler := setupJobEventHandler(t, action)

	// Start: fill spec.startTime and status.lastStartTime
	handler.HandleJobEvent(&contracts.JobStatusChange{
		Name:      "test-job-1",
		JobType:   "test-action",
		NewStatus: kube.JobRunning,
		StartTime: time.Now().Add(-5 * time.Minute),
	})

	// Deletion: StartTime and Duration are not filled (the delete path in the job controller)
	handler.HandleJobEvent(&contracts.JobStatusChange{
		Name:      "test-job-1",
		JobType:   "test-action",
		NewStatus: kube.JobDeleted,
	})

	var exec actionv1.ActionExecution
	err := handler.client.Get(context.Background(), types.NamespacedName{
		Name:      "test-job-1",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &exec)

	require.NoError(t, err)
	assert.Equal(t, actionv1.ExecutionUnknown, exec.Status.State)
	assert.NotNil(t, exec.Status.DeletedAt, "the time it became known that there would be no result is recorded")
	assert.Nil(t, exec.Status.Outcome, "a deletion event does not record the result")
}

// getExecution reads an ActionExecution from the handler's fake client.
func getExecution(t *testing.T, handler *JobEventHandler, name string) actionv1.ActionExecution {
	t.Helper()

	var exec actionv1.ActionExecution
	err := handler.client.Get(context.Background(), types.NamespacedName{
		Name:      name,
		Namespace: conf.Config.Kubernetes.Namespace,
	}, &exec)

	require.NoError(t, err)

	return exec
}

// testActionFixture creates an Action for the event handling tests.
func testActionFixture(name string) *actionv1.Action {
	return &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
	}
}

// testJobWithBackoff creates a Job with the given backoffLimit and failure count.
func testJobWithBackoff(name string, backoffLimit *int32, failed int32) *batchv1.Job {
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
		Spec: batchv1.JobSpec{
			BackoffLimit: backoffLimit,
		},
		Status: batchv1.JobStatus{
			Failed: failed,
		},
	}
}

// TestHandleJobEvent_SucceededThenDeletedKeepsOutcome checks the invariant:
// after the result is recorded (Succeeded), a Job deletion event changes neither the status
// nor the result passport.
//
// Route: HandleJobEvent(Succeeded) -> HandleJobEvent(Deleted) -> state == Succeeded, outcome unchanged
func TestHandleJobEvent_SucceededThenDeletedKeepsOutcome(t *testing.T) {
	handler := setupJobEventHandler(t, testActionFixture("test-action"))

	finishedAt := time.Now().Add(-1 * time.Minute).Truncate(time.Second)

	handler.HandleJobEvent(&contracts.JobStatusChange{
		TaskID:     "task-123",
		Name:       "test-job-1",
		JobType:    "test-action",
		NewStatus:  kube.JobSucceeded,
		StartTime:  finishedAt.Add(-5 * time.Minute),
		FinishedAt: finishedAt,
		Duration:   5 * time.Minute,
	})

	before := getExecution(t, handler, "test-job-1")
	require.NotNil(t, before.Status.Outcome)

	// The Job deletion event comes after the terminal result
	handler.HandleJobEvent(&contracts.JobStatusChange{
		TaskID:    "task-123",
		Name:      "test-job-1",
		JobType:   "test-action",
		NewStatus: kube.JobDeleted,
	})

	after := getExecution(t, handler, "test-job-1")

	assert.Equal(t, actionv1.ExecutionSucceeded, after.Status.State, "Job deletion must not overwrite the result")
	require.NotNil(t, after.Status.Outcome)
	assert.Equal(t, before.Status.Outcome.Duration, after.Status.Outcome.Duration)
}

// TestHandleJobEvent_FailedExhaustedFixesOutcome checks that Failed with an exhausted
// retry budget records the result passport with the failure reason.
//
// The threshold is the k8s rule: a Job fails when failed pods exceed backoffLimit. With backoffLimit: 2
// that is the third failure; the `failed=2` event does not record the result yet.
func TestHandleJobEvent_FailedExhaustedFixesOutcome(t *testing.T) {
	handler := setupJobEventHandler(t,
		testActionFixture("test-action"),
		testJobWithBackoff("test-job-1", ptr.To[int32](2), 3),
	)

	handler.HandleJobEvent(&contracts.JobStatusChange{
		TaskID:      "task-123",
		Name:        "test-job-1",
		JobType:     "test-action",
		NewStatus:   kube.JobFailed,
		NewReason:   "BackoffLimitExceeded",
		StartTime:   time.Now().Add(-3 * time.Minute),
		FinishedAt:  time.Now().Add(-1 * time.Minute),
		Duration:    2 * time.Minute,
		FailedCount: 3,
	})

	exec := getExecution(t, handler, "test-job-1")

	assert.Equal(t, actionv1.ExecutionFailed, exec.Status.State)
	require.NotNil(t, exec.Status.Outcome, "backoffLimit exhaustion records the result")
	assert.Equal(t, "BackoffLimitExceeded", exec.Status.Outcome.Reason)
	require.NotNil(t, exec.Status.Outcome.Duration)
	assert.InDelta(t, (2 * time.Minute).Seconds(), exec.Status.Outcome.Duration.Duration.Seconds(), 0.001)
}

// TestHandleJobEvent_FailedWithRemainingBackoffDoesNotFixOutcome checks that Failed
// with retry budget left does not record the result: the Job may still succeed.
func TestHandleJobEvent_FailedWithRemainingBackoffDoesNotFixOutcome(t *testing.T) {
	handler := setupJobEventHandler(t,
		testActionFixture("test-action"),
		testJobWithBackoff("test-job-1", ptr.To[int32](3), 1),
	)

	handler.HandleJobEvent(&contracts.JobStatusChange{
		TaskID:      "task-123",
		Name:        "test-job-1",
		JobType:     "test-action",
		NewStatus:   kube.JobFailed,
		FailedCount: 1,
	})

	exec := getExecution(t, handler, "test-job-1")

	assert.Equal(t, actionv1.ExecutionInProgress, exec.Status.State)
	assert.Nil(t, exec.Status.Outcome, "an intermediate Failed does not record the result")
}

// TestHandleJobEvent_FailedWithoutJobDoesNotFixOutcome checks that when the Job is unavailable
// (backoffLimit unknown) the result is not recorded.
func TestHandleJobEvent_FailedWithoutJobDoesNotFixOutcome(t *testing.T) {
	handler := setupJobEventHandler(t, testActionFixture("test-action"))

	handler.HandleJobEvent(&contracts.JobStatusChange{
		TaskID:      "task-123",
		Name:        "test-job-1",
		JobType:     "test-action",
		NewStatus:   kube.JobFailed,
		FailedCount: 1,
	})

	exec := getExecution(t, handler, "test-job-1")

	assert.Equal(t, actionv1.ExecutionInProgress, exec.Status.State)
	assert.Nil(t, exec.Status.Outcome, "without backoffLimit data the result is not recorded")
}

// TestHandleJobEvent_FailedInitDoesNotFixOutcome checks that an init container error
// does not record the result: the Job may roll back into a retry.
func TestHandleJobEvent_FailedInitDoesNotFixOutcome(t *testing.T) {
	handler := setupJobEventHandler(t, testActionFixture("test-action"))

	handler.HandleJobEvent(&contracts.JobStatusChange{
		TaskID:    "task-123",
		Name:      "test-job-1",
		JobType:   "test-action",
		NewStatus: kube.JobFailedInit,
		NewReason: "InitContainerError",
	})

	exec := getExecution(t, handler, "test-job-1")

	assert.Equal(t, actionv1.ExecutionInProgress, exec.Status.State)
	assert.Nil(t, exec.Status.Outcome)
}

// TestHandleJobEvent_FailedCreateDoesNotFixOutcome checks that FailedCreate
// does not record the result: the Job may create the pod later.
func TestHandleJobEvent_FailedCreateDoesNotFixOutcome(t *testing.T) {
	handler := setupJobEventHandler(t, testActionFixture("test-action"))

	handler.HandleJobEvent(&contracts.JobStatusChange{
		TaskID:    "task-123",
		Name:      "test-job-1",
		JobType:   "test-action",
		NewStatus: kube.JobFailedCreate,
		NewReason: "ServiceAccountNotFound",
	})

	exec := getExecution(t, handler, "test-job-1")

	assert.Equal(t, actionv1.ExecutionInProgress, exec.Status.State)
	assert.Nil(t, exec.Status.Outcome)
}

// TestHandleJobEvent_ResultIsStickyAgainstLifecycleEvents checks the immutability of the result:
// after the outcome is recorded (`outcome != nil`) a lifecycle Job deletion event does not overwrite it.
func TestHandleJobEvent_ResultIsStickyAgainstLifecycleEvents(t *testing.T) {
	handler := setupJobEventHandler(t, testActionFixture("test-action"))

	handler.HandleJobEvent(&contracts.JobStatusChange{
		TaskID:    "task-123",
		Name:      "test-job-1",
		JobType:   "test-action",
		NewStatus: kube.JobSucceeded,
	})

	handler.HandleJobEvent(&contracts.JobStatusChange{
		TaskID:    "task-123",
		Name:      "test-job-1",
		JobType:   "test-action",
		NewStatus: kube.JobDeletedTTL,
	})

	exec := getExecution(t, handler, "test-job-1")

	assert.Equal(t, actionv1.ExecutionSucceeded, exec.Status.State, "the result is not overwritten by a lifecycle event")
	require.NotNil(t, exec.Status.Outcome, "the result always comes with the passport")
	assert.Nil(t, exec.Status.DeletedAt, "there was no disappearance: the Job was deleted after the result")
}

// TestHandleJobEvent_DeletedJobWithOutcomeDoesNotCountOutcomeLoss checks that a Deleted event
// for a record with an already fixed outcome does not increment
// kretto_actionexecutions_unknown_total{reason="event_deleted"}: deleting a finished Job
// (CronJob history cleanup, manual deletion) does not lose the outcome. The counter means
// "outcome loss", it drives a critical alert, and growth on normal operation makes the alert
// useless.
func TestHandleJobEvent_DeletedJobWithOutcomeDoesNotCountOutcomeLoss(t *testing.T) {
	handler := setupJobEventHandler(t, testActionFixture("test-action"))
	metrics := testutil_observability.NewTestMetrics(t)
	handler.metrics = metrics

	handler.HandleJobEvent(&contracts.JobStatusChange{
		TaskID:    "task-123",
		Name:      "test-job-1",
		JobType:   "test-action",
		NewStatus: kube.JobSucceeded,
	})

	// The finished Job was deleted (CronJob history cleanup, manual deletion, watchdog)
	handler.HandleJobEvent(&contracts.JobStatusChange{
		EventType: contracts.EventTypeDelete,
		TaskID:    "task-123",
		Name:      "test-job-1",
		JobType:   "test-action",
		NewStatus: kube.JobDeleted,
	})

	assert.Zero(t, promtest.ToFloat64(metrics.ActionExecutionUnknown.WithLabelValues("event_deleted")),
		"outcome is fixed — no outcome loss, the counter does not grow")

	exec := getExecution(t, handler, "test-job-1")
	assert.Equal(t, actionv1.ExecutionSucceeded, exec.Status.State, "state and outcome do not change")
	require.NotNil(t, exec.Status.Outcome)
	assert.Nil(t, exec.Status.DeletedAt, "no loss: the Job was deleted after the outcome")
}

// TestHandleJobEvent_DeletedJobWithoutOutcomeCountsOutcomeLoss checks the opposite side: the
// Job was deleted before a terminal state — the record without an outcome moves to Unknown with
// deletedAt and the outcome loss counter grows.
func TestHandleJobEvent_DeletedJobWithoutOutcomeCountsOutcomeLoss(t *testing.T) {
	exec := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{Name: "test-job-2"},
		Spec: actionv1.ActionExecutionSpec{
			ID:        "task-456",
			JobName:   "test-job-2",
			ParentRef: corev1.LocalObjectReference{Name: "test-action"},
		},
		Status: actionv1.ActionExecutionStatus{State: actionv1.ExecutionInProgress},
	}

	handler := setupJobEventHandler(t, testActionFixture("test-action"), exec)
	metrics := testutil_observability.NewTestMetrics(t)
	handler.metrics = metrics

	handler.HandleJobEvent(&contracts.JobStatusChange{
		EventType: contracts.EventTypeDelete,
		TaskID:    "task-456",
		Name:      "test-job-2",
		JobType:   "test-action",
		NewStatus: kube.JobDeleted,
	})

	assert.Equal(t, 1.0, promtest.ToFloat64(metrics.ActionExecutionUnknown.WithLabelValues("event_deleted")),
		"Job deleted before terminal state — outcome is lost, the counter grows")

	stored := getExecution(t, handler, "test-job-2")
	assert.Equal(t, actionv1.ExecutionUnknown, stored.Status.State)
	assert.NotNil(t, stored.Status.DeletedAt, "deletedAt is set together with Unknown")
	assert.Nil(t, stored.Status.Outcome)
}
