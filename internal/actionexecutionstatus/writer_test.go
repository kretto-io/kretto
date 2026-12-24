package actionexecutionstatus

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/testutil"
)

// countingReader counts direct reads: Apply must read the fresh copy through reader
// (in production — the manager APIReader, bypassing the cache).
type countingReader struct {
	client.Reader

	gets int32
}

func (r *countingReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	atomic.AddInt32(&r.gets, 1)

	return r.Reader.Get(ctx, key, obj, opts...)
}

// statusConflict — a version conflict as the apiserver would return it for a stale resourceVersion.
func statusConflict(name string) error {
	return apierrors.NewConflict(
		schema.GroupResource{Group: "kretto.io", Resource: "actionexecutions"},
		name,
		errors.New("the object has been modified"),
	)
}

// testExecution — a record with a non-empty status (an empty status is rejected by the schema).
func testExecution(name string) *actionv1.ActionExecution {
	return &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: actionv1.ActionExecutionStatus{
			State: actionv1.ExecutionInProgress,
			Delivery: &actionv1.DeliveryStatus{
				State:    actionv1.DeliveryStateFailed,
				Attempts: []actionv1.DeliveryAttempt{{AttemptNumber: 1, Error: "500"}},
			},
		},
	}
}

// testClient assembles a fake client with the status subresource and (optionally) conflict injection.
func testClient(t *testing.T, funcs interceptor.Funcs, objects ...client.Object) client.Client {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, actionv1.AddToScheme(scheme))
	require.NoError(t, clientgoscheme.AddToScheme(scheme))

	return testutil.NewFakeClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&actionv1.ActionExecution{}).
		WithObjects(objects...).
		WithInterceptorFuncs(funcs).
		Build()
}

// fetchExecution reads the stored record.
func fetchExecution(t *testing.T, cli client.Client, name string) *actionv1.ActionExecution {
	t.Helper()

	stored := &actionv1.ActionExecution{}
	require.NoError(t, cli.Get(context.Background(), client.ObjectKey{Name: name}, stored))

	return stored
}

// TestApply_WritesDeclaredField — the declared field is written by one patch with an optimistic lock,
// the read goes through reader (APIReader).
func TestApply_WritesDeclaredField(t *testing.T) {
	cli := testClient(t, interceptor.Funcs{}, testExecution("ae-1"))
	reader := &countingReader{Reader: cli}

	exec := &actionv1.ActionExecution{ObjectMeta: metav1.ObjectMeta{Name: "ae-1"}}

	changed, err := Apply(context.Background(), reader, cli, exec, Intent{
		Writer: WriterDeliveryInit,
		Mutate: func(exec *actionv1.ActionExecution) {
			exec.Status.Delivery = &actionv1.DeliveryStatus{
				State:    actionv1.DeliveryStatePending,
				Attempts: []actionv1.DeliveryAttempt{},
			}
		},
	})
	require.NoError(t, err)
	assert.True(t, changed)

	stored := fetchExecution(t, cli, "ae-1")
	require.NotNil(t, stored.Status.Delivery)
	assert.Equal(t, actionv1.DeliveryStatePending, stored.Status.Delivery.State)
	assert.Equal(t, int32(1), atomic.LoadInt32(&reader.gets), "the read goes through reader, once")
}

// TestApply_RejectsUndeclaredField — the mutation touched a field outside the declared set: an error before the write.
func TestApply_RejectsUndeclaredField(t *testing.T) {
	var patches int32

	cli := testClient(t, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			atomic.AddInt32(&patches, 1)

			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	}, testExecution("ae-1"))

	exec := &actionv1.ActionExecution{ObjectMeta: metav1.ObjectMeta{Name: "ae-1"}}

	changed, err := Apply(context.Background(), cli, cli, exec, Intent{
		Writer: WriterReconcileAttempt, // owns attemptNumber only
		Mutate: func(exec *actionv1.ActionExecution) {
			exec.Status.State = actionv1.ExecutionUnknown
		},
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrUndeclaredField)
	assert.False(t, changed)

	assert.Zero(t, atomic.LoadInt32(&patches), "the patch is not sent")
	assert.Equal(t, actionv1.ExecutionInProgress, fetchExecution(t, cli, "ae-1").Status.State)
}

