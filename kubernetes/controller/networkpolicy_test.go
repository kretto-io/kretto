package controller

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	networkingv1 "k8s.io/api/networking/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_k8s "github.com/kretto-io/kretto/internal/testutil/k8s"
	kube "github.com/kretto-io/kretto/kubernetes"
)

// networkPolicyActionSpec builds an ActionSpec with the given isolation config
func networkPolicyActionSpec(enabled bool, mutate func(*v1alpha1.NetworkPolicyConfig)) v1alpha1.ActionSpec {
	cfg := &v1alpha1.NetworkPolicyConfig{Enabled: enabled}
	if mutate != nil {
		mutate(cfg)
	}

	return v1alpha1.ActionSpec{
		Spec: &v1alpha1.SpecConfig{NetworkPolicy: cfg},
	}
}

func newNetworkPolicyEventHandlerTest(t *testing.T, clientset kubernetes.Interface, actionReader contracts.ActionReader) *NetworkPolicyReconciler {
	t.Helper()

	return newNetworkPolicyReconciler(t, clientset, actionReader)
}

// newNetworkPolicyReconciler builds the reconciler over a fake clientset:
// there is no separate reconcile pass, so the controller does not need a cache client.
func newNetworkPolicyReconciler(t *testing.T, clientset kubernetes.Interface, actionReader contracts.ActionReader) *NetworkPolicyReconciler {
	t.Helper()

	return NewNetworkPolicyReconciler(
		clientset,
		actionReader,
		nil,
		testutil.NewTestLogger(t),
	)
}

// setupNetworkPolicyTestController prepares a controller, an Action provider, and a fake cluster
func setupNetworkPolicyTestController(t *testing.T, spec v1alpha1.ActionSpec) (*testutil.TestConfig, *NetworkPolicyReconciler, *fake.Clientset) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "test-action"},
			Spec:       spec,
		},
	})

	k8s := testutil_k8s.NewTestK8s(t)

	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: conf.DefaultInstanceName, UID: "test-deployment-uid"}}
	_, err := k8s.Client.AppsV1().Deployments(conf.Config.Kubernetes.Namespace).Create(context.Background(), deployment, metav1.CreateOptions{})
	require.NoError(t, err)

	controller := newNetworkPolicyEventHandlerTest(t, k8s.Client, testutil.NewTestActionProvider(config, k8s.Client))

	return config, controller, k8s.Client
}

// TestNetworkPolicyOwnerLabel checks by which label the controller considers a policy its own
// (the watch predicate): the value is taken from the shared contract kube.OwnerLabels(),
// any other value is a foreign policy.
//
// Route: networkPolicyOwnedPredicate -> kube.IsOwner(labels)
func TestNetworkPolicyOwnerLabel(t *testing.T) {
	pred := networkPolicyOwnedPredicate()

	policy := &networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{
		Name:   "networkpolicy-test-action",
		Labels: kube.OwnerLabels(),
	}}
	assert.True(t, pred.Create(event.CreateEvent{Object: policy}), "a policy with the owner label must pass the predicate")

	foreign := &networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{
		Name:   "networkpolicy-foreign",
		Labels: map[string]string{kube.OwnerLabelKey: "someone-else"},
	}}
	assert.False(t, pred.Create(event.CreateEvent{Object: foreign}), "someone else's owner label must not pass the predicate")

	unlabeled := &networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: "networkpolicy-unlabeled"}}
	assert.False(t, pred.Create(event.CreateEvent{Object: unlabeled}), "a policy without the owner label must not pass")
}

// TestControllerNetworkPolicy_CreateNewNetworkPolicy checks creating a policy from an Action.
// Route: ensureNetworkPolicy -> PrepareNetworkPolicy -> NetworkPolicies.Create
func TestControllerNetworkPolicy_CreateNewNetworkPolicy(t *testing.T) {
	_, controller, clientset := setupNetworkPolicyTestController(t, networkPolicyActionSpec(true, nil))
	ns := conf.Config.Kubernetes.Namespace

	require.NoError(t, controller.ensureNetworkPolicy(context.Background(), ns+"/networkpolicy-test-action"))

	policy, err := clientset.NetworkingV1().NetworkPolicies(ns).Get(context.Background(), "networkpolicy-test-action", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, ns, policy.Namespace)
	assert.Equal(t, map[string]string{"owner": "kretto", "job_type": "test-action"}, policy.Spec.PodSelector.MatchLabels)
	require.Len(t, policy.Spec.Egress, 2)
	require.Len(t, policy.OwnerReferences, 1)
	assert.Equal(t, "Deployment", policy.OwnerReferences[0].Kind)
}

