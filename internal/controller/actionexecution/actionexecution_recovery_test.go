package actionexecution

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
)

// This file contains characterization tests for self-recovery after a restart.
// They pin the EXPECTED (desired) behavior

// TestReconcile_RestoresTerminalStateFromSucceededJob checks that at startup
// Reconcile restores the terminal status of the ActionExecution from the actual
// Job state (JobComplete), after which the webhook delivery is initialized.
func TestReconcile_RestoresTerminalStateFromSucceededJob(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionInProgress, nil)

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: ae.Spec.JobName,
		},
		Status: batchv1.JobStatus{
			StartTime:      &metav1.Time{Time: time.Now().Add(-5 * time.Minute)},
			CompletionTime: &metav1.Time{Time: time.Now().Add(-1 * time.Minute)},
			Succeeded:      1,
			Conditions: []batchv1.JobCondition{
				{
					Type:   batchv1.JobComplete,
					Status: corev1.ConditionTrue,
				},
			},
		},
	}

	reconciler, _, _ := setupTestReconciler(t, action, ae, job)

	_, err := reconciler.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)

	updated := &actionv1.ActionExecution{}
	err = reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: ae.Namespace,
	}, updated)
	require.NoError(t, err)

	assert.Equal(t, actionv1.ExecutionSucceeded, updated.Status.State, "the terminal status must be restored from the Job")
	require.NotNil(t, updated.Status.Outcome, "the result must be recorded on recovery")
	require.NotNil(t, updated.Status.Outcome.FinishedAt, "the completion time is taken from the Job completionTime")
	assert.Equal(t, job.Status.CompletionTime.Unix(), updated.Status.Outcome.FinishedAt.Unix())
	require.NotNil(t, updated.Status.Outcome.Duration)
	assert.InDelta(t, (4 * time.Minute).Seconds(), updated.Status.Outcome.Duration.Duration.Seconds(), 1.0,
		"the result duration = completionTime - startTime")
	require.NotNil(t, updated.Status.Delivery, "the webhook delivery must be initialized")
	assert.Equal(t, actionv1.DeliveryStatePending, updated.Status.Delivery.State)

	drainStartupEvents(reconciler.startupEvents)
}

// TestReconcile_RestoresTerminalStateFromFailedJob checks recovery of the
// terminal state Failed from the Job (JobFailed).
func TestReconcile_RestoresTerminalStateFromFailedJob(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
	}

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionInProgress, nil)

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: ae.Spec.JobName,
		},
		Spec: batchv1.JobSpec{
			BackoffLimit: ptr.To[int32](0),
		},
		Status: batchv1.JobStatus{
			StartTime: &metav1.Time{Time: time.Now().Add(-5 * time.Minute)},
			Failed:    1,
			Conditions: []batchv1.JobCondition{
				{
					Type:   batchv1.JobFailed,
					Status: corev1.ConditionTrue,
				},
			},
		},
	}

	reconciler, _, _ := setupTestReconciler(t, action, ae, job)

	_, err := reconciler.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)

	updated := &actionv1.ActionExecution{}
	err = reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: ae.Namespace,
	}, updated)
	require.NoError(t, err)

	assert.Equal(t, actionv1.ExecutionFailed, updated.Status.State,
		"the terminal status Failed must be restored from the Job")
	require.NotNil(t, updated.Status.Outcome, "an exhausted backoffLimit records the result on recovery")
}

// TestReconcile_DoesNotDeleteExecutionBeforeDelivery checks that an ActionExecution
// overdue by MaxAge is not deleted before the webhook delivery finishes.
func TestReconcile_DoesNotDeleteExecutionBeforeDelivery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)
	action.Spec.Params.TTL = actionv1.TTLConfig{
		MaxAge: actionv1.Duration{Duration: 1 * time.Minute},
	}

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, nil)
	ae.CreationTimestamp = metav1.NewTime(time.Now().Add(-10 * time.Minute))

	reconciler, _, _ := setupTestReconciler(t, action, ae)

	_, err := reconciler.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)

	updated := &actionv1.ActionExecution{}
	err = reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: ae.Namespace,
	}, updated)
	require.NoError(t, err, "the execution must not be deleted before the webhook delivery finishes")
	require.NotNil(t, updated.Status.Delivery, "the webhook delivery must be initialized")
	assert.Equal(t, actionv1.DeliveryStatePending, updated.Status.Delivery.State)

	drainStartupEvents(reconciler.startupEvents)
}

