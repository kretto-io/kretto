package actionexecution

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	promtestutil "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/testutil"
	kubecontroller "github.com/kretto-io/kretto/kubernetes/controller"
)

// TestExecutionsCollector_RegisterEmitsMetric — guard: the collector must register
// itself, otherwise the metric is not exported although records exist (an empty MustRegister compiles
// and silently registers nothing).
//
// Route: NewExecutionsCollector -> Register -> registry.Gather -> kretto_actionexecutions
func TestExecutionsCollector_RegisterEmitsMetric(t *testing.T) {
	r, _, _ := setupTestReconciler(t, throttleTestExecution("ae-1"))

	registry := prometheus.NewRegistry()
	NewExecutionsCollector(context.Background(), r.Client, kubecontroller.NewActionExecutionsLister(kubecontroller.ActionExecutionsListerTTL), testutil.NewTestLogger(t)).Register(registry)

	expected := `
# HELP kretto_actionexecutions Number of stored action executions by action
# TYPE kretto_actionexecutions gauge
kretto_actionexecutions{action="test-action"} 1
`

	require.NoError(t, promtestutil.GatherAndCompare(registry, strings.NewReader(expected), "kretto_actionexecutions"))
}

// TestExecutionsCollector_CountsByAction — the gauge counts records broken down by Action: this is
// the only way to see an overshoot of maxItems after retention throttling.
//
// Route: 2 AE test-action + 1 AE other-action -> Collect -> two series with counters 2 and 1
func TestExecutionsCollector_CountsByAction(t *testing.T) {
	other := throttleTestExecution("ae-3")
	other.Spec.ParentRef.Name = "other-action"

	r, _, _ := setupTestReconciler(t,
		throttleTestExecution("ae-1"),
		throttleTestExecution("ae-2"),
		other,
	)

	collector := NewExecutionsCollector(context.Background(), r.Client, kubecontroller.NewActionExecutionsLister(kubecontroller.ActionExecutionsListerTTL), testutil.NewTestLogger(t))

	expected := `
# HELP kretto_actionexecutions Number of stored action executions by action
# TYPE kretto_actionexecutions gauge
kretto_actionexecutions{action="other-action"} 1
kretto_actionexecutions{action="test-action"} 2
`

	require.NoError(t, promtestutil.CollectAndCompare(collector, strings.NewReader(expected), "kretto_actionexecutions"))
}

// countExecutionLists — a counter of LIST calls on ActionExecutionList for checking the TTL snapshot
func countExecutionLists(lists *int32) interceptor.Funcs {
	return interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*actionv1.ActionExecutionList); ok {
				atomic.AddInt32(lists, 1)
			}

			return c.List(ctx, list, opts...)
		},
	}
}

// TestExecutionsCollector_CachesWithinTTL — the snapshot is re-read no more often than the TTL. Otherwise every scrape
// would List all AEs (at N ≈ 1000 and a 1 Hz rate — about 1000 object copies per second), and the scrape
// rate starts affecting the measurement — exactly what spoiled comparability of load runs.
//
// Route: 2 x Collect within the TTL -> exactly one LIST actionexecutions
func TestExecutionsCollector_CachesWithinTTL(t *testing.T) {
	var lists int32

	r, _, _ := setupTestReconcilerWith(t, func(builder *fake.ClientBuilder) {
		builder.WithInterceptorFuncs(countExecutionLists(&lists))
	}, throttleTestExecution("ae-1"))

	lister := kubecontroller.NewActionExecutionsLister(kubecontroller.ActionExecutionsListerTTL)
	collector := NewExecutionsCollector(context.Background(), r.Client, lister, testutil.NewTestLogger(t))

	promtestutil.CollectAndCount(collector, "kretto_actionexecutions")
	promtestutil.CollectAndCount(collector, "kretto_actionexecutions")

	assert.Equal(t, int32(1), atomic.LoadInt32(&lists), "the second scrape must be served from the snapshot")
}

// TestExecutionsCollector_RefreshesAfterTTL — after the TTL expires the snapshot is re-read: the metric must
// not "freeze" after the first scrape.
//
// Route: ttl = 1 ms -> Collect -> pause -> Collect -> two LIST actionexecutions
func TestExecutionsCollector_RefreshesAfterTTL(t *testing.T) {
	var lists int32

	r, _, _ := setupTestReconcilerWith(t, func(builder *fake.ClientBuilder) {
		builder.WithInterceptorFuncs(countExecutionLists(&lists))
	}, throttleTestExecution("ae-1"))

	collector := NewExecutionsCollector(context.Background(), r.Client, kubecontroller.NewActionExecutionsLister(time.Millisecond), testutil.NewTestLogger(t))

	promtestutil.CollectAndCount(collector, "kretto_actionexecutions")

	time.Sleep(5 * time.Millisecond)

	promtestutil.CollectAndCount(collector, "kretto_actionexecutions")

	assert.Equal(t, int32(2), atomic.LoadInt32(&lists), "after the TTL the snapshot is re-read")
}

// TestExecutionsCollector_UsesSharedSnapshot — the purpose of the shared lister: both metric collectors over
// execution records (webhook delivery states and execution counts) do one LIST
// actionexecutions per scrape instead of two requests with the same result.
//
// Route: one ActionExecutionsLister -> delivery.Collect + executions.Collect -> one LIST
func TestExecutionsCollector_UsesSharedSnapshot(t *testing.T) {
	var lists int32

	r, _, _ := setupTestReconcilerWith(t, func(builder *fake.ClientBuilder) {
		builder.WithInterceptorFuncs(countExecutionLists(&lists))
	}, throttleTestExecution("ae-1"))

	lister := kubecontroller.NewActionExecutionsLister(kubecontroller.ActionExecutionsListerTTL)
	logger := testutil.NewTestLogger(t)

	delivery := kubecontroller.NewActionExecutionDeliveryCollector(context.Background(), r.Client, lister, logger)
	executions := NewExecutionsCollector(context.Background(), r.Client, lister, logger)

	promtestutil.CollectAndCount(delivery, "kretto_webhook_delivery_state")
	promtestutil.CollectAndCount(executions, "kretto_actionexecutions")

	assert.Equal(t, int32(1), atomic.LoadInt32(&lists), "both collectors must share one snapshot of records")
}
