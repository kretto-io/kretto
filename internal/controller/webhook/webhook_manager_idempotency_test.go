package webhookcontroller

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
)

// applyValidatingDefaults repeats the apiserver defaulting for ValidatingWebhook
// (k8s.io/kubernetes/pkg/apis/admissionregistration/v1/defaults.go): nil selectors
// become empty, failurePolicy — Fail, matchPolicy — Equivalent, timeoutSeconds — 10.
// That is why desired and the stored object cannot be compared as is: in YAML an empty
// selector looks the same, while in a Go struct it differs (nil vs &LabelSelector{}).
//
// Route: apiserver defaulting -> stored ValidatingWebhookConfiguration
func applyValidatingDefaults(objs []admissionregistrationv1.ValidatingWebhook) {
	for i := range objs {
		wh := &objs[i]

		if wh.FailurePolicy == nil {
			policy := admissionregistrationv1.Fail
			wh.FailurePolicy = &policy
		}

		if wh.MatchPolicy == nil {
			policy := admissionregistrationv1.Equivalent
			wh.MatchPolicy = &policy
		}

		if wh.NamespaceSelector == nil {
			wh.NamespaceSelector = &metav1.LabelSelector{}
		}

		if wh.ObjectSelector == nil {
			wh.ObjectSelector = &metav1.LabelSelector{}
		}

		if wh.TimeoutSeconds == nil {
			timeout := int32(10)
			wh.TimeoutSeconds = &timeout
		}
	}
}

// applyMutatingDefaults — the same for MutatingWebhook (plus reinvocationPolicy).
//
// Route: apiserver defaulting -> stored MutatingWebhookConfiguration
func applyMutatingDefaults(objs []admissionregistrationv1.MutatingWebhook) {
	for i := range objs {
		wh := &objs[i]

		if wh.FailurePolicy == nil {
			policy := admissionregistrationv1.Fail
			wh.FailurePolicy = &policy
		}

		if wh.MatchPolicy == nil {
			policy := admissionregistrationv1.Equivalent
			wh.MatchPolicy = &policy
		}

		if wh.NamespaceSelector == nil {
			wh.NamespaceSelector = &metav1.LabelSelector{}
		}

		if wh.ObjectSelector == nil {
			wh.ObjectSelector = &metav1.LabelSelector{}
		}

		if wh.TimeoutSeconds == nil {
			timeout := int32(10)
			wh.TimeoutSeconds = &timeout
		}

		if wh.ReinvocationPolicy == nil {
			policy := admissionregistrationv1.NeverReinvocationPolicy
			wh.ReinvocationPolicy = &policy
		}
	}
}

// newWebhookDefaultingClientset returns a fake clientset that applies the apiserver defaults
// on create/update and counts writes. Without emulation the comparison would check itself:
// the fake stores exactly what it was given, and the "nil vs {}" mismatch does not appear.
//
// Route: fake clientset + apiserver defaulting -> write counter
func newWebhookDefaultingClientset() (*fake.Clientset, *int) {
	clientset := fake.NewClientset()
	writes := 0

	clientset.PrependReactor("*", "validatingwebhookconfigurations", func(action k8stesting.Action) (bool, runtime.Object, error) {
		var obj runtime.Object

		switch a := action.(type) {
		case k8stesting.CreateAction:
			writes++
			obj = a.GetObject()
		case k8stesting.UpdateAction:
			writes++
			obj = a.GetObject()
		}

		if cfg, ok := obj.(*admissionregistrationv1.ValidatingWebhookConfiguration); ok {
			applyValidatingDefaults(cfg.Webhooks)
		}

		return false, nil, nil
	})

	clientset.PrependReactor("*", "mutatingwebhookconfigurations", func(action k8stesting.Action) (bool, runtime.Object, error) {
		var obj runtime.Object

		switch a := action.(type) {
		case k8stesting.CreateAction:
			writes++
			obj = a.GetObject()
		case k8stesting.UpdateAction:
			writes++
			obj = a.GetObject()
		}

		if cfg, ok := obj.(*admissionregistrationv1.MutatingWebhookConfiguration); ok {
			applyMutatingDefaults(cfg.Webhooks)
		}

		return false, nil, nil
	})

	return clientset, &writes
}