// TestReconcile_JobAlreadyDeleted checks that when the Job is absent in the cluster
// the ActionExecution is marked as "result unknown" (Unknown + deletedAt),
// not as a deleted Job: the Job could disappear before the terminal event.
func TestReconcile_JobAlreadyDeleted(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
	}

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionInProgress, nil)

	reconciler, _, _ := setupTestReconciler(t, action, ae)

	_, err := reconciler.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)

	updated := &actionv1.ActionExecution{}
	err = reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: ae.Namespace,
	}, updated)
	require.NoError(t, err)

	assert.Equal(t, actionv1.ExecutionUnknown, updated.Status.State,
		"a vanished Job means \"result unknown\", not \"Job deleted\"")
	assert.NotNil(t, updated.Status.DeletedAt, "the time the missing Job was detected is recorded")
	assert.Nil(t, updated.Status.Outcome, "the result is unknown: the Job was deleted before the terminal event")
}

func reconcileRequest(ae *actionv1.ActionExecution) ctrl.Request {
	return ctrl.Request{
		NamespacedName: types.NamespacedName{
			Name:      ae.Name,
			Namespace: ae.Namespace,
		},
	}
}

// TestEnqueueAllActionExecutions_AsyncEnqueueDeliversAll checks that at startup
// with more records than the channel buffer, enqueue does not block the caller,
// while all events are guaranteed to reach the reconcile queue.
func TestEnqueueAllActionExecutions_AsyncEnqueueDeliversAll(t *testing.T) {
	const total = 300 // more than the test channel buffer (100)

	objects := make([]runtime.Object, 0, total)
	for i := 0; i < total; i++ {
		objects = append(objects, &actionv1.ActionExecution{
			ObjectMeta: metav1.ObjectMeta{
				Name: fmt.Sprintf("exec-%03d", i),
			},
			Spec: actionv1.ActionExecutionSpec{
				ParentRef: corev1.LocalObjectReference{Name: "test-action"},
			},
		})
	}

	reconciler, _, _ := setupTestReconciler(t, objects...)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- reconciler.EnqueueAllActionExecutions(ctx)
	}()

	// In parallel, drain all events from the channel, imitating a consumer.
	enqueued := make(map[string]bool, total)
	for i := 0; i < total; i++ {
		select {
		case evt := <-reconciler.startupEvents:
			enqueued[evt.Object.GetName()] = true

		case <-ctx.Done():
			t.Fatalf("timeout: only %d of %d events received", i, total)
		}
	}

	require.NoError(t, <-done, "EnqueueAllActionExecutions must finish without an error")
	assert.Len(t, enqueued, total, "all ActionExecutions must reach the queue")
}

// TestReconcile_DoesNotTouchFixedOutcome checks that a recorded result
// is not overwritten during state recovery from the Job.
func TestReconcile_DoesNotTouchFixedOutcome(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
	}

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, nil)
	ae.Status.Outcome = &actionv1.ExecutionOutcome{
		Duration: &actionv1.Duration{Duration: 42 * time.Second},
	}

	// The Job in the cluster looks different (e.g. the name was reused) — the result is not changed
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: ae.Spec.JobName,
		},
		Spec: batchv1.JobSpec{
			BackoffLimit: ptr.To[int32](0),
		},
		Status: batchv1.JobStatus{
			StartTime: &metav1.Time{Time: time.Now().Add(-5 * time.Minute)},
			Failed:    1,
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobFailed, Status: corev1.ConditionTrue},
			},
		},
	}

	reconciler, _, _ := setupTestReconciler(t, action, ae, job)

	_, err := reconciler.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)

	updated := &actionv1.ActionExecution{}
	err = reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: ae.Namespace,
	}, updated)
	require.NoError(t, err)

	assert.Equal(t, actionv1.ExecutionSucceeded, updated.Status.State, "a recorded result is immutable")
	require.NotNil(t, updated.Status.Outcome)
	require.NotNil(t, updated.Status.Outcome.Duration)
	assert.Equal(t, 42*time.Second, updated.Status.Outcome.Duration.Duration)
}

