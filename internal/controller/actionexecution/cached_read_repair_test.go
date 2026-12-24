package actionexecution

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
)

// TestSyncStateFromJob_ReadsJobFromCache — repair reads the Job from the manager cache: no direct API read
// per reconcile is needed. A cache miss is covered by the fallback (a separate helper test).
func TestSyncStateFromJob_ReadsJobFromCache(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	scheme := runtime.NewScheme()
	require.NoError(t, actionv1.AddToScheme(scheme))
	require.NoError(t, clientgoscheme.AddToScheme(scheme))

	started := metav1.NewTime(time.Now().Add(-time.Minute))

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "ae-1", Namespace: conf.Config.Kubernetes.Namespace},
		Status: batchv1.JobStatus{
			StartTime: &started,
			Succeeded: 1,
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
			},
		},
	}

	exec := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{Name: "ae-1", Namespace: conf.Config.Kubernetes.Namespace},
		Spec: actionv1.ActionExecutionSpec{
			JobName:   "ae-1",
			ParentRef: corev1.LocalObjectReference{Name: "test-action"},
		},
		Status: actionv1.ActionExecutionStatus{State: actionv1.ExecutionInProgress},
	}

	cache := testutil.NewFakeClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&actionv1.ActionExecution{}).
		WithObjects(exec, job).
		Build()

	// APIReader here delegates to the same cache: it is needed by the status writer (Apply reads the AE),
	// while the test checks that the Job is NOT read through it.
	api := &countingAPI{Reader: cache}

	r := &Reconciler{
		Client:    cache,
		APIClient: api,
		logger:    testutil.NewTestLogger(t),
	}

	require.NoError(t, r.syncStateFromJob(context.Background(), exec))
	assert.Equal(t, int32(1), atomic.LoadInt32(&api.gets),
		"the only API read is the AE inside Apply; the Job must come from the cache")

	stored := &actionv1.ActionExecution{}
	require.NoError(t, cache.Get(context.Background(), client.ObjectKey{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      "ae-1",
	}, stored))

	assert.Equal(t, actionv1.ExecutionSucceeded, stored.Status.State)
	require.NotNil(t, stored.Status.Outcome)
}
