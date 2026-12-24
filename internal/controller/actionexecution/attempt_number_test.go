package actionexecution

// `attemptNumber` is the number of the attempt in which the execution finished (1-based), not
// "the next attempt" (`FailedCount + 1`). The value source is the Job state, because the counter
// `status.failed` in the event may lag behind (a failed pod is still in `uncountedTerminatedPods`).
// The number is caught up during reconciliation: from the Job state together with a terminal
// result, and through `restoreAttemptNumber` for an active Job.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	kube "github.com/kretto-io/kretto/kubernetes"
)

// jobFixture — a Job used to determine the final attempt number.
// uncountedFailed — the number of failed pods k8s has not counted in status.failed yet.
func jobFixture(name string, state contracts.JobStatus, backoff, failed, succeeded, uncountedFailed int32) *batchv1.Job {
	started := metav1.NewTime(time.Now().Add(-time.Minute))
	reason := "BackoffLimitExceeded"

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       batchv1.JobSpec{BackoffLimit: ptr.To(backoff)},
		Status: batchv1.JobStatus{
			StartTime: &started,
			Failed:    failed,
			Succeeded: succeeded,
		},
	}

	if uncountedFailed > 0 {
		job.Status.UncountedTerminatedPods = &batchv1.UncountedTerminatedPods{}
		for i := int32(0); i < uncountedFailed; i++ {
			job.Status.UncountedTerminatedPods.Failed = append(job.Status.UncountedTerminatedPods.Failed, types.UID(name+"-pod"))
		}
	}

	switch state {
	case kube.JobSucceeded:
		job.Status.CompletionTime = &started
		job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
	default:
		job.Status.Conditions = []batchv1.JobCondition{
			{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, Reason: reason, LastProbeTime: started},
			{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: reason, LastProbeTime: started},
		}
	}

	return job
}

// TestHandleJobEvent_AttemptNumberFromEvent checks that the attempt number on the final event
// is taken from the event (computed by the engine from the Job state), not from the lagging FailedCount.
// If the engine gave no number (0) — the former "current attempt" rule applies.
func TestHandleJobEvent_AttemptNumberFromEvent(t *testing.T) {
	tests := []struct {
		name        string
		jobStatus   contracts.JobStatus
		attempts    int32
		failedCount int32
		want        int32
	}{
		{name: "immediate failure: one attempt", jobStatus: kube.JobFailed, attempts: 1, failedCount: 0, want: 1},
		{name: "three attempts", jobStatus: kube.JobFailed, attempts: 3, failedCount: 2, want: 3},
		{name: "success after two failures", jobStatus: kube.JobSucceeded, attempts: 3, failedCount: 2, want: 3},
		{name: "the engine gave no number — the former rule", jobStatus: kube.JobFailed, attempts: 0, failedCount: 2, want: 3},
		// The counter has caught up: FailedCount+1 would give 4 and 2 respectively — the value must
		// come from the event, otherwise the attempt number is overstated by 1.
		{name: "counter caught up: three attempts", jobStatus: kube.JobFailed, attempts: 3, failedCount: 3, want: 3},
		{name: "counter caught up: one attempt", jobStatus: kube.JobFailed, attempts: 1, failedCount: 1, want: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			action := &actionv1.Action{ObjectMeta: metav1.ObjectMeta{Name: "test-action"}}
			job := jobFixture("test-job-attempts", tt.jobStatus, 0, 1, 0, 0)

			handler := setupJobEventHandler(t, action, job)

			handler.HandleJobEvent(&contracts.JobStatusChange{
				TaskID:      "task-attempts",
				Name:        job.Name,
				JobType:     action.Name,
				NewStatus:   tt.jobStatus,
				StartTime:   job.Status.StartTime.Time,
				FailedCount: tt.failedCount,
				Attempts:    tt.attempts,
			})

			exec := fetchJobExecution(t, handler, job.Name)
			require.NotNil(t, exec.Status.AttemptNumber)
			assert.Equal(t, tt.want, *exec.Status.AttemptNumber)
		})
	}
}

