package actionexecution

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
)

// throttleTestExecution — a shared test fixture of the package: an execution record for Action "test-action"
func throttleTestExecution(name string) *actionv1.ActionExecution {
	return &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.Now()},
		Spec: actionv1.ActionExecutionSpec{
			JobName:   name,
			ParentRef: corev1.LocalObjectReference{Name: "test-action"},
		},
		// In production by the time restoreAttemptNumber runs the record already has an initialized status
		// (the worker writes it right after Create); an empty status is a separate case, and such a patch is
		// rejected by the schema (status.state is required).
		Status: actionv1.ActionExecutionStatus{State: actionv1.ExecutionInProgress},
	}
}

// retentionTestAction — an Action with a set limit
func retentionTestAction(maxItems int32) *actionv1.Action {
	return &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "test-action"},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				TTL: actionv1.TTLConfig{
					MaxAge:   actionv1.Duration{Duration: 24 * time.Hour},
					MaxItems: maxItems,
				},
			},
		},
	}
}

// retentionTestExec — a finished execution record (an eviction candidate)
func retentionTestExec(name, actionName string, createdAt time.Time) *actionv1.ActionExecution {
	return &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(createdAt)},
		Spec: actionv1.ActionExecutionSpec{
			ID:        name,
			JobName:   name,
			ParentRef: corev1.LocalObjectReference{Name: actionName},
		},
		Status: actionv1.ActionExecutionStatus{
			State:   actionv1.ExecutionSucceeded,
			Outcome: &actionv1.ExecutionOutcome{},
		},
	}
}

// countRetentionLists — a counter of List calls on ActionExecutionList
func countRetentionLists(lists *int32) interceptor.Funcs {
	return interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*actionv1.ActionExecutionList); ok {
				atomic.AddInt32(lists, 1)
			}

			return c.List(ctx, list, opts...)
		},
	}
}

// newRetentionTestReconciler — a retention controller on a fake client with a controlled clock
func newRetentionTestReconciler(t *testing.T, c client.Client, now func() time.Time) *RetentionReconciler {
	t.Helper()

	return &RetentionReconciler{Client: c, logger: testutil.NewTestLogger(t), now: now}
}

// reconcileRetention — one retention pass over an Action
func reconcileRetention(t *testing.T, rr *RetentionReconciler, actionName string) (ctrl.Result, error) {
	t.Helper()

	return rr.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      actionName,
	}})
}

// retentionRun — a single on-demand pass (wall clock): for tests that need one call
func retentionRun(t *testing.T, c client.Client, actionName string) (ctrl.Result, error) {
	t.Helper()

	return reconcileRetention(t, newRetentionTestReconciler(t, c, nil), actionName)
}

// TestRetentionReconciler_RunsOncePerWindow — guard for maxItems retention throttling: List on an Action
// runs no more often than maxItemsRetentionInterval, and the next pass is scheduled by itself, without record
// events. The regression cost O(events × N) copies and gave a 3× intake p99 at 22–35 % GC.
//
// Route: RetentionReconciler.Reconcile -> markPass (marker) -> enforceMaxItemsStrict (List)
func TestRetentionReconciler_RunsOncePerWindow(t *testing.T) {
	var lists int32

	start := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	now := start

	base, _, _ := setupTestReconcilerWith(t, func(builder *fake.ClientBuilder) {
		builder.WithInterceptorFuncs(countRetentionLists(&lists))
	},
		retentionTestAction(2),
		retentionTestExec("ae-1", "test-action", start.Add(-2*time.Minute)),
		retentionTestExec("ae-2", "test-action", start.Add(-time.Minute)),
	)

	rr := newRetentionTestReconciler(t, base.Client, func() time.Time { return now })

	result, err := reconcileRetention(t, rr, "test-action")
	require.NoError(t, err)
	assert.Equal(t, int32(1), atomic.LoadInt32(&lists), "the first pass enforces the limit")
	assert.Equal(t, maxItemsRetentionInterval, result.RequeueAfter, "the next pass is at the end of the window")

	now = start.Add(10 * time.Second)

	result, err = reconcileRetention(t, rr, "test-action")
	require.NoError(t, err)
	assert.Equal(t, int32(1), atomic.LoadInt32(&lists), "a pass within the window does not List")
	assert.Equal(t, 20*time.Second, result.RequeueAfter, "the requeue is the rest of the window, not the interval again")

	now = start.Add(maxItemsRetentionInterval + time.Second)

	_, err = reconcileRetention(t, rr, "test-action")
	require.NoError(t, err)
	assert.Equal(t, int32(2), atomic.LoadInt32(&lists), "at the end of the window the limit is enforced again")
}

