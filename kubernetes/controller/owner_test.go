package controller

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_k8s "github.com/kretto-io/kretto/internal/testutil/k8s"
)

// setupOwnerResolverTest prepares a config and a fake cluster for owner resolver tests
func setupOwnerResolverTest(t *testing.T) (*testutil.TestConfig, *fake.Clientset) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	return config, testutil_k8s.NewTestK8s(t).Client
}

func newTestOwnerResolver(t *testing.T, clientset kubernetes.Interface, podName string) *operatorOwnerResolver {
	t.Helper()

	return &operatorOwnerResolver{
		clientset: clientset,
		namespace: conf.Config.Kubernetes.Namespace,
		logger:    testutil.NewTestLogger(t),
		podName:   podName,
	}
}

func parseUID(uid string) types.UID {
	return types.UID(uid)
}

// createTestDeployment creates a Deployment with the given name and UID
func createTestDeployment(t *testing.T, clientset kubernetes.Interface, name, uid string) {
	t.Helper()

	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: conf.Config.Kubernetes.Namespace, UID: parseUID(uid)},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": name}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "main", Image: "busybox:latest"}},
				},
			},
		},
	}

	_, err := clientset.AppsV1().Deployments(conf.Config.Kubernetes.Namespace).Create(context.Background(), deployment, metav1.CreateOptions{})
	require.NoError(t, err)
}

// createTestPodWithReplicaSetOwner creates a Pod with a ReplicaSet owner
func createTestPodWithReplicaSetOwner(t *testing.T, clientset kubernetes.Interface, podName, rsName string) {
	t.Helper()

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      podName,
			Namespace: conf.Config.Kubernetes.Namespace,
			OwnerReferences: []metav1.OwnerReference{
				{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: rsName, UID: "rs-uid"},
			},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "main", Image: "busybox:latest"}},
		},
	}

	_, err := clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).Create(context.Background(), pod, metav1.CreateOptions{})
	require.NoError(t, err)
}

// createTestReplicaSetWithDeploymentOwner creates a ReplicaSet with a Deployment owner
func createTestReplicaSetWithDeploymentOwner(t *testing.T, clientset kubernetes.Interface, rsName, deployName, deployUID string) {
	t.Helper()

	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      rsName,
			Namespace: conf.Config.Kubernetes.Namespace,
			OwnerReferences: []metav1.OwnerReference{
				{APIVersion: "apps/v1", Kind: "Deployment", Name: deployName, UID: parseUID(deployUID)},
			},
		},
		Spec: appsv1.ReplicaSetSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": deployName}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": deployName}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "main", Image: "busybox:latest"}},
				},
			},
		},
	}

	_, err := clientset.AppsV1().ReplicaSets(conf.Config.Kubernetes.Namespace).Create(context.Background(), rs, metav1.CreateOptions{})
	require.NoError(t, err)
}

// TestOperatorOwnerResolver_ViaPod checks owner resolution along the chain Pod -> ReplicaSet -> Deployment.
// Route: Resolve -> resolveViaPod -> ownerReference{Kind: Deployment, Name, UID}
func TestOperatorOwnerResolver_ViaPod(t *testing.T) {
	_, clientset := setupOwnerResolverTest(t)

	createTestDeployment(t, clientset, "custom-operator", "deploy-uid")
	createTestReplicaSetWithDeploymentOwner(t, clientset, "rs-1", "custom-operator", "deploy-uid")
	createTestPodWithReplicaSetOwner(t, clientset, "operator-pod", "rs-1")

	resolver := newTestOwnerResolver(t, clientset, "operator-pod")

	ref, ok := resolver.Resolve(context.Background())

	require.True(t, ok)
	assert.Equal(t, "apps/v1", ref.APIVersion)
	assert.Equal(t, "Deployment", ref.Kind)
	assert.Equal(t, "custom-operator", ref.Name)
	assert.Equal(t, "deploy-uid", string(ref.UID))
}