// newIdempotencyManager assembles a ConfigManager on top of a fake clientset with apiserver defaults.
//
// Route: testutil config + fake clientset -> ConfigManager
func newIdempotencyManager(t *testing.T) (*ConfigManager, *fake.Clientset, *int) {
	t.Helper()

	testConfig := testutil.NewTestConfig(t)
	testConfig.Setup()
	t.Cleanup(testConfig.Cleanup)

	conf.Config.Kubernetes.Namespace = "dispatcher"
	conf.Config.Kubernetes.InstanceName = "kretto"
	conf.Config.Kubernetes.WebhookPort = "8443"
	// The CA does not participate: with cert-manager it is written by the injector, and the comparison excludes it.
	conf.Config.Kubernetes.WebhookUseCertManager = true

	clientset, writes := newWebhookDefaultingClientset()

	return &ConfigManager{
		clientset:       clientset,
		WebhookRegistry: NewWebhookRegistry(),
		logger:          testutil.NewTestLogger(t),
	}, clientset, writes
}

// validatingRegistrations — registrations of both sources: internal/manager.RegisterWebhooks
// (Action and ActionExecution validators) and kubernetes/controller.RegisterValidatingWebhookConfig
// (Job validators). The key detail: for the UPDATE+DELETE entry ObjectSelector is not set (nil), and
// the apiserver stores it as &LabelSelector{} — this mismatch caused the storm.
//
// Route: webhook registry -> []*WebhookConfig (validating)
func validatingRegistrations() []*WebhookConfig {
	scope := admissionregistrationv1.NamespacedScope
	ignore := admissionregistrationv1.Ignore
	timeout := int32(10)

	nsSelector := &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "dispatcher"}}

	rules := func(group, version, resource string, ops ...admissionregistrationv1.OperationType) []admissionregistrationv1.RuleWithOperations {
		return []admissionregistrationv1.RuleWithOperations{{
			Operations: ops,
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{group},
				APIVersions: []string{version},
				Resources:   []string{resource},
				Scope:       &scope,
			},
		}}
	}

	return []*WebhookConfig{
		{
			Name: "kretto-action-validator.dispatcher.svc", Type: ValidatingWebhookType,
			Path:              "/validate-kretto-io-v1alpha1-action",
			Rules:             rules("kretto.io", "v1alpha1", "actions", admissionregistrationv1.Create, admissionregistrationv1.Update),
			ObjectSelector:    &metav1.LabelSelector{},
			NamespaceSelector: nsSelector,
			TimeoutSeconds:    &timeout,
		},
		{
			Name: "kretto-action-delete-validator.dispatcher.svc", Type: ValidatingWebhookType,
			Path:              "/validate-kretto-io-v1alpha1-action",
			Rules:             rules("kretto.io", "v1alpha1", "actions", admissionregistrationv1.Delete),
			ObjectSelector:    &metav1.LabelSelector{},
			NamespaceSelector: nsSelector,
			TimeoutSeconds:    &timeout,
			FailurePolicy:     &ignore,
		},
		{
			Name: "kretto-actionexecution-validator.dispatcher.svc", Type: ValidatingWebhookType,
			Path:              "/validate-kretto-io-v1alpha1-actionexecution",
			Rules:             rules("kretto.io", "v1alpha1", "actionexecutions", admissionregistrationv1.Create, admissionregistrationv1.Update),
			ObjectSelector:    &metav1.LabelSelector{},
			NamespaceSelector: nsSelector,
			TimeoutSeconds:    &timeout,
		},
		{
			Name: "kretto-job-validator.dispatcher.svc", Type: ValidatingWebhookType,
			Path:  "/validate-batch-v1-job",
			Rules: rules("batch", "v1", "jobs", admissionregistrationv1.Create),
			ObjectSelector: &metav1.LabelSelector{MatchLabels: map[string]string{
				"owner": "kretto",
			}},
			NamespaceSelector: nsSelector,
			TimeoutSeconds:    &timeout,
		},
		{
			Name: "kretto-job-update-validator.dispatcher.svc", Type: ValidatingWebhookType,
			Path:              "/validate-batch-v1-job",
			Rules:             rules("batch", "v1", "jobs", admissionregistrationv1.Update, admissionregistrationv1.Delete),
			NamespaceSelector: nsSelector,
			TimeoutSeconds:    &timeout,
			FailurePolicy:     &ignore,
		},
	}
}

