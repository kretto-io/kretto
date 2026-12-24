package actionexecution

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/testutil"
)

// countingAPI — a reader counting direct calls (emulating APIReader).
type countingAPI struct {
	client.Reader

	gets int32
}

func (r *countingAPI) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	atomic.AddInt32(&r.gets, 1)

	return r.Reader.Get(ctx, key, obj, opts...)
}

func cachedReadScheme(t *testing.T) *runtime.Scheme {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, actionv1.AddToScheme(scheme))
	require.NoError(t, clientgoscheme.AddToScheme(scheme))

	return scheme
}

func testActionForRead(name string) *actionv1.Action {
	return &actionv1.Action{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"}}
}

// TestGetCachedOrAPI_UsesCache — the object is in the cache: no direct GET (repair/delivery do not pay
// an apiserver request per pass).
func TestGetCachedOrAPI_UsesCache(t *testing.T) {
	scheme := cachedReadScheme(t)

	cache := testutil.NewFakeClientBuilder().WithScheme(scheme).WithObjects(testActionForRead("a")).Build()
	api := &countingAPI{Reader: testutil.NewFakeClientBuilder().WithScheme(scheme).Build()}

	got := &actionv1.Action{}
	err := getCachedOrAPI(context.Background(), cache, api, client.ObjectKey{Namespace: "ns", Name: "a"}, got)
	require.NoError(t, err)
	assert.Equal(t, "a", got.Name)
	assert.Zero(t, atomic.LoadInt32(&api.gets), "the cache returned the object — APIReader is not needed")
}

// TestGetCachedOrAPI_FallbackOnCacheMiss — a cache miss (NotFound) is verified via APIReader:
// a false NotFound would close the delivery as "parent deleted" or set Unknown.
func TestGetCachedOrAPI_FallbackOnCacheMiss(t *testing.T) {
	scheme := cachedReadScheme(t)

	cache := testutil.NewFakeClientBuilder().WithScheme(scheme).Build()
	api := &countingAPI{Reader: testutil.NewFakeClientBuilder().WithScheme(scheme).WithObjects(testActionForRead("a")).Build()}

	got := &actionv1.Action{}
	err := getCachedOrAPI(context.Background(), cache, api, client.ObjectKey{Namespace: "ns", Name: "a"}, got)
	require.NoError(t, err)
	assert.Equal(t, "a", got.Name)
	assert.Equal(t, int32(1), atomic.LoadInt32(&api.gets), "a cache miss — one check read")
}

// TestGetCachedOrAPI_NotFoundBoth — the object is neither in the cache nor in the API: NotFound is returned.
func TestGetCachedOrAPI_NotFoundBoth(t *testing.T) {
	scheme := cachedReadScheme(t)

	cache := testutil.NewFakeClientBuilder().WithScheme(scheme).Build()
	api := &countingAPI{Reader: testutil.NewFakeClientBuilder().WithScheme(scheme).Build()}

	got := &actionv1.Action{}
	err := getCachedOrAPI(context.Background(), cache, api, client.ObjectKey{Namespace: "ns", Name: "missing"}, got)
	require.Error(t, err)
	assert.True(t, apierrors.IsNotFound(err))
	assert.Equal(t, int32(1), atomic.LoadInt32(&api.gets))
}
