package actionexecution

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
)

// testStatusConflict — a version conflict as the apiserver would return it for a stale resourceVersion
func testStatusConflict(name string) error {
	return apierrors.NewConflict(schema.GroupResource{Group: "kretto.io", Resource: "actionexecutions"}, name, errors.New("the object has been modified"))
}

// TestReconcile_PropagatesStatusConflict — a version conflict in syncStateFromJob is not returned as an error and does not
// need its own timer: a concurrent writer updated the record, its event will restart the pass, while the regular record
// schedule remains the safety net (for an unresolved one — unresolvedRecheckInterval).
//
// Route: Reconcile -> syncStateFromJob (terminal Job) -> Patch (conflict, retries exhausted) ->
//
//	neither error nor pass interruption: RequeueAfter = regular schedule
func TestReconcile_PropagatesStatusConflict(t *testing.T) {
	started := metav1.NewTime(time.Now().Add(-time.Minute))

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "ae-1"},
		Status: batchv1.JobStatus{
			StartTime: &started,
			Succeeded: 1,
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
			},
		},
	}

	r := setupTestReconcilerWithInterceptors(t, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			return testStatusConflict(obj.GetName())
		},
	}, throttleTestExecution("ae-1"), job)

	result, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      "ae-1",
	}})

	require.NoError(t, err, "a conflict is not a failure: the error must not go to controller-runtime")
	assert.Equal(t, unresolvedRecheckInterval, result.RequeueAfter,
		"the regular recheck of an unresolved record remains the safety net, not a separate timer")
}

// TestJobEventHandler_RetryPatchKeepsEventOnConflict — an event must not be lost due to a conflict:
// the record is re-read, the mutation is applied to the fresh copy, the execution outcome is recorded.
//
// Route: applyStatus (aestatus.Apply) -> Patch (conflict) -> re-read -> Patch (ok) -> outcome recorded
func TestJobEventHandler_RetryPatchKeepsEventOnConflict(t *testing.T) {
	var patches int32

	r := setupTestReconcilerWithInterceptors(t, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if atomic.AddInt32(&patches, 1) == 1 {
				return testStatusConflict(obj.GetName())
			}

			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	}, throttleTestExecution("ae-1"))

	h := NewJobEventHandler(r.Client, r.APIClient, testutil.NewTestLogger(t), nil)

	event := &contracts.JobStatusChange{
		Name:      "ae-1",
		JobType:   "test-action",
		EventType: "update",
		NewStatus: contracts.JobSucceeded,
		StartTime: time.Now().Add(-time.Minute),
		Duration:  time.Minute,
	}

	key := types.NamespacedName{Namespace: conf.Config.Kubernetes.Namespace, Name: "ae-1"}

	exec := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
	}

	_, applyErr := h.applyStatus(context.Background(), exec, false, event, actionv1.ExecutionSucceeded, true)
	require.NoError(t, applyErr)

	got := &actionv1.ActionExecution{}
	require.NoError(t, r.Client.Get(context.Background(), key, got))

	require.NotNil(t, got.Status.Outcome, "the execution outcome must not be lost on a conflict")
	assert.Equal(t, actionv1.ExecutionSucceeded, got.Status.State)
	assert.Equal(t, int32(2), atomic.LoadInt32(&patches), "a conflict must lead to a repeated write")
}

// TestReconcile_SyncStateFromJob_RetriesOnConflict — guard: reconcile.state produces 18 % of conflicts
// under load. A conflict must not be propagated (that means a full requeue + a second Job-GET): the record
// is re-read and the patch is retried, and the state is recorded anyway.
//
// Route: Reconcile -> syncStateFromJob (terminal Job) -> Patch (conflict) -> re-read -> Patch (ok)
func TestReconcile_SyncStateFromJob_RetriesOnConflict(t *testing.T) {
	var patches int32

	started := metav1.NewTime(time.Now().Add(-time.Minute))

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "ae-1"},
		Status: batchv1.JobStatus{
			StartTime: &started,
			Succeeded: 1,
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
			},
		},
	}

	r := setupTestReconcilerWithInterceptors(t, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if atomic.AddInt32(&patches, 1) == 1 {
				return testStatusConflict(obj.GetName())
			}

			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	}, throttleTestExecution("ae-1"), job)

	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      "ae-1",
	}})
	require.NoError(t, err, "a conflict must be survived by a retry, not by a reconcile error")

	got := &actionv1.ActionExecution{}
	require.NoError(t, r.Client.Get(context.Background(), types.NamespacedName{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      "ae-1",
	}, got))

	assert.Equal(t, actionv1.ExecutionSucceeded, got.Status.State)
	require.NotNil(t, got.Status.Outcome, "the outcome must be recorded after the retry")
	assert.Equal(t, int32(2), atomic.LoadInt32(&patches), "a conflict must lead to a repeated write")
}

// TestRestoreAttemptNumber_RetriesOnConflict — guard: reconcile.attempt — 60 % of conflicts
// (the most frequent path). The attempt number must be written even on a conflict: the path re-reads the record
// and retries the patch instead of failing reconcile.
//
// Route: restoreAttemptNumber -> Patch (conflict) -> re-read -> Patch (ok)
func TestRestoreAttemptNumber_RetriesOnConflict(t *testing.T) {
	var patches int32

	r := setupTestReconcilerWithInterceptors(t, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if atomic.AddInt32(&patches, 1) == 1 {
				return testStatusConflict(obj.GetName())
			}

			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	}, throttleTestExecution("ae-1"))

	exec := &actionv1.ActionExecution{}
	require.NoError(t, r.Client.Get(context.Background(), types.NamespacedName{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      "ae-1",
	}, exec))

	require.NoError(t, r.restoreAttemptNumber(context.Background(), exec, 2))

	got := &actionv1.ActionExecution{}
	require.NoError(t, r.Client.Get(context.Background(), types.NamespacedName{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      "ae-1",
	}, got))

	require.NotNil(t, got.Status.AttemptNumber, "the attempt number must be written")
	assert.Equal(t, int32(2), *got.Status.AttemptNumber)
	assert.Equal(t, int32(2), atomic.LoadInt32(&patches))
}