// TestApply_SkipsNoOpPatch — an empty merge patch is not sent.
func TestApply_SkipsNoOpPatch(t *testing.T) {
	var patches int32

	cli := testClient(t, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			atomic.AddInt32(&patches, 1)

			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	}, testExecution("ae-1"))

	exec := &actionv1.ActionExecution{ObjectMeta: metav1.ObjectMeta{Name: "ae-1"}}

	changed, err := Apply(context.Background(), cli, cli, exec, Intent{
		Writer: WriterReconcileState,
		Mutate: func(*actionv1.ActionExecution) {},
	})
	require.NoError(t, err)
	assert.False(t, changed)
	assert.Zero(t, atomic.LoadInt32(&patches))
}

// TestApply_RetriesOnConflict — a conflict is re-read (bypassing the cache) and the patch is retried,
// the mutation is applied to the fresh copy.
func TestApply_RetriesOnConflict(t *testing.T) {
	var patches int32

	cli := testClient(t, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if atomic.AddInt32(&patches, 1) == 1 {
				return statusConflict(obj.GetName())
			}

			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	}, testExecution("ae-1"))

	reader := &countingReader{Reader: cli}

	exec := &actionv1.ActionExecution{ObjectMeta: metav1.ObjectMeta{Name: "ae-1"}}

	changed, err := Apply(context.Background(), reader, cli, exec, Intent{
		Writer: WriterReconcileState,
		Mutate: func(exec *actionv1.ActionExecution) {
			exec.Status.State = actionv1.ExecutionSucceeded
		},
	})
	require.NoError(t, err)
	assert.True(t, changed)

	assert.Equal(t, int32(2), atomic.LoadInt32(&patches), "a conflict must lead to a repeated write")
	assert.Equal(t, int32(2), atomic.LoadInt32(&reader.gets), "the retry must re-read the record directly")

	assert.Equal(t, actionv1.ExecutionSucceeded, fetchExecution(t, cli, "ae-1").Status.State)
}

