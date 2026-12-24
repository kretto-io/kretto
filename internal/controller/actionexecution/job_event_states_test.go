package actionexecution

// AE contract tests (final model): `status.state` is the execution OUTCOME
// (`InProgress`/`Succeeded`/`Failed`/`FailedDeadline`/`Unknown`), not a projection of Job phases.
// Two things are checked here:
//   - Job phases do not lose the execution record (previously `executionStateForEvent` returned `ok=false`,
//     the event was dropped entirely, and if it was the first status, ActionExecution was not created at all),
//     but they are not passed off as a result either — the outcome stays `InProgress`;
//   - `Failed` records the result only with an exhausted retry budget (`isFinalFailedJob`).
//
// The rest is in `job_event_handler_test.go` (deletion without a result → `Unknown` + `deletedAt`,
// immutability of a recorded result).

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	kube "github.com/kretto-io/kretto/kubernetes"
)

// fetchJobExecution reads the ActionExecution created by the Job event handler.
func fetchJobExecution(t *testing.T, handler *JobEventHandler, name string) *actionv1.ActionExecution {
	t.Helper()

	exec := &actionv1.ActionExecution{}
	require.NoError(t, handler.client.Get(context.Background(), types.NamespacedName{
		Name:      name,
		Namespace: conf.Config.Kubernetes.Namespace,
	}, exec), "the execution record must exist")

	return exec
}

// TestHandleJobEvent_PhasesKeepInProgress checks that any Job phase creates (or updates) the
// execution record, but the outcome stays InProgress: "what is happening with the job" is looked up in the Job API, not in AE.
func TestHandleJobEvent_PhasesKeepInProgress(t *testing.T) {
	tests := []struct {
		name      string
		jobStatus contracts.JobStatus
	}{
		{"created", kube.JobCreated},
		{"pending", kube.JobPending},
		{"pending error", kube.JobPendingError},
		{"running init", kube.JobRunningInit},
		{"running", kube.JobRunning},
		{"completing", kube.JobCompleting},
		{"retrying", kube.JobRetrying},
		{"suspended", kube.JobSuspended},
		{"failed init", kube.JobFailedInit},
		{"failed create", kube.JobFailedCreate},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			action := &actionv1.Action{ObjectMeta: metav1.ObjectMeta{Name: "test-action"}}
			handler := setupJobEventHandler(t, action)

			jobName := "test-job-" + tc.name
			handler.HandleJobEvent(&contracts.JobStatusChange{
				TaskID:    "task-123",
				Name:      jobName,
				JobType:   "test-action",
				NewStatus: tc.jobStatus,
				StartTime: time.Now().Add(-time.Minute),
			})

			exec := fetchJobExecution(t, handler, jobName)
			assert.Equal(t, actionv1.ExecutionInProgress, exec.Status.State,
				"a Job phase is not passed off as a result")
			assert.Nil(t, exec.Status.Outcome, "there is no result yet")
			assert.Nil(t, exec.Status.DeletedAt, "there was no Job disappearance")
		})
	}
}

// TestHandleJobEvent_CronRunGetsJobNameAsID checks the invariant `spec.id == spec.jobName == metadata.name`:
// executions launched by a CronJob have no `job_id` label, so the Job name becomes the run key
// (for tasks the same value comes via the `job_id` label) — this way push, replay and poll work by one key.
func TestHandleJobEvent_CronRunGetsJobNameAsID(t *testing.T) {
	handler := setupJobEventHandler(t, testActionFixture("test-action"))

	const jobName = "cronjob-test-action-manual-1759999999"

	handler.HandleJobEvent(&contracts.JobStatusChange{
		TaskID:    "", // cron: TaskID comes from the job_id label, which a cron Job does not have
		Name:      jobName,
		JobType:   "test-action",
		NewStatus: kube.JobSucceeded,
		StartTime: time.Now().Add(-time.Minute),
	})

	exec := fetchJobExecution(t, handler, jobName)
	assert.Equal(t, jobName, exec.Spec.ID, "the cron run id = the Job name")
	assert.Equal(t, exec.Spec.ID, exec.Spec.JobName)
	assert.Equal(t, exec.Spec.ID, exec.Name)
}

// TestHandleJobEvent_FailedIsResultOnlyWhenFinal checks that `Failed` records the result only with
// an exhausted retry budget: before that the outcome stays InProgress (k8s will run a retry).
func TestHandleJobEvent_FailedIsResultOnlyWhenFinal(t *testing.T) {
	tests := []struct {
		name         string
		backoffLimit int32
		failedCount  int32
		expected     actionv1.ExecutionState
	}{
		{"retry budget left", 3, 1, actionv1.ExecutionInProgress},
		{"retry budget exactly used — k8s still retries", 3, 3, actionv1.ExecutionInProgress},
		{"retry budget exhausted", 3, 4, actionv1.ExecutionFailed},
		{"retries not allowed", 0, 1, actionv1.ExecutionFailed},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			backoffLimit := tc.backoffLimit
			handler := setupJobEventHandler(t,
				testActionFixture("test-action"),
				testJobWithBackoff("test-job-1", &backoffLimit, tc.failedCount),
			)

			handler.HandleJobEvent(&contracts.JobStatusChange{
				TaskID:      "task-123",
				Name:        "test-job-1",
				JobType:     "test-action",
				NewStatus:   kube.JobFailed,
				FailedCount: tc.failedCount,
				StartTime:   time.Now().Add(-time.Minute),
			})

			exec := fetchJobExecution(t, handler, "test-job-1")
			assert.Equal(t, tc.expected, exec.Status.State)

			if tc.expected == actionv1.ExecutionFailed {
				assert.NotNil(t, exec.Status.Outcome, "a result records the passport")
			} else {
				assert.Nil(t, exec.Status.Outcome, "there is no result yet")
			}
		})
	}
}

// TestHandleJobEvent_FailedInfraIsResult checks that an infra failure is recorded as an outcome:
// the Job did not start for an infrastructural reason, the result will not change anymore, so both
// the pull API and the webhook must see FailedInfra, not an eternal InProgress.
func TestHandleJobEvent_FailedInfraIsResult(t *testing.T) {
	action := &actionv1.Action{ObjectMeta: metav1.ObjectMeta{Name: "test-action"}}
	handler := setupJobEventHandler(t, action)

	handler.HandleJobEvent(&contracts.JobStatusChange{
		TaskID:     "task-123",
		Name:       "test-job-infra",
		JobType:    "test-action",
		NewStatus:  kube.JobFailedInfra,
		StartTime:  time.Now().Add(-2 * time.Minute),
		FinishedAt: time.Now().Add(-time.Minute),
		NewReason:  "ServiceAccountNotFound",
	})

	exec := fetchJobExecution(t, handler, "test-job-infra")

	assert.Equal(t, actionv1.ExecutionFailedInfra, exec.Status.State,
		"an infra failure is an outcome, not \"in progress\"")
	assert.Equal(t, "task-123", exec.Spec.ID)

	require.NotNil(t, exec.Status.Outcome, "the outcome is final: the webhook goes out without waiting for the Job")
	assert.Equal(t, "ServiceAccountNotFound", exec.Status.Outcome.Reason)
	require.NotNil(t, exec.Status.Outcome.FinishedAt)
	require.NotNil(t, exec.Status.Outcome.Duration)
	assert.InDelta(t, time.Minute.Seconds(), exec.Status.Outcome.Duration.Seconds(), 1)
	assert.Nil(t, exec.Status.DeletedAt, "the Job still exists — this is not Unknown")
}