// TestControllerNetworkPolicy_DisabledCreatesNothing checks that without an isolation request no policy is created.
// Route: ensureNetworkPolicy(enabled=false) -> NetworkPolicies.Create is not called
func TestControllerNetworkPolicy_DisabledCreatesNothing(t *testing.T) {
	_, controller, clientset := setupNetworkPolicyTestController(t, networkPolicyActionSpec(false, nil))
	ns := conf.Config.Kubernetes.Namespace

	require.NoError(t, controller.ensureNetworkPolicy(context.Background(), ns+"/networkpolicy-test-action"))

	_, err := clientset.NetworkingV1().NetworkPolicies(ns).Get(context.Background(), "networkpolicy-test-action", metav1.GetOptions{})
	assert.True(t, k8s_errors.IsNotFound(err))
}

// TestControllerNetworkPolicy_DisabledDoesNotResolveOwner — if isolation is not requested,
// the owner resolver is not called: no extra pod/ReplicaSet GETs and no INFO about ownerReference.
//
// Route: getDesiredNetworkPolicy(enabled=false) -> kube.NetworkPolicyEnabled -> nil without Resolve
func TestControllerNetworkPolicy_DisabledDoesNotResolveOwner(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	config.WithActions([]v1alpha1.Action{
		{ObjectMeta: metav1.ObjectMeta{Name: "test-action"}, Spec: networkPolicyActionSpec(false, nil)},
	})

	clientset := fake.NewClientset()
	reconciler := newNetworkPolicyReconciler(t, clientset, testutil.NewTestActionProvider(config, clientset))

	desired, err := reconciler.getDesiredNetworkPolicy(context.Background(), "networkpolicy-test-action")
	require.NoError(t, err)
	assert.Nil(t, desired, "without an isolation request the desired policy is not built")

	for _, action := range clientset.Actions() {
		if action.GetVerb() != "get" {
			continue
		}

		resource := action.GetResource().Resource
		assert.NotContains(t, []string{"pods", "replicasets"}, resource,
			"with isolation disabled the owner resolver must not read the cluster: %v", action)
	}
}

// TestControllerNetworkPolicy_UpdateNetworkPolicy checks updating the policy when the Action changes.
// Route: ensureNetworkPolicy -> diff spec -> NetworkPolicies.Update
func TestControllerNetworkPolicy_UpdateNetworkPolicy(t *testing.T) {
	config, controller, clientset := setupNetworkPolicyTestController(t, networkPolicyActionSpec(true, nil))
	ns := conf.Config.Kubernetes.Namespace
	key := ns + "/networkpolicy-test-action"

	require.NoError(t, controller.ensureNetworkPolicy(context.Background(), key))

	// Change the Action config: enable ingress restriction
	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "test-action"},
			Spec: networkPolicyActionSpec(true, func(cfg *v1alpha1.NetworkPolicyConfig) {
				cfg.RestrictIngress = true
			}),
		},
	})

	require.NoError(t, controller.ensureNetworkPolicy(context.Background(), key))

	policy, err := clientset.NetworkingV1().NetworkPolicies(ns).Get(context.Background(), "networkpolicy-test-action", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Contains(t, policy.Spec.PolicyTypes, networkingv1.PolicyTypeIngress)
	require.Len(t, policy.Spec.Ingress, 1)
}