// TestRestoreAttemptNumber_SkipsWhenAlreadySet — guard: "advancing" the attempt number is
// the worker's domain (it writes the field on every event). Reconcile fills it only when the field is empty:
// otherwise the duplicate write is guaranteed to conflict with the worker (60 % of all 409s, 121 Reconciler errors).
//
// Route: restoreAttemptNumber (AttemptNumber already set) -> no Patch
func TestRestoreAttemptNumber_SkipsWhenAlreadySet(t *testing.T) {
	var patches int32

	r := setupTestReconcilerWithInterceptors(t, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			atomic.AddInt32(&patches, 1)

			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	}, throttleTestExecution("ae-1"))

	exec := &actionv1.ActionExecution{}
	require.NoError(t, r.Client.Get(context.Background(), types.NamespacedName{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      "ae-1",
	}, exec))
	exec.Status.AttemptNumber = ptr.To(int32(1))

	require.NoError(t, r.restoreAttemptNumber(context.Background(), exec, 2))

	got := &actionv1.ActionExecution{}
	require.NoError(t, r.Client.Get(context.Background(), types.NamespacedName{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      "ae-1",
	}, got))

	assert.Zero(t, atomic.LoadInt32(&patches), "a filled attempt number is not overwritten")
	assert.Nil(t, got.Status.AttemptNumber, "in storage the field stayed empty — there was nothing to write")
}

// TestRestoreAttemptNumber_DoesNotOverwriteFreshWorkerValue — the ownership check looks at the FRESH
// copy, not at the one the call holds: the worker could have written the attempt number between read and patch.
// Route: restoreAttemptNumber -> Apply reads the fresh copy -> field is taken by the worker -> skip
func TestRestoreAttemptNumber_DoesNotOverwriteFreshWorkerValue(t *testing.T) {
	var patches int32

	fixture := throttleTestExecution("ae-1")
	fixture.Status.AttemptNumber = ptr.To(int32(3))

	r := setupTestReconcilerWithInterceptors(t, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			atomic.AddInt32(&patches, 1)

			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	}, fixture)

	stale := &actionv1.ActionExecution{}
	require.NoError(t, r.Client.Get(context.Background(), types.NamespacedName{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      "ae-1",
	}, stale))

	// "reconcile read the record before the worker wrote the attempt number"
	stale.Status.AttemptNumber = nil

	require.NoError(t, r.restoreAttemptNumber(context.Background(), stale, 1))

	assert.Zero(t, atomic.LoadInt32(&patches), "the worker's attempt number is not overwritten")

	stored := &actionv1.ActionExecution{}
	require.NoError(t, r.Client.Get(context.Background(), types.NamespacedName{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      "ae-1",
	}, stored))

	require.NotNil(t, stored.Status.AttemptNumber)
	assert.Equal(t, int32(3), *stored.Status.AttemptNumber)
}

// TestRestoreAttemptNumber_ConflictDoesNotFail — guard: a conflict on this field must not turn
// into a reconcile error (full requeue + second Job-GET + log noise): the number is diagnostics, the next event
// or the scheduled pass will update it.
//
// Route: restoreAttemptNumber -> Patch (always conflict) -> nil error, retries exhausted
func TestRestoreAttemptNumber_ConflictDoesNotFail(t *testing.T) {
	var patches int32

	r := setupTestReconcilerWithInterceptors(t, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			atomic.AddInt32(&patches, 1)

			return testStatusConflict(obj.GetName())
		},
	}, throttleTestExecution("ae-1"))

	exec := &actionv1.ActionExecution{}
	require.NoError(t, r.Client.Get(context.Background(), types.NamespacedName{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      "ae-1",
	}, exec))

	require.NoError(t, r.restoreAttemptNumber(context.Background(), exec, 2),
		"an exhausted conflict on attemptNumber is not returned as an error")
	assert.GreaterOrEqual(t, atomic.LoadInt32(&patches), int32(2), "there was a retry anyway")
}

// TestJobEventHandler_CreatePathRetriesStatusPatch — guard: the create path (writing the status right
// after Create) was not retried at all — 41 of 600 AEs lost their initial status until the next event.
//
// Route: handleEvent (no record) -> Create -> Patch (conflict) -> re-read -> Patch (ok) -> state recorded
func TestJobEventHandler_CreatePathRetriesStatusPatch(t *testing.T) {
	var patches int32

	r := setupTestReconcilerWithInterceptors(t, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if atomic.AddInt32(&patches, 1) == 1 {
				return testStatusConflict(obj.GetName())
			}

			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	}, testActionFixture("test-action"))

	h := NewJobEventHandler(r.Client, r.APIClient, testutil.NewTestLogger(t), nil)

	h.handleEvent(&contracts.JobStatusChange{
		Name:      "ae-new",
		JobType:   "test-action",
		EventType: "update",
		NewStatus: contracts.JobSucceeded,
		StartTime: time.Now().Add(-time.Minute),
		Duration:  time.Minute,
	})

	got := &actionv1.ActionExecution{}
	require.NoError(t, r.Client.Get(context.Background(), types.NamespacedName{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      "ae-new",
	}, got))

	assert.Equal(t, actionv1.ExecutionSucceeded, got.Status.State,
		"the initial status must not be lost due to a conflict right after Create")
	assert.Equal(t, int32(2), atomic.LoadInt32(&patches), "the create path must retry the write")
}