// TestReconcile_NonFinalFailedDoesNotFixOutcome checks that a non-final Failed with remaining
// retry budget does not record the result during recovery from the Job.
func TestReconcile_NonFinalFailedDoesNotFixOutcome(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
	}

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionInProgress, nil)

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: ae.Spec.JobName,
		},
		Spec: batchv1.JobSpec{
			BackoffLimit: ptr.To[int32](3),
		},
		Status: batchv1.JobStatus{
			StartTime: &metav1.Time{Time: time.Now().Add(-5 * time.Minute)},
			Failed:    1,
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobFailed, Status: corev1.ConditionTrue},
			},
		},
	}

	reconciler, _, _ := setupTestReconciler(t, action, ae, job)

	_, err := reconciler.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)

	updated := &actionv1.ActionExecution{}
	err = reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: ae.Namespace,
	}, updated)
	require.NoError(t, err)

	assert.Equal(t, actionv1.ExecutionInProgress, updated.Status.State,
		"a non-final Failed does not change the outcome: there is no result yet")
	assert.Nil(t, updated.Status.Outcome, "the result is not recorded while a retry is possible")
}

// TestSyncStateFromJob_JobMissingCountsOutcomeLossOnlyWithoutOutcome checks the outcome loss
// counter on the reconcile path (reason="job_missing"): the Job was deleted before a terminal
// state — the record without an outcome moves to Unknown and the counter grows; a record with an
// already fixed outcome (even if it appeared in the fresh copy after the read) stays untouched
// and the counter is not incremented.
func TestSyncStateFromJob_JobMissingCountsOutcomeLossOnlyWithoutOutcome(t *testing.T) {
	missingJob := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{Name: "lost-job"},
		Spec: actionv1.ActionExecutionSpec{
			ID:        "lost-job",
			JobName:   "lost-job",
			ParentRef: corev1.LocalObjectReference{Name: "test-action"},
		},
		Status: actionv1.ActionExecutionStatus{State: actionv1.ExecutionInProgress},
	}

	withOutcome := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{Name: "kept-job"},
		Spec: actionv1.ActionExecutionSpec{
			ID:        "kept-job",
			JobName:   "kept-job",
			ParentRef: corev1.LocalObjectReference{Name: "test-action"},
		},
		Status: actionv1.ActionExecutionStatus{
			State: actionv1.ExecutionSucceeded,
			Outcome: &actionv1.ExecutionOutcome{
				FinishedAt: &metav1.Time{Time: time.Now().Add(-time.Minute)},
			},
		},
	}

	r, _, _ := setupTestReconciler(t, missingJob, withOutcome)
	metrics := testutil_observability.NewTestMetrics(t)
	r.Metrics = metrics

	// Job deleted before a terminal state — outcome loss
	require.NoError(t, r.syncStateFromJob(context.Background(), missingJob))
	assert.Equal(t, 1.0, promtest.ToFloat64(metrics.ActionExecutionUnknown.WithLabelValues("job_missing")),
		"Job deleted before terminal state — outcome is lost, the counter grows")

	stored := &actionv1.ActionExecution{}
	require.NoError(t, r.APIClient.Get(context.Background(), types.NamespacedName{
		Name:      "lost-job",
		Namespace: conf.Config.Kubernetes.Namespace,
	}, stored))
	assert.Equal(t, actionv1.ExecutionUnknown, stored.Status.State)
	assert.NotNil(t, stored.Status.DeletedAt)

	// The fresh copy already has an outcome while reconcile got a stale copy without one: no loss
	stale := withOutcome.DeepCopy()
	stale.Status.Outcome = nil
	stale.Status.State = actionv1.ExecutionInProgress

	require.NoError(t, r.syncStateFromJob(context.Background(), stale))
	assert.Equal(t, 1.0, promtest.ToFloat64(metrics.ActionExecutionUnknown.WithLabelValues("job_missing")),
		"outcome is fixed — outcome loss is not counted")
}