// TestRetentionReconciler_EnforcesWithoutRecordEvents — guard: records appeared
// after the pass and triggered no reconcile at all, yet the limit still converges at the end of the window. Previously
// a record event "started" the pass, so the limit stood until the next event or up to an hour.
//
// Route: 1st pass (nothing to evict) -> new record without events -> 2nd pass at the window -> the limit is enforced
func TestRetentionReconciler_EnforcesWithoutRecordEvents(t *testing.T) {
	var lists int32

	start := time.Date(2026, 11, 18, 13, 0, 0, 0, time.UTC)
	now := start

	base, _, _ := setupTestReconcilerWith(t, func(builder *fake.ClientBuilder) {
		builder.WithInterceptorFuncs(countRetentionLists(&lists))
	},
		retentionTestAction(1),
		retentionTestExec("ae-old", "test-action", start.Add(-10*time.Minute)),
	)

	rr := newRetentionTestReconciler(t, base.Client, func() time.Time { return now })

	first, err := reconcileRetention(t, rr, "test-action")
	require.NoError(t, err)
	require.Equal(t, int32(1), atomic.LoadInt32(&lists))
	// This very requeue "starts" the second pass in production: without it the chain breaks
	require.Equal(t, maxItemsRetentionInterval, first.RequeueAfter, "the pass must schedule the next one")

	// The record appears without a single reconcile: nobody "wakes" retention
	extra := retentionTestExec("ae-new", "test-action", start.Add(-time.Minute))
	extra.Namespace = conf.Config.Kubernetes.Namespace
	require.NoError(t, base.Client.Create(context.Background(), extra))
	require.NoError(t, base.Client.Status().Update(context.Background(), extra))

	now = start.Add(maxItemsRetentionInterval + time.Second)

	_, err = reconcileRetention(t, rr, "test-action")
	require.NoError(t, err)
	require.Equal(t, int32(2), atomic.LoadInt32(&lists), "at the window the pass runs without record events")

	execs := &actionv1.ActionExecutionList{}
	require.NoError(t, base.Client.List(context.Background(), execs))
	require.Len(t, execs.Items, 1, "the maxItems=1 limit is enforced")
	assert.Equal(t, "ae-new", execs.Items[0].Name, "the oldest record is evicted")
}

// TestRetentionReconciler_SkipsWithoutMaxItems — without a configured limit (neither in the Action nor globally)
// the pass does not run and no requeue is scheduled: there is no reason to keep a periodic loop.
func TestRetentionReconciler_SkipsWithoutMaxItems(t *testing.T) {
	var lists int32

	base, _, _ := setupTestReconcilerWith(t, func(builder *fake.ClientBuilder) {
		builder.WithInterceptorFuncs(countRetentionLists(&lists))
	},
		&actionv1.Action{ObjectMeta: metav1.ObjectMeta{Name: "test-action"}},
		retentionTestExec("ae-1", "test-action", time.Now().Add(-time.Minute)),
	)

	result, err := retentionRun(t, base.Client, "test-action")
	require.NoError(t, err)
	assert.Zero(t, atomic.LoadInt32(&lists), "without maxItems no List is performed")
	assert.Zero(t, result.RequeueAfter, "without a limit no periodic loop is needed")
}

// TestRetentionReconciler_KeepsUndeliveredRecords — undelivered records are not evicted: the limit
// applies to records whose result was delivered (or delivery was not created), and the oldest
// of them goes away. It is checked that the Action-level pass does not break this guard.
//
// Route: RetentionReconciler -> enforceMaxItemsStrict -> isUndeliveredResult
func TestRetentionReconciler_KeepsUndeliveredRecords(t *testing.T) {
	start := time.Date(2026, 11, 18, 14, 0, 0, 0, time.UTC)

	delivered := func(name string, age time.Duration) *actionv1.ActionExecution {
		exec := retentionTestExec(name, "test-action", start.Add(-age))
		exec.Status.Delivery = &actionv1.DeliveryStatus{State: actionv1.DeliveryStateDelivered}

		return exec
	}

	undelivered := retentionTestExec("ae-pending", "test-action", start.Add(-3*time.Minute))
	undelivered.Status.Delivery = &actionv1.DeliveryStatus{State: actionv1.DeliveryStatePending}

	base, _, _ := setupTestReconcilerWith(t, nil,
		retentionTestAction(1),
		delivered("ae-old", 10*time.Minute),
		delivered("ae-mid", 5*time.Minute),
		undelivered,
	)

	_, err := retentionRun(t, base.Client, "test-action")
	require.NoError(t, err)

	surviving := &actionv1.ActionExecution{}
	require.NoError(t, base.Client.Get(context.Background(), types.NamespacedName{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      "ae-pending",
	}, surviving), "the undelivered record is not evicted")

	deleted := &actionv1.ActionExecution{}
	getErr := base.Client.Get(context.Background(), types.NamespacedName{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      "ae-old",
	}, deleted)
	assert.True(t, k8s_errors.IsNotFound(getErr), "the oldest delivered record is evicted")
}

// TestRetentionReconciler_MissingAction — a deleted Action does not keep the periodic loop and causes no error
func TestRetentionReconciler_MissingAction(t *testing.T) {
	var lists int32

	base, _, _ := setupTestReconcilerWith(t, func(builder *fake.ClientBuilder) {
		builder.WithInterceptorFuncs(countRetentionLists(&lists))
	}, retentionTestExec("ae-1", "test-action", time.Now().Add(-time.Minute)))

	result, err := retentionRun(t, base.Client, "test-action")
	require.NoError(t, err)
	assert.Zero(t, atomic.LoadInt32(&lists))
	assert.Zero(t, result.RequeueAfter)
}