// TestApply_ConflictExhausted — retries exhausted: ErrConflict goes out (and it remains
// a K8s conflict), the record is unchanged, and exec is re-read to plan the next pass.
func TestApply_ConflictExhausted(t *testing.T) {
	var patches int32

	cli := testClient(t, interceptor.Funcs{
		SubResourcePatch: func(_ context.Context, _ client.Client, _ string, obj client.Object, _ client.Patch, _ ...client.SubResourcePatchOption) error {
			atomic.AddInt32(&patches, 1)

			return statusConflict(obj.GetName())
		},
	}, testExecution("ae-1"))

	exec := &actionv1.ActionExecution{ObjectMeta: metav1.ObjectMeta{Name: "ae-1"}}

	changed, err := Apply(context.Background(), cli, cli, exec, Intent{
		Writer: WriterReconcileAttempt,
		Mutate: func(exec *actionv1.ActionExecution) {
			attempt := int32(3)
			exec.Status.AttemptNumber = &attempt
		},
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrConflict)
	assert.True(t, apierrors.IsConflict(err))
	assert.False(t, changed)

	assert.Equal(t, int32(retry.DefaultRetry.Steps), atomic.LoadInt32(&patches))
	assert.Nil(t, fetchExecution(t, cli, "ae-1").Status.AttemptNumber, "an unapplied patch does not change the record")
	assert.Equal(t, "ae-1", exec.Name)
	assert.NotEmpty(t, exec.ResourceVersion, "after retries are exhausted exec is re-read")
}

// TestApply_HasBaseSkipsFirstRead — the caller already holds the current version (create path/delivery):
// the first patch goes without an extra GET.
func TestApply_HasBaseSkipsFirstRead(t *testing.T) {
	cli := testClient(t, interceptor.Funcs{}, testExecution("ae-1"))

	exec := &actionv1.ActionExecution{ObjectMeta: metav1.ObjectMeta{Name: "ae-1"}}
	require.NoError(t, cli.Get(context.Background(), client.ObjectKey{Name: "ae-1"}, exec))

	reader := &countingReader{Reader: cli}

	changed, err := Apply(context.Background(), reader, cli, exec, Intent{
		Writer:  WriterDeliveryAttempt,
		HasBase: true,
		Mutate: func(exec *actionv1.ActionExecution) {
			exec.Status.Delivery.Attempts = append(exec.Status.Delivery.Attempts, actionv1.DeliveryAttempt{AttemptNumber: 2})
		},
	})
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Zero(t, atomic.LoadInt32(&reader.gets), "the version is already read by the caller — no GET needed")
	require.Len(t, fetchExecution(t, cli, "ae-1").Status.Delivery.Attempts, 2)
}

// TestApply_UnknownWriter — a write path outside the ownership matrix is rejected (fail closed).
func TestApply_UnknownWriter(t *testing.T) {
	cli := testClient(t, interceptor.Funcs{}, testExecution("ae-1"))

	exec := &actionv1.ActionExecution{ObjectMeta: metav1.ObjectMeta{Name: "ae-1"}}

	_, err := Apply(context.Background(), cli, cli, exec, Intent{
		Writer: Writer("not-declared"),
		Mutate: func(*actionv1.ActionExecution) {},
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrUnknownWriter)
}

// TestApply_BeforeRecheckedOnRetry — the precondition is checked on every attempt: if a concurrent writer
// managed to move the record to another state, the retry does not pass and the precondition error goes out.
func TestApply_BeforeRecheckedOnRetry(t *testing.T) {
	var (
		patches int32
		befores int32
	)

	cli := testClient(t, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			atomic.AddInt32(&patches, 1)

			return statusConflict(obj.GetName())
		},
	}, testExecution("ae-1"))

	exec := &actionv1.ActionExecution{ObjectMeta: metav1.ObjectMeta{Name: "ae-1"}}

	precondition := errors.New("precondition not met")

	changed, err := Apply(context.Background(), cli, cli, exec, Intent{
		Writer: WriterDeliveryReplay,
		Before: func(exec *actionv1.ActionExecution) error {
			if atomic.AddInt32(&befores, 1) > 1 {
				return precondition
			}

			return nil
		},
		Mutate: func(exec *actionv1.ActionExecution) {
			exec.Status.Delivery.State = actionv1.DeliveryStatePending
		},
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, precondition, "the precondition error is not replaced by a conflict")
	assert.False(t, changed)

	assert.Equal(t, int32(2), atomic.LoadInt32(&befores), "the precondition was checked on the retry")
	assert.Equal(t, int32(1), atomic.LoadInt32(&patches))
}

// TestFieldChanged — the field dictionary matches the ActionExecution status: a new status field
// without an AllFields entry breaks the ownership check.
func TestFieldChanged(t *testing.T) {
	base := testExecution("ae-1")

	changedState := base.DeepCopy()
	changedState.Status.State = actionv1.ExecutionSucceeded

	changedDelivery := base.DeepCopy()
	changedDelivery.Status.Delivery.State = actionv1.DeliveryStateDelivered

	assert.True(t, fieldChanged(FieldState, base, changedState))
	assert.False(t, fieldChanged(FieldDelivery, base, changedState))
	assert.True(t, fieldChanged(FieldDelivery, base, changedDelivery))
	assert.False(t, fieldChanged(FieldState, base, changedDelivery))

	for _, field := range AllFields {
		assert.False(t, fieldChanged(field, base, base.DeepCopy()), "field %s did not change", field)
	}
}
