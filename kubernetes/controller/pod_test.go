package controller

import (
	"testing"

	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	"github.com/kretto-io/kretto/system/observability"
)

// newSidecarObservingPod creates a pod with a native sidecar for the observeSidecars check.
func newSidecarObservingPod(restartCount int32, crashed bool) *corev1.Pod {
	cs := corev1.ContainerStatus{Name: "crasher", RestartCount: restartCount}
	if crashed {
		cs.State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}}
	} else {
		cs.State = corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Now()}}
	}

	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "test-pod",
			Namespace:   "test-namespace",
			Labels:      map[string]string{"job_type": "test-action"},
			Annotations: map[string]string{},
		},
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{
				{Name: "crasher", RestartPolicy: ptr.To(corev1.ContainerRestartPolicyAlways)},
			},
		},
		Status: corev1.PodStatus{
			InitContainerStatuses: []corev1.ContainerStatus{cs},
		},
	}
}

// TestGetSidecarRestarts_StoreAndGet checks storing and reading the sidecar restartCount.
func TestGetSidecarRestarts_StoreAndGet(t *testing.T) {
	m := newControllerMetadataPod()

	assert.Equal(t, int32(0), m.GetSidecarRestarts("key", "crasher"))

	m.StoreSidecarRestarts("key", "crasher", 3)
	assert.Equal(t, int32(3), m.GetSidecarRestarts("key", "crasher"))
}

// TestObserveSidecars_RestartIncrementsMetricAndStores checks that when restartCount grows
// the metric is incremented and the value is stored in metadata.
func TestObserveSidecars_RestartIncrementsMetricAndStores(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	metrics := observability.NewMetricsManager()

	c := &controllerPod{
		metadata: newControllerMetadataPod(),
		metrics:  metrics,
		logger:   testutil.NewTestLogger(t),
	}

	pod := newSidecarObservingPod(2, false)

	before := promtest.ToFloat64(metrics.SidecarRestartsTotal.WithLabelValues("test-action", "crasher"))

	c.observeSidecars(pod, "test-namespace/test-pod")

	after := promtest.ToFloat64(metrics.SidecarRestartsTotal.WithLabelValues("test-action", "crasher"))
	assert.Equal(t, before+1, after)
	assert.Equal(t, int32(2), c.metadata.GetSidecarRestarts("test-namespace/test-pod", "crasher"))
}

// TestObserveSidecars_NoIncrementWithoutNewRestart checks that without restartCount growth
// the metric is not incremented.
func TestObserveSidecars_NoIncrementWithoutNewRestart(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	metrics := observability.NewMetricsManager()

	c := &controllerPod{
		metadata: metadataWithSidecarRestarts("test-namespace/test-pod", "crasher", 2),
		metrics:  metrics,
		logger:   testutil.NewTestLogger(t),
	}

	pod := newSidecarObservingPod(2, false)

	before := promtest.ToFloat64(metrics.SidecarRestartsTotal.WithLabelValues("test-action", "crasher"))

	c.observeSidecars(pod, "test-namespace/test-pod")

	after := promtest.ToFloat64(metrics.SidecarRestartsTotal.WithLabelValues("test-action", "crasher"))
	assert.Equal(t, before, after)
}

// metadataWithSidecarRestarts builds metadata with a pre-filled restartCount.
func metadataWithSidecarRestarts(key, sidecar string, count int32) *controllerMetadataPod {
	metadata := newControllerMetadataPod()
	metadata.StoreSidecarRestarts(key, sidecar, count)

	return metadata
}

// TestControllerMetadataPod_StoreWritesAllFields checks that Store fills all
// three kinds of metadata. A skipped resourceVersion would make every next
// event "the first" (add) — duplicates of statuses and metrics.
//
// Route: Store(key, rv, reason, status) -> GetResourceVersion/GetPodReason/GetPodStatus
func TestControllerMetadataPod_StoreWritesAllFields(t *testing.T) {
	metadata := newControllerMetadataPod()

	metadata.Store("ns/pod", "42", "CrashLoopBackOff", "PendingWithError")

	version, ok := metadata.GetResourceVersion("ns/pod")
	require.True(t, ok)
	assert.Equal(t, "42", version, "Store must write resourceVersion: otherwise the pod always looks new")

	reason, ok := metadata.GetPodReason("ns/pod")
	require.True(t, ok)
	assert.Equal(t, "CrashLoopBackOff", reason)

	status, ok := metadata.GetPodStatus("ns/pod")
	require.True(t, ok)
	assert.Equal(t, contracts.PodStatus("PendingWithError"), status)
}

// TestControllerMetadataPod_DeleteClearsAllFields checks that deleting a pod
// clears all kinds of metadata, including sidecar restartCount.
//
// Route: Delete(key) -> all Gets return !ok
func TestControllerMetadataPod_DeleteClearsAllFields(t *testing.T) {
	metadata := newControllerMetadataPod()
	metadata.Store("ns/pod", "42", "reason", "PendingWithError")
	metadata.StoreSidecarRestarts("ns/pod", "crasher", 3)

	metadata.Delete("ns/pod")

	_, ok := metadata.GetResourceVersion("ns/pod")
	assert.False(t, ok)

	_, ok = metadata.GetPodReason("ns/pod")
	assert.False(t, ok)

	_, ok = metadata.GetPodStatus("ns/pod")
	assert.False(t, ok)

	assert.Equal(t, int32(0), metadata.GetSidecarRestarts("ns/pod", "crasher"))
}
