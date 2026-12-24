package actionexecution

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	"github.com/kretto-io/kretto/system/ttlmap"
)

// existenceEvent — a Job event for checking the AE existence hint.
func existenceEvent(name string, status contracts.JobStatus) *contracts.JobStatusChange {
	return &contracts.JobStatusChange{
		Name:      name,
		JobType:   "test-action",
		EventType: "update",
		NewStatus: status,
		StartTime: time.Now().Add(-time.Minute),
		Duration:  time.Minute,
	}
}

// existenceClient — a fake client counting Create calls (exactly what the hint saves).
func existenceClient(t *testing.T, creates *int32, objects ...runtime.Object) *Reconciler {
	t.Helper()

	return setupTestReconcilerWithInterceptors(t, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			atomic.AddInt32(creates, 1)

			return c.Create(ctx, obj, opts...)
		},
	}, objects...)
}

// TestJobEventHandler_KnownExecutionSkipsCreate — a repeated event on an already known record goes
// straight to update: no Create→409 is sent. This is what eliminates the bulk of POST 409s.
//
// Route: known record -> applyStatus (GET+optimistic PATCH), without Create
func TestJobEventHandler_KnownExecutionSkipsCreate(t *testing.T) {
	var creates int32

	r := existenceClient(t, &creates, throttleTestExecution("ae-1"), testActionFixture("test-action"))

	h := NewJobEventHandler(r.Client, r.APIClient, testutil.NewTestLogger(t), nil)
	h.existsStore().Set("ae-1", struct{}{})

	h.handleEvent(existenceEvent("ae-1", contracts.JobSucceeded))

	assert.Zero(t, atomic.LoadInt32(&creates), "a known record is not created again")

	got := &actionv1.ActionExecution{}
	require.NoError(t, r.Client.Get(context.Background(), client.ObjectKey{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      "ae-1",
	}, got))

	assert.Equal(t, actionv1.ExecutionSucceeded, got.Status.State)
	require.NotNil(t, got.Status.Outcome, "the event must be applied via the update path")
}

// TestJobEventHandler_FirstEventCreatesThenUpdatesWithoutCreate — two consecutive events:
// the first creates the record (cache miss), the second goes to update without Create→409.
func TestJobEventHandler_FirstEventCreatesThenUpdatesWithoutCreate(t *testing.T) {
	var creates int32

	r := existenceClient(t, &creates, testActionFixture("test-action"))

	h := NewJobEventHandler(r.Client, r.APIClient, testutil.NewTestLogger(t), nil)

	h.handleEvent(existenceEvent("ae-1", contracts.JobRunning))
	h.handleEvent(existenceEvent("ae-1", contracts.JobSucceeded))

	assert.Equal(t, int32(1), atomic.LoadInt32(&creates), "the second event must not try Create")

	got := &actionv1.ActionExecution{}
	require.NoError(t, r.Client.Get(context.Background(), client.ObjectKey{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      "ae-1",
	}, got))

	assert.Equal(t, actionv1.ExecutionSucceeded, got.Status.State)
}

// TestJobEventHandler_RemembersOnAlreadyExists — the record already existed (the first event after a restart):
// Create→409 once, then the hint is remembered and the following events go without Create.
func TestJobEventHandler_RemembersOnAlreadyExists(t *testing.T) {
	var creates int32

	r := existenceClient(t, &creates, throttleTestExecution("ae-1"), testActionFixture("test-action"))

	h := NewJobEventHandler(r.Client, r.APIClient, testutil.NewTestLogger(t), nil)

	h.handleEvent(existenceEvent("ae-1", contracts.JobRunning))
	assert.Equal(t, int32(1), atomic.LoadInt32(&creates), "the first event checks existence via Create")

	h.handleEvent(existenceEvent("ae-1", contracts.JobSucceeded))
	assert.Equal(t, int32(1), atomic.LoadInt32(&creates), "after AlreadyExists the hint works")
}

// TestJobEventHandler_RecreatesExecutionAfterDelete — the record was deleted (retention): update gets
// 404, the hint is reset, the record is created again — the cache does not suppress recovery.
func TestJobEventHandler_RecreatesExecutionAfterDelete(t *testing.T) {
	var creates int32

	r := existenceClient(t, &creates, testActionFixture("test-action"))

	h := NewJobEventHandler(r.Client, r.APIClient, testutil.NewTestLogger(t), nil)
	h.existsStore().Set("ae-1", struct{}{}) // the hint says "existed", but there is no record in storage

	h.handleEvent(existenceEvent("ae-1", contracts.JobSucceeded))

	assert.Equal(t, int32(1), atomic.LoadInt32(&creates), "after 404 the hint is reset and the record is created")

	got := &actionv1.ActionExecution{}
	require.NoError(t, r.Client.Get(context.Background(), client.ObjectKey{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      "ae-1",
	}, got))

	assert.Equal(t, actionv1.ExecutionSucceeded, got.Status.State)
	require.NotNil(t, got.Status.Outcome)
}

// TestJobEventHandler_ExpiredHintCostsOneCreate — an expired hint does not break correctness:
// it costs exactly one Create→AlreadyExists→update. Expiry is handled by ttlmap (Options.Now), the hint has
// no timer of its own.
func TestJobEventHandler_ExpiredHintCostsOneCreate(t *testing.T) {
	var creates int32

	now := time.Now()

	r := existenceClient(t, &creates, throttleTestExecution("ae-1"), testActionFixture("test-action"))

	h := NewJobEventHandler(r.Client, r.APIClient, testutil.NewTestLogger(t), nil)
	h.existing = ttlmap.New[string, struct{}](ttlmap.Options[string, struct{}]{
		TTL:      actionExecutionExistsTTL,
		Capacity: actionExecutionExistsLimit,
		Now:      func() time.Time { return now },
	})
	h.existsStore().Set("ae-1", struct{}{})

	h.handleEvent(existenceEvent("ae-1", contracts.JobRunning))
	assert.Zero(t, atomic.LoadInt32(&creates), "the hint is still alive — update without Create")

	now = now.Add(actionExecutionExistsTTL + time.Second)

	h.handleEvent(existenceEvent("ae-1", contracts.JobSucceeded))
	assert.Equal(t, int32(1), atomic.LoadInt32(&creates), "a stale hint — one extra Create, then update")
}

// TestJobEventHandler_StartDoesNotConsumeExistsStoreInit — Start() and the lazy hint initialization
// must not share one sync.Once: otherwise after start existsStore() returns nil and the first event
// panics. The guard reproduces the real order (Start first, then the event).
func TestJobEventHandler_StartDoesNotConsumeExistsStoreInit(t *testing.T) {
	var creates int32

	r := existenceClient(t, &creates, testActionFixture("test-action"))

	h := NewJobEventHandler(r.Client, r.APIClient, testutil.NewTestLogger(t), nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h.Start(ctx)
	require.NotNil(t, h.existsStore(), "Start must not consume the hint initialization")

	h.handleEvent(existenceEvent("ae-after-start", contracts.JobSucceeded))

	assert.Equal(t, int32(1), atomic.LoadInt32(&creates), "an event after Start creates the AE instead of panicking")

	got := &actionv1.ActionExecution{}
	require.NoError(t, r.Client.Get(ctx, client.ObjectKey{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      "ae-after-start",
	}, got))
	assert.Equal(t, actionv1.ExecutionSucceeded, got.Status.State)
}
