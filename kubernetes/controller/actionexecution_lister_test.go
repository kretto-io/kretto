package controller

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
)

// newExecutionsListerTestClient — a fake client of execution records with a LIST ActionExecution counter.
// failOn receives the LIST call number (from 1); when true the request fails.
func newExecutionsListerTestClient(t *testing.T, lists *int32, failOn func(int32) bool, objects ...runtime.Object) client.WithWatch {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, actionv1.AddToScheme(scheme))

	builder := testutil.NewFakeClientBuilder().
		WithScheme(scheme).
		WithRuntimeObjects(objects...).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, ok := list.(*actionv1.ActionExecutionList); !ok {
					return c.List(ctx, list, opts...)
				}

				n := atomic.AddInt32(lists, 1)
				if failOn != nil && failOn(n) {
					return errors.New("api server is unavailable (test)")
				}

				return c.List(ctx, list, opts...)
			},
		})

	return builder.Build()
}

// newExecutionsListerTestExecution creates an execution record in the config namespace
func newExecutionsListerTestExecution(name string) *actionv1.ActionExecution {
	return &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: conf.Config.Kubernetes.Namespace,
		},
	}
}

// TestActionExecutionsLister_CachesWithinTTL — one LIST ActionExecution per snapshot: a repeated
// read within the TTL does not go to the API server.
//
// Route: 2 x ActionExecutionsLister.List -> exactly one LIST actionexecutions
func TestActionExecutionsLister_CachesWithinTTL(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	var lists int32

	k8sClient := newExecutionsListerTestClient(t, &lists, nil, newExecutionsListerTestExecution("ae-1"))
	lister := NewActionExecutionsLister(ActionExecutionsListerTTL)

	first, err := lister.List(context.Background(), k8sClient, conf.Config.Kubernetes.Namespace)
	require.NoError(t, err)
	require.Len(t, first, 1)

	second, err := lister.List(context.Background(), k8sClient, conf.Config.Kubernetes.Namespace)
	require.NoError(t, err)
	require.Len(t, second, 1, "the second call is served from the snapshot")

	require.Equal(t, int32(1), atomic.LoadInt32(&lists), "within the TTL LIST actionexecutions runs once")
}

// TestActionExecutionsLister_RefreshesAfterTTL — after the TTL expires the snapshot is re-read, otherwise
// the metrics "freeze" after the first scrape.
//
// Route: List -> TTL expired -> List -> two LIST actionexecutions
func TestActionExecutionsLister_RefreshesAfterTTL(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	var lists int32

	k8sClient := newExecutionsListerTestClient(t, &lists, nil, newExecutionsListerTestExecution("ae-1"))
	lister := NewActionExecutionsLister(time.Millisecond)

	_, err := lister.List(context.Background(), k8sClient, conf.Config.Kubernetes.Namespace)
	require.NoError(t, err)

	time.Sleep(5 * time.Millisecond)

	_, err = lister.List(context.Background(), k8sClient, conf.Config.Kubernetes.Namespace)
	require.NoError(t, err)

	require.Equal(t, int32(2), atomic.LoadInt32(&lists), "after the TTL the snapshot is re-read")
}

// TestActionExecutionsLister_ErrorDoesNotPoisonCache — a LIST error is returned to the caller,
// is not cached, and does not overwrite the previous successful snapshot.
//
// Route: List (ok) -> List (error) -> List (ok): the error is returned, the snapshot is alive
func TestActionExecutionsLister_ErrorDoesNotPoisonCache(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	var lists int32

	k8sClient := newExecutionsListerTestClient(t, &lists, func(n int32) bool { return n == 2 },
		newExecutionsListerTestExecution("ae-1"))
	lister := NewActionExecutionsLister(ActionExecutionsListerTTL)

	_, err := lister.List(context.Background(), k8sClient, conf.Config.Kubernetes.Namespace)
	require.NoError(t, err)

	// Reset the TTL so the next call goes to the API
	lister.cache.mu.Lock()
	lister.cache.cachedAt = time.Time{}
	lister.cache.mu.Unlock()

	_, err = lister.List(context.Background(), k8sClient, conf.Config.Kubernetes.Namespace)
	require.Error(t, err, "the LIST error must be returned to the caller")

	lister.cache.mu.Lock()
	lister.cache.cachedAt = time.Time{}
	lister.cache.mu.Unlock()

	items, err := lister.List(context.Background(), k8sClient, conf.Config.Kubernetes.Namespace)
	require.NoError(t, err)
	require.Len(t, items, 1, "the error must not break subsequent successful reads")
}

// TestActionExecutionsLister_DefaultTTL — a zero/negative TTL falls back to ActionExecutionsListerTTL
// (30 s): otherwise every scrape would re-read the execution records.
//
// Route: NewActionExecutionsLister(0) -> ttl == ActionExecutionsListerTTL
func TestActionExecutionsLister_DefaultTTL(t *testing.T) {
	require.Equal(t, ActionExecutionsListerTTL, NewActionExecutionsLister(0).cache.ttl)
	require.Equal(t, ActionExecutionsListerTTL, NewActionExecutionsLister(-time.Second).cache.ttl)
	require.Equal(t, 7*time.Second, NewActionExecutionsLister(7*time.Second).cache.ttl,
		"an explicitly set positive TTL must be preserved")
}
