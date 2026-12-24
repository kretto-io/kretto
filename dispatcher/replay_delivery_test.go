package dispatcher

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
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	internalmanager "github.com/kretto-io/kretto/internal/manager"
	"github.com/kretto-io/kretto/internal/testutil"
	"github.com/kretto-io/kretto/system/observability"
)

// countingReader counts direct reads: replay must read through APIReader (bypassing the cache),
// otherwise under load it sees a stale version and consistently gets 409.
type countingReader struct {
	client.Reader

	gets int32
}

func (r *countingReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	atomic.AddInt32(&r.gets, 1)

	return r.Reader.Get(ctx, key, obj, opts...)
}

// replayConflict — a version conflict as the apiserver would return it for a stale resourceVersion.
func replayConflict(name string) error {
	return apierrors.NewConflict(
		schema.GroupResource{Group: "kretto.io", Resource: "actionexecutions"},
		name,
		errors.New("the object has been modified"),
	)
}

// replayExecution — an execution record with a finished failed delivery (the only
// state from which manual replay is allowed).
func replayExecution(name string) *actionv1.ActionExecution {
	return &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: actionv1.ActionExecutionStatus{
			State: actionv1.ExecutionSucceeded,
			Delivery: &actionv1.DeliveryStatus{
				State: actionv1.DeliveryStateFailed,
				Attempts: []actionv1.DeliveryAttempt{
					{
						AttemptNumber: 1,
						TimeStamp:     metav1.Now(),
						StatusCode:    500,
						Error:         "unexpected status code 500",
					},
				},
			},
		},
	}
}

// setupReplayDispatcher builds a Dispatcher on top of a fake client: reads go through countingReader
// (APIReader emulation), writes — through the manager client.
func setupReplayDispatcher(t *testing.T, funcs interceptor.Funcs, objects ...client.Object) (*Dispatcher, client.Client, *countingReader) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	scheme := runtime.NewScheme()
	require.NoError(t, actionv1.AddToScheme(scheme))
	require.NoError(t, clientgoscheme.AddToScheme(scheme))

	for _, obj := range objects {
		obj.SetNamespace(conf.Config.Kubernetes.Namespace)
	}

	fakeClient := testutil.NewFakeClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&actionv1.ActionExecution{}).
		WithObjects(objects...).
		WithInterceptorFuncs(funcs).
		Build()

	reader := &countingReader{Reader: fakeClient}

	d := &Dispatcher{
		mgrWithControllers: &internalmanager.SetupMgr{Manager: fakeManager{cli: fakeClient, reader: reader}},
		tracing:            observability.NewSpanHelper(nil, "test-replay", observability.TracingNever),
		logger:             testutil.NewTestLogger(t),
	}

	return d, fakeClient, reader
}

// TestReplayDelivery_RetriesStatusPatchOnConflict — replay writes the status with an optimistic lock:
// a version conflict is not surfaced, the record is re-read (through APIReader) and the patch is retried.
//
// Route: ReplayDelivery -> APIReader.Get -> Status().Patch (conflict) -> APIReader.Get -> Patch (ok)
func TestReplayDelivery_RetriesStatusPatchOnConflict(t *testing.T) {
	var patches int32

	d, cli, reader := setupReplayDispatcher(t, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if atomic.AddInt32(&patches, 1) == 1 {
				return replayConflict(obj.GetName())
			}

			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	}, replayExecution("ae-replay"))

	require.NoError(t, d.ReplayDelivery(context.Background(), "ae-replay"))

	stored := &actionv1.ActionExecution{}
	require.NoError(t, cli.Get(context.Background(), client.ObjectKey{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      "ae-replay",
	}, stored))

	require.NotNil(t, stored.Status.Delivery)
	assert.Equal(t, actionv1.DeliveryStatePending, stored.Status.Delivery.State, "replay moves the delivery to Pending")
	assert.Nil(t, stored.Status.Delivery.NextRetryTime, "the retry window is reset")

	require.Len(t, stored.Status.Delivery.Attempts, 2, "the conflict must not add a second replay marker")
	assert.True(t, stored.Status.Delivery.Attempts[1].Replay)
	assert.Equal(t, int32(2), stored.Status.Delivery.Attempts[1].AttemptNumber)
	assert.Equal(t, "manual replay after failed delivery", stored.Status.Delivery.Attempts[1].Error)

	assert.Equal(t, int32(2), atomic.LoadInt32(&patches), "the conflict must lead to a repeated write")
	assert.Equal(t, int32(2), atomic.LoadInt32(&reader.gets), "the retry must re-read the record directly, not from the cache")
}

// TestReplayDelivery_ConflictExhausted — if the record is "hot" and retries are exhausted, the error
// is surfaced (web -> 500), and the stored state stays unchanged.
//
// Route: ReplayDelivery -> Patch (conflict x retry.DefaultRetry.Steps) -> error, no write
func TestReplayDelivery_ConflictExhausted(t *testing.T) {
	var patches int32

	d, cli, _ := setupReplayDispatcher(t, interceptor.Funcs{
		SubResourcePatch: func(_ context.Context, _ client.Client, _ string, obj client.Object, _ client.Patch, _ ...client.SubResourcePatchOption) error {
			atomic.AddInt32(&patches, 1)

			return replayConflict(obj.GetName())
		},
	}, replayExecution("ae-replay"))

	err := d.ReplayDelivery(context.Background(), "ae-replay")
	require.Error(t, err)
	assert.True(t, apierrors.IsConflict(err), "an exhausted conflict stays a conflict: %v", err)

	assert.Equal(t, int32(retry.DefaultRetry.Steps), atomic.LoadInt32(&patches), "the attempt count is set by retry.DefaultRetry")

	stored := &actionv1.ActionExecution{}
	require.NoError(t, cli.Get(context.Background(), client.ObjectKey{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      "ae-replay",
	}, stored))

	require.Len(t, stored.Status.Delivery.Attempts, 1, "an unapplied patch does not change the record")
	assert.Equal(t, actionv1.DeliveryStateFailed, stored.Status.Delivery.State)
}

// TestReplayDelivery_RejectsNotFailedDelivery — replay is allowed only from Failed; an already delivered
// record — 409 (contracts.ErrDeliveryNotFailed) with no write.
//
// Route: ReplayDelivery -> precondition not met -> ErrDeliveryNotFailed, no Patch
func TestReplayDelivery_RejectsNotFailedDelivery(t *testing.T) {
	exec := replayExecution("ae-delivered")
	exec.Status.Delivery.State = actionv1.DeliveryStateDelivered

	var patches int32

	d, _, _ := setupReplayDispatcher(t, interceptor.Funcs{
		SubResourcePatch: func(_ context.Context, _ client.Client, _ string, _ client.Object, _ client.Patch, _ ...client.SubResourcePatchOption) error {
			atomic.AddInt32(&patches, 1)

			return nil
		},
	}, exec)

	err := d.ReplayDelivery(context.Background(), "ae-delivered")
	require.Error(t, err)
	assert.True(t, errors.Is(err, contracts.ErrDeliveryNotFailed))
	assert.Zero(t, atomic.LoadInt32(&patches), "the record is not patched from a foreign state")
}

// TestReplayDelivery_NotFound — a missing record stays NotFound (web -> 404).
func TestReplayDelivery_NotFound(t *testing.T) {
	d, _, _ := setupReplayDispatcher(t, interceptor.Funcs{})

	err := d.ReplayDelivery(context.Background(), "missing")
	require.Error(t, err)
	assert.True(t, apierrors.IsNotFound(err), "expected NotFound, got %v", err)
}