// TestOperatorOwnerResolver_CachesSuccess checks caching of a successful resolution:
// after the owner is deleted the resolver keeps serving the cached value.
// Route: Resolve (ok) -> delete owner -> Resolve -> the same ownerReference
func TestOperatorOwnerResolver_CachesSuccess(t *testing.T) {
	_, clientset := setupOwnerResolverTest(t)

	createTestDeployment(t, clientset, "custom-operator", "deploy-uid")
	createTestReplicaSetWithDeploymentOwner(t, clientset, "rs-1", "custom-operator", "deploy-uid")
	createTestPodWithReplicaSetOwner(t, clientset, "operator-pod", "rs-1")

	resolver := newTestOwnerResolver(t, clientset, "operator-pod")

	first, ok := resolver.Resolve(context.Background())
	require.True(t, ok)

	require.NoError(t, clientset.AppsV1().Deployments(conf.Config.Kubernetes.Namespace).Delete(
		context.Background(), "custom-operator", metav1.DeleteOptions{}))

	second, ok := resolver.Resolve(context.Background())

	require.True(t, ok)
	assert.Equal(t, first, second)
}

// TestOperatorOwnerResolver_FallsBackToInstanceName checks the fallback to the installation name
// (--instance-name/INSTANCE_NAME, the product name by default) when the chain
// Pod -> ReplicaSet -> Deployment could not be resolved.
// Route: resolveViaPod(error) -> resolveViaInstanceName -> ownerReference{Name: conf.DefaultInstanceName}
func TestOperatorOwnerResolver_FallsBackToInstanceName(t *testing.T) {
	_, clientset := setupOwnerResolverTest(t)

	createTestDeployment(t, clientset, conf.DefaultInstanceName, "instance-uid")

	resolver := newTestOwnerResolver(t, clientset, "missing-pod")

	ref, ok := resolver.Resolve(context.Background())

	require.True(t, ok)
	assert.Equal(t, "Deployment", ref.Kind)
	assert.Equal(t, conf.DefaultInstanceName, ref.Name)
	assert.Equal(t, "instance-uid", string(ref.UID))
}

// TestOperatorOwnerResolver_PodWithoutReplicaSetOwner checks the fallback when the pod has no
// ReplicaSet owner (for example, running outside a Deployment).
// Route: resolveViaPod(pod without RS) -> resolveViaInstanceName
func TestOperatorOwnerResolver_PodWithoutReplicaSetOwner(t *testing.T) {
	_, clientset := setupOwnerResolverTest(t)

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "standalone-pod", Namespace: conf.Config.Kubernetes.Namespace},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: "busybox:latest"}}},
	}
	_, err := clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).Create(context.Background(), pod, metav1.CreateOptions{})
	require.NoError(t, err)

	createTestDeployment(t, clientset, conf.DefaultInstanceName, "instance-uid")

	resolver := newTestOwnerResolver(t, clientset, "standalone-pod")

	ref, ok := resolver.Resolve(context.Background())

	require.True(t, ok)
	assert.Equal(t, conf.DefaultInstanceName, ref.Name)
}

// TestOperatorOwnerResolver_EmptyPodNameFallsBack checks the fallback with an unknown pod name.
// Route: resolveViaPod(podName="") -> error -> resolveViaInstanceName
func TestOperatorOwnerResolver_EmptyPodNameFallsBack(t *testing.T) {
	_, clientset := setupOwnerResolverTest(t)

	createTestDeployment(t, clientset, conf.DefaultInstanceName, "instance-uid")

	resolver := newTestOwnerResolver(t, clientset, "")

	ref, ok := resolver.Resolve(context.Background())

	require.True(t, ok)
	assert.Equal(t, conf.DefaultInstanceName, ref.Name)
}

// TestOperatorOwnerResolver_ReturnsFalseWhenNothingFound checks declining the ownerReference
// when the owner could not be determined (the object is created without an owner).
// Route: Resolve -> (zero OwnerReference, false)
func TestOperatorOwnerResolver_ReturnsFalseWhenNothingFound(t *testing.T) {
	_, clientset := setupOwnerResolverTest(t)

	resolver := newTestOwnerResolver(t, clientset, "missing-pod")

	ref, ok := resolver.Resolve(context.Background())

	assert.False(t, ok)
	assert.Empty(t, ref.Name)
	assert.Empty(t, ref.UID)
}

// TestResolveOwnPodName_PrefersEnv checks the priority of POD_NAME over the hostname.
// Route: resolveOwnPodName -> POD_NAME
func TestResolveOwnPodName_PrefersEnv(t *testing.T) {
	t.Setenv("POD_NAME", "env-pod-name")

	assert.Equal(t, "env-pod-name", resolveOwnPodName())
}