// TestReconcile_RestoresAttemptNumber checks restoring the attempt number from the Job when events
// never reached the service: for a terminal result — the one in which the Job finished; for an active one —
// the current one. An already recorded larger value is not decreased.
func TestReconcile_RestoresAttemptNumber(t *testing.T) {
	action := testAction("test-action", "", 3, 30)

	t.Run("result recorded: the number from finished pods", func(t *testing.T) {
		ae := testActionExecution("test-execution", action.Name, actionv1.ExecutionInProgress, nil)
		job := jobFixture(ae.Spec.JobName, kube.JobFailed, 2, 3, 0, 0)

		reconciler, _, _ := setupTestReconciler(t, action, ae, job)
		_, err := reconciler.Reconcile(context.Background(), reconcileRequest(ae))
		require.NoError(t, err)

		updated := &actionv1.ActionExecution{}
		require.NoError(t, reconciler.Get(context.Background(), types.NamespacedName{
			Name:      ae.Name,
			Namespace: ae.Namespace,
		}, updated))
		require.NotNil(t, updated.Status.Outcome, "the result must be restored")
		require.NotNil(t, updated.Status.AttemptNumber)
		assert.Equal(t, int32(3), *updated.Status.AttemptNumber)
	})

	t.Run("active Job: the current attempt", func(t *testing.T) {
		ae := testActionExecution("test-execution", action.Name, actionv1.ExecutionInProgress, nil)
		started := metav1.NewTime(time.Now().Add(-time.Minute))
		job := &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{Name: ae.Spec.JobName},
			Spec:       batchv1.JobSpec{BackoffLimit: ptr.To[int32](2)},
			Status: batchv1.JobStatus{
				StartTime: &started,
				Failed:    1,
				Active:    1,
				Ready:     ptr.To[int32](1),
			},
		}

		reconciler, _, _ := setupTestReconciler(t, action, ae, job)
		_, err := reconciler.Reconcile(context.Background(), reconcileRequest(ae))
		require.NoError(t, err)

		updated := &actionv1.ActionExecution{}
		require.NoError(t, reconciler.Get(context.Background(), types.NamespacedName{
			Name:      ae.Name,
			Namespace: ae.Namespace,
		}, updated))
		require.NotNil(t, updated.Status.AttemptNumber)
		assert.Equal(t, int32(2), *updated.Status.AttemptNumber, "the second attempt is running (one failure + an active pod)")
		assert.Nil(t, updated.Status.Outcome, "there is no result yet")
	})

	t.Run("does not decrease an already recorded value", func(t *testing.T) {
		ae := testActionExecution("test-execution", action.Name, actionv1.ExecutionInProgress, nil)
		ae.Status.AttemptNumber = ptr.To[int32](5)
		job := jobFixture(ae.Spec.JobName, kube.JobFailed, 2, 3, 0, 0)

		reconciler, _, _ := setupTestReconciler(t, action, ae, job)
		_, err := reconciler.Reconcile(context.Background(), reconcileRequest(ae))
		require.NoError(t, err)

		updated := &actionv1.ActionExecution{}
		require.NoError(t, reconciler.Get(context.Background(), types.NamespacedName{
			Name:      ae.Name,
			Namespace: ae.Namespace,
		}, updated))
		require.NotNil(t, updated.Status.AttemptNumber)
		assert.Equal(t, int32(5), *updated.Status.AttemptNumber)
	})
}

// TestReconcile_RestoreAttemptNumberWithoutJob checks that a missing Job (TTL) does not break reconcile
func TestReconcile_RestoreAttemptNumberWithoutJob(t *testing.T) {
	action := testAction("test-action", "", 3, 30)
	ae := testActionExecution("test-execution", action.Name, actionv1.ExecutionInProgress, nil)
	ae.Status.AttemptNumber = ptr.To[int32](1)

	reconciler, _, _ := setupTestReconciler(t, action, ae)
	_, err := reconciler.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)

	updated := &actionv1.ActionExecution{}
	require.NoError(t, reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: conf.Config.Kubernetes.Namespace,
	}, updated))
	require.NotNil(t, updated.Status.AttemptNumber)
	assert.Equal(t, int32(1), *updated.Status.AttemptNumber, "there is nothing to catch up — the value does not change")
}