// mutatingRegistrations — registration of the Action mutator (internal/manager.RegisterWebhooks).
//
// Route: webhook registry -> []*WebhookConfig (mutating)
func mutatingRegistrations() []*WebhookConfig {
	scope := admissionregistrationv1.NamespacedScope
	timeout := int32(10)

	return []*WebhookConfig{{
		Name: "kretto-action-defaulter.dispatcher.svc", Type: MutatingWebhookType,
		Path: "/mutate-kretto-io-v1alpha1-action",
		Rules: []admissionregistrationv1.RuleWithOperations{{
			Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create, admissionregistrationv1.Update},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   []string{"kretto.io"},
				APIVersions: []string{"v1alpha1"},
				Resources:   []string{"actions"},
				Scope:       &scope,
			},
		}},
		ObjectSelector:    &metav1.LabelSelector{},
		NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "dispatcher"}},
		TimeoutSeconds:    &timeout,
	}}
}

// TestEnsureValidatingWebhookConfig_NoWriteWhenStoredMatchesDesired holds the invariant
// "one reconcile loop produces no write": if the stored object matches the desired one,
// the service must not update it. Otherwise the write bumps resourceVersion, the informer puts
// the key into the queue and the loop repeats — the `Updated ValidatingWebhookConfiguration` storm
// (≈24 writes/s, while generation does not grow because spec does not change).
//
// Route: ensureSingleValidatingWebhookConfig -> mergeValidatingWebhooks -> Update
func TestEnsureValidatingWebhookConfig_NoWriteWhenStoredMatchesDesired(t *testing.T) {
	manager, clientset, writes := newIdempotencyManager(t)

	ctx := context.Background()
	registrations := validatingRegistrations()

	require.NoError(t, manager.ensureSingleValidatingWebhookConfig(ctx, ValidatingWebhookConfigurationName, registrations))
	require.Equal(t, 1, *writes, "the first loop creates the configuration")

	stored, err := clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx, ValidatingWebhookConfigurationName, metav1.GetOptions{})
	require.NoError(t, err)

	for _, wh := range stored.Webhooks {
		require.NotNil(t, wh.ObjectSelector, "the apiserver emulation must default the nil selector")
	}

	t.Run("stored_matches_desired", func(t *testing.T) {
		for range 3 {
			require.NoError(t, manager.ensureSingleValidatingWebhookConfig(ctx, ValidatingWebhookConfigurationName, registrations))
		}

		assert.Equal(t, 1, *writes, "a repeated reconcile on an unchanged desired must not write the object")
	})

	// Control in the other direction: a real drift of the stored object must give exactly
	// one write and converge on the next loop — otherwise the test would be blind to "never write".
	t.Run("real_drift_is_written_once", func(t *testing.T) {
		drifted, err := clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx, ValidatingWebhookConfigurationName, metav1.GetOptions{})
		require.NoError(t, err)

		drifted.Webhooks[0].TimeoutSeconds = new(int32)
		*drifted.Webhooks[0].TimeoutSeconds = 5

		_, err = clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Update(ctx, drifted, metav1.UpdateOptions{})
		require.NoError(t, err)

		before := *writes

		require.NoError(t, manager.ensureSingleValidatingWebhookConfig(ctx, ValidatingWebhookConfigurationName, registrations))
		assert.Equal(t, before+1, *writes, "a timeouts drift must lead to a write")

		require.NoError(t, manager.ensureSingleValidatingWebhookConfig(ctx, ValidatingWebhookConfigurationName, registrations))
		assert.Equal(t, before+1, *writes, "after the drift is fixed, writes stop")
	})
}

// TestEnsureMutatingWebhookConfig_NoWriteWhenStoredMatchesDesired — the same invariant for
// MutatingWebhookConfiguration: on the stand mutating converged in one write, and this difference
// (not "a different write mechanism") was the key to the diagnosis.
//
// Route: ensureSingleMutatingWebhookConfig -> mergeMutatingWebhooks -> Update
func TestEnsureMutatingWebhookConfig_NoWriteWhenStoredMatchesDesired(t *testing.T) {
	manager, _, writes := newIdempotencyManager(t)

	ctx := context.Background()
	registrations := mutatingRegistrations()

	require.NoError(t, manager.ensureSingleMutatingWebhookConfig(ctx, MutatingWebhookConfigurationName, registrations))
	require.Equal(t, 1, *writes)

	for range 3 {
		require.NoError(t, manager.ensureSingleMutatingWebhookConfig(ctx, MutatingWebhookConfigurationName, registrations))
	}

	assert.Equal(t, 1, *writes, "a repeated reconcile on an unchanged desired must not write the object")
}