// TestFindOwnerReference checks looking up an ownerReference by Kind.
// Route: findOwnerReference(refs, kind) -> (ref, bool)
func TestFindOwnerReference(t *testing.T) {
	refs := []metav1.OwnerReference{
		{Kind: "ReplicaSet", Name: "rs-1"},
		{Kind: "Deployment", Name: "dep-1"},
	}

	tests := []struct {
		name        string
		kind        string
		expectedOK  bool
		expectedNam string
	}{
		{name: "found deployment", kind: "Deployment", expectedOK: true, expectedNam: "dep-1"},
		{name: "found replicaset", kind: "ReplicaSet", expectedOK: true, expectedNam: "rs-1"},
		{name: "kind absent", kind: "StatefulSet", expectedOK: false, expectedNam: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ref, ok := findOwnerReference(refs, tt.kind)
			assert.Equal(t, tt.expectedOK, ok)
			assert.Equal(t, tt.expectedNam, ref.Name)
		})
	}
}

// TestOperatorOwnerResolver_RecoversAfterFailure checks that a resolution failure is not cached:
// as soon as the owner appears, the next call finds it.
//
// Why this matters: caching the failure would be the "simple" way to remove repeated
// warnings, but it would forever deprive the operator of recovery after a temporary problem.
//
// Route: Resolve -> (zero, false) -> create the owner -> Resolve -> (ref, true)
func TestOperatorOwnerResolver_RecoversAfterFailure(t *testing.T) {
	t.Run("instance deployment appears", func(t *testing.T) {
		_, clientset := setupOwnerResolverTest(t)

		resolver := newTestOwnerResolver(t, clientset, "missing-pod")

		ref, ok := resolver.Resolve(context.Background())
		require.False(t, ok)
		assert.Empty(t, ref.Name)

		createTestDeployment(t, clientset, conf.DefaultInstanceName, "instance-uid")

		ref, ok = resolver.Resolve(context.Background())
		require.True(t, ok)
		assert.Equal(t, conf.DefaultInstanceName, ref.Name)
		assert.Equal(t, "instance-uid", string(ref.UID))
	})

	t.Run("pod chain appears", func(t *testing.T) {
		_, clientset := setupOwnerResolverTest(t)

		resolver := newTestOwnerResolver(t, clientset, "operator-pod")

		ref, ok := resolver.Resolve(context.Background())
		require.False(t, ok)
		assert.Empty(t, ref.Name)

		// There is no owner by chain or by legacy name — create the chain
		createTestDeployment(t, clientset, "custom-operator", "deploy-uid")
		createTestReplicaSetWithDeploymentOwner(t, clientset, "rs-1", "custom-operator", "deploy-uid")
		createTestPodWithReplicaSetOwner(t, clientset, "operator-pod", "rs-1")

		ref, ok = resolver.Resolve(context.Background())
		require.True(t, ok)
		assert.Equal(t, "custom-operator", ref.Name)
		assert.Equal(t, "deploy-uid", string(ref.UID))
	})
}

// TestOperatorOwnerResolver_UsesInstanceName checks that the fallback takes the Deployment
// name from the installation config: the product may be deployed under any release name
// (for example, kretto-operator), and a literal name would lead the ownerReference nowhere.
//
// Route: resolveViaPod(no pod) -> resolveViaInstanceName(conf.InstanceName)
func TestOperatorOwnerResolver_UsesInstanceName(t *testing.T) {
	_, clientset := setupOwnerResolverTest(t)

	conf.Config.Kubernetes.InstanceName = "kretto-operator"
	t.Cleanup(func() { conf.Config.Kubernetes.InstanceName = "" })

	createTestDeployment(t, clientset, "kretto-operator", "operator-uid")

	resolver := newTestOwnerResolver(t, clientset, "missing-pod")

	ref, ok := resolver.Resolve(context.Background())

	require.True(t, ok)
	assert.Equal(t, "Deployment", ref.Kind)
	assert.Equal(t, "kretto-operator", ref.Name, "the name is taken from the config, not from a literal")
	assert.Equal(t, "operator-uid", string(ref.UID))
}