// TestControllerNetworkPolicy_DeleteWhenDisabled checks deleting the policy when isolation is disabled.
// Route: ensureNetworkPolicy(enabled=false) -> NetworkPolicies.Delete
func TestControllerNetworkPolicy_DeleteWhenDisabled(t *testing.T) {
	config, controller, clientset := setupNetworkPolicyTestController(t, networkPolicyActionSpec(true, nil))
	ns := conf.Config.Kubernetes.Namespace
	key := ns + "/networkpolicy-test-action"

	require.NoError(t, controller.ensureNetworkPolicy(context.Background(), key))

	config.WithActions([]v1alpha1.Action{
		{ObjectMeta: metav1.ObjectMeta{Name: "test-action"}, Spec: networkPolicyActionSpec(false, nil)},
	})

	require.NoError(t, controller.ensureNetworkPolicy(context.Background(), key))

	_, err := clientset.NetworkingV1().NetworkPolicies(ns).Get(context.Background(), "networkpolicy-test-action", metav1.GetOptions{})
	assert.True(t, k8s_errors.IsNotFound(err))
}

// TestControllerNetworkPolicy_DeleteWhenActionRemoved checks deleting the policy
// when the Action disappears from the provider.
// Route: ensureNetworkPolicy(desired=nil) -> NetworkPolicies.Delete
func TestControllerNetworkPolicy_DeleteWhenActionRemoved(t *testing.T) {
	config, controller, clientset := setupNetworkPolicyTestController(t, networkPolicyActionSpec(true, nil))
	ns := conf.Config.Kubernetes.Namespace
	key := ns + "/networkpolicy-test-action"

	require.NoError(t, controller.ensureNetworkPolicy(context.Background(), key))

	config.WithActions(nil)

	require.NoError(t, controller.ensureNetworkPolicy(context.Background(), key))

	_, err := clientset.NetworkingV1().NetworkPolicies(ns).Get(context.Background(), "networkpolicy-test-action", metav1.GetOptions{})
	assert.True(t, k8s_errors.IsNotFound(err))
}

// TestControllerNetworkPolicy_ReconcileRemovesStale checks that the initial set of
// objects is brought to the reference state by an ordinary reconcile (there is no separate reconcile pass):
// the policy for an Action is created, and a policy without an Action is deleted.
//
// Route: Reconcile(networkpolicy-<action>) -> ensureNetworkPolicy -> create | delete
func TestControllerNetworkPolicy_ReconcileRemovesStale(t *testing.T) {
	config, _, clientset := setupNetworkPolicyTestController(t, networkPolicyActionSpec(true, nil))
	ns := conf.Config.Kubernetes.Namespace

	stale := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "networkpolicy-stale",
			Namespace: ns,
			Labels:    map[string]string{"owner": "kretto"},
		},
	}

	_, err := clientset.NetworkingV1().NetworkPolicies(ns).Create(context.Background(), stale, metav1.CreateOptions{})
	require.NoError(t, err)

	provider := testutil.NewTestActionProvider(config, clientset)
	reconciler := newNetworkPolicyReconciler(t, clientset, provider)

	for _, name := range []string{"networkpolicy-stale", "networkpolicy-test-action"} {
		_, err := reconciler.Reconcile(context.Background(), reconcile.Request{
			NamespacedName: types.NamespacedName{Namespace: ns, Name: name},
		})
		require.NoError(t, err)
	}

	_, err = clientset.NetworkingV1().NetworkPolicies(ns).Get(context.Background(), "networkpolicy-stale", metav1.GetOptions{})
	assert.True(t, k8s_errors.IsNotFound(err), "a stale policy must be deleted")

	_, err = clientset.NetworkingV1().NetworkPolicies(ns).Get(context.Background(), "networkpolicy-test-action", metav1.GetOptions{})
	assert.NoError(t, err, "a policy for an Action must be created")
}

// TestActionToNetworkPolicy_MapsAction checks the replacement of manual enqueueNetworkPolicy:
// an Action event turns into a reconcile request for its NetworkPolicy, while objects
// of other types produce no requests.
func TestActionToNetworkPolicy_MapsAction(t *testing.T) {
	requests := actionToNetworkPolicy(context.Background(), &v1alpha1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "test-action", Namespace: "default"},
	})

	require.Len(t, requests, 1)
	assert.Equal(t, "default", requests[0].NamespacedName.Namespace)
	assert.Equal(t, "networkpolicy-test-action", requests[0].NamespacedName.Name)

	assert.Empty(t, actionToNetworkPolicy(context.Background(), &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "p"},
	}), "non-Action objects produce no requests")
}
