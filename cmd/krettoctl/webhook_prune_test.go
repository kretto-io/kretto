package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	webhookcontroller "kretto/internal/controller/webhook"
)

const (
	pruneAliveNS   = "kretto-alive"
	pruneClosingNS = "kretto-closing"
	pruneDeadNS    = "kretto-deleted"
	pruneService   = "kretto"
)

// pruneEntryName — the webhook entry name in the same format the installation builds.
func pruneEntryName(namespace string) string {
	return fmt.Sprintf("kretto-job-validator.%s.svc", namespace)
}

// pruneDeletingNamespace — a namespace with deletionTimestamp: a manually deleted namespace
// looks exactly like this for a while, so it is considered dead too.
func pruneDeletingNamespace() *corev1.Namespace {
	now := metav1.NewTime(time.Now())

	return &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:              pruneClosingNS,
			Finalizers:        []string{"kubernetes"},
			DeletionTimestamp: &now,
		},
	}
}

// validatingPruneEntry — a validating entry pointing at the namespace.
func validatingPruneEntry(namespace string) admissionregistrationv1.ValidatingWebhook {
	return admissionregistrationv1.ValidatingWebhook{
		Name: pruneEntryName(namespace),
		ClientConfig: admissionregistrationv1.WebhookClientConfig{
			Service: &admissionregistrationv1.ServiceReference{Namespace: namespace, Name: pruneService},
		},
	}
}

// mutatingPruneEntry — a mutating entry pointing at the namespace.
func mutatingPruneEntry(namespace string) admissionregistrationv1.MutatingWebhook {
	return admissionregistrationv1.MutatingWebhook{
		Name: pruneEntryName(namespace),
		ClientConfig: admissionregistrationv1.WebhookClientConfig{
			Service: &admissionregistrationv1.ServiceReference{Namespace: namespace, Name: pruneService},
		},
	}
}

// newPruneCluster creates a fake cluster with an alive, a terminating and a deleted namespace,
// plus both cluster configurations: validating (alive + two orphans) and mutating
// (an orphan only).
func newPruneCluster(t *testing.T) *k8sfake.Clientset {
	t.Helper()

	ctx := context.Background()

	clientset := k8sfake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: pruneAliveNS}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: pruneService, Namespace: pruneAliveNS}},
		pruneDeletingNamespace(),
	)

	validating := &admissionregistrationv1.ValidatingWebhookConfiguration{
		ObjectMeta: metav1.ObjectMeta{Name: webhookcontroller.ValidatingWebhookConfigurationName},
		Webhooks: []admissionregistrationv1.ValidatingWebhook{
			validatingPruneEntry(pruneAliveNS),
			validatingPruneEntry(pruneClosingNS),
			validatingPruneEntry(pruneDeadNS),
		},
	}
	_, err := clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Create(ctx, validating, metav1.CreateOptions{})
	require.NoError(t, err)

	mutating := &admissionregistrationv1.MutatingWebhookConfiguration{
		ObjectMeta: metav1.ObjectMeta{Name: webhookcontroller.MutatingWebhookConfigurationName},
		Webhooks:   []admissionregistrationv1.MutatingWebhook{mutatingPruneEntry(pruneDeadNS)},
	}
	_, err = clientset.AdmissionregistrationV1().MutatingWebhookConfigurations().Create(ctx, mutating, metav1.CreateOptions{})
	require.NoError(t, err)

	return clientset
}

// TestPlanWebhookPrune_DryRun — the plan shows orphans and does not change the cluster: dry-run by
// default is mandatory because the configurations are cluster-wide and shared by all instances.
// Route: planWebhookPrune -> planValidatingWebhooks -> admissionProbe.reason
func TestPlanWebhookPrune_DryRun(t *testing.T) {
	ctx := context.Background()
	clientset := newPruneCluster(t)

	opts := &webhookPruneOptions{configs: []string{webhookcontroller.ValidatingWebhookConfigurationName}, output: "text"}

	plans, err := planWebhookPrune(ctx, clientset, opts)
	require.NoError(t, err)
	require.Len(t, plans, 1)

	assert.True(t, plans[0].Found)
	assert.False(t, plans[0].DeleteAll, "the live entry stays, the configuration is not deleted")
	require.Len(t, plans[0].Orphans, 2)
	assert.Equal(t, pruneEntryName(pruneClosingNS), plans[0].Orphans[0].Name)
	assert.Equal(t, pruneEntryName(pruneDeadNS), plans[0].Orphans[1].Name)
	assert.Contains(t, plans[0].Orphans[0].Reason, "terminating")
	assert.Contains(t, plans[0].Orphans[1].Reason, "not found")

	cfg, err := clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx,
		webhookcontroller.ValidatingWebhookConfigurationName, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Len(t, cfg.Webhooks, 3, "dry-run must not change the configuration")
}

// TestApplyWebhookPrune_RemovesOnlyOrphans — --apply removes entries of deleted namespaces,
// keeps the live ones, deletes the emptied configuration and is idempotent on repeat.
// Route: applyWebhookPrune -> pruneValidatingConfig/pruneMutatingConfig -> splitWebhooks
func TestApplyWebhookPrune_RemovesOnlyOrphans(t *testing.T) {
	ctx := context.Background()
	clientset := newPruneCluster(t)

	opts := &webhookPruneOptions{
		apply:   true,
		configs: []string{webhookcontroller.ValidatingWebhookConfigurationName, webhookcontroller.MutatingWebhookConfigurationName},
		output:  "text",
	}

	results, err := applyWebhookPrune(ctx, clientset, opts)
	require.NoError(t, err)
	require.Len(t, results, 2)

	assert.Equal(t, 2, results[0].Removed)
	assert.False(t, results[0].Deleted)
	assert.Equal(t, 1, results[1].Removed)
	assert.True(t, results[1].Deleted, "the mutating configuration consisted only of orphans")

	validating, err := clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx,
		webhookcontroller.ValidatingWebhookConfigurationName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Len(t, validating.Webhooks, 1)
	assert.Equal(t, pruneEntryName(pruneAliveNS), validating.Webhooks[0].Name)

	_, err = clientset.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(ctx,
		webhookcontroller.MutatingWebhookConfigurationName, metav1.GetOptions{})
	assert.True(t, k8serrors.IsNotFound(err), "the emptied configuration is deleted")

	again, err := applyWebhookPrune(ctx, clientset, opts)
	require.NoError(t, err)
	require.Len(t, again, 1)
	assert.Zero(t, again[0].Removed, "a repeated run finds nothing")
}

// TestApplyWebhookPrune_KeepEmpty — --keep-empty keeps the emptied configuration
// (needed when the object is created by GitOps and deleting it would diverge from the git state).
// Route: pruneValidatingConfig -> opts.keepEmpty -> Update instead of Delete
func TestApplyWebhookPrune_KeepEmpty(t *testing.T) {
	ctx := context.Background()

	clientset := k8sfake.NewClientset()
	_, err := clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Create(ctx,
		&admissionregistrationv1.ValidatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{Name: webhookcontroller.ValidatingWebhookConfigurationName},
			Webhooks:   []admissionregistrationv1.ValidatingWebhook{validatingPruneEntry(pruneDeadNS)},
		}, metav1.CreateOptions{})
	require.NoError(t, err)

	opts := &webhookPruneOptions{
		apply:     true,
		keepEmpty: true,
		configs:   []string{webhookcontroller.ValidatingWebhookConfigurationName},
		output:    "text",
	}

	results, err := applyWebhookPrune(ctx, clientset, opts)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, 1, results[0].Removed)
	assert.False(t, results[0].Deleted)

	cfg, err := clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx,
		webhookcontroller.ValidatingWebhookConfigurationName, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Empty(t, cfg.Webhooks)
}

// TestApplyWebhookPrune_OnlyNamespace — --only-namespace limits the cleanup: entries
// of other (even dead) namespaces are not touched, so as not to interfere with another incident.
// Route: planValidatingWebhooks/splitWebhooks -> namespaceSelected
func TestApplyWebhookPrune_OnlyNamespace(t *testing.T) {
	ctx := context.Background()
	clientset := newPruneCluster(t)

	opts := &webhookPruneOptions{
		apply:      true,
		configs:    []string{webhookcontroller.ValidatingWebhookConfigurationName},
		namespaces: []string{pruneDeadNS},
		output:     "text",
	}

	results, err := applyWebhookPrune(ctx, clientset, opts)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, 1, results[0].Removed)

	cfg, err := clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx,
		webhookcontroller.ValidatingWebhookConfigurationName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Len(t, cfg.Webhooks, 2)
	assert.Equal(t, pruneEntryName(pruneAliveNS), cfg.Webhooks[0].Name)
	assert.Equal(t, pruneEntryName(pruneClosingNS), cfg.Webhooks[1].Name)
}

// TestApplyWebhookPrune_RequireService — --require-service catches an entry whose namespace is alive
// but has no Service (a leftover of a failed installation). By default such an entry stays:
// a Service can be temporarily recreated, a namespace cannot.
// Route: pruneValidatingConfig -> admissionProbe.reason -> serviceMissing
func TestApplyWebhookPrune_RequireService(t *testing.T) {
	ctx := context.Background()

	newCluster := func(t *testing.T) *k8sfake.Clientset {
		t.Helper()

		clientset := k8sfake.NewClientset(
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: pruneAliveNS}},
		)
		_, err := clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Create(ctx,
			&admissionregistrationv1.ValidatingWebhookConfiguration{
				ObjectMeta: metav1.ObjectMeta{Name: webhookcontroller.ValidatingWebhookConfigurationName},
				Webhooks:   []admissionregistrationv1.ValidatingWebhook{validatingPruneEntry(pruneAliveNS)},
			}, metav1.CreateOptions{})
		require.NoError(t, err)

		return clientset
	}

	t.Run("service_check_off", func(t *testing.T) {
		clientset := newCluster(t)

		results, err := applyWebhookPrune(ctx, clientset, &webhookPruneOptions{
			apply:   true,
			configs: []string{webhookcontroller.ValidatingWebhookConfigurationName},
			output:  "text",
		})
		require.NoError(t, err)
		require.Len(t, results, 1)
		assert.Zero(t, results[0].Removed)
	})

	t.Run("service_check_on", func(t *testing.T) {
		clientset := newCluster(t)

		results, err := applyWebhookPrune(ctx, clientset, &webhookPruneOptions{
			apply:          true,
			requireService: true,
			configs:        []string{webhookcontroller.ValidatingWebhookConfigurationName},
			output:         "text",
		})
		require.NoError(t, err)
		require.Len(t, results, 1)
		assert.Equal(t, 1, results[0].Removed)
		assert.True(t, results[0].Deleted)
	})
}

// TestApplyWebhookPrune_ForceNamespace — --force-namespace treats the entries of the selected
// namespace as orphans even while the namespace and its Service are alive: the chart's post-delete
// hook removes the release, not the namespace, so "alive" is the normal state there.
// Route: splitWebhooks -> admissionProbe.reason -> p.force
func TestApplyWebhookPrune_ForceNamespace(t *testing.T) {
	ctx := context.Background()
	clientset := newPruneCluster(t)

	opts := &webhookPruneOptions{
		apply:          true,
		configs:        []string{webhookcontroller.ValidatingWebhookConfigurationName},
		namespaces:     []string{pruneAliveNS},
		forceNamespace: true,
		output:         "text",
	}

	results, err := applyWebhookPrune(ctx, clientset, opts)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, 1, results[0].Removed, "the alive namespace is selected, the others are filtered out")
	assert.False(t, results[0].Deleted, "entries of the other namespaces stay")

	cfg, err := clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx,
		webhookcontroller.ValidatingWebhookConfigurationName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Len(t, cfg.Webhooks, 2)
	assert.Equal(t, pruneEntryName(pruneClosingNS), cfg.Webhooks[0].Name)
	assert.Equal(t, pruneEntryName(pruneDeadNS), cfg.Webhooks[1].Name)
}

// TestWebhookPruneOptions_ForceNamespaceNeedsOnlyNamespace — without --only-namespace the force
// flag would select nothing: every entry of every namespace would look forced. It is rejected
// before the cluster is touched.
// Route: webhookPruneOptions.validate
func TestWebhookPruneOptions_ForceNamespaceNeedsOnlyNamespace(t *testing.T) {
	opts := &webhookPruneOptions{
		forceNamespace: true,
		configs:        []string{webhookcontroller.ValidatingWebhookConfigurationName},
		output:         "text",
	}

	err := opts.validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--force-namespace requires --only-namespace")
}

// TestApplyWebhookPrune_AbortsOnAPIFailure — a namespace read error (RBAC, network) must not
// be treated as "the namespace is deleted": otherwise --apply would wipe entries of live instances.
// Route: admissionProbe.namespace -> error -> applyWebhookPrune returns it without changing anything
func TestApplyWebhookPrune_AbortsOnAPIFailure(t *testing.T) {
	ctx := context.Background()
	clientset := newPruneCluster(t)

	clientset.PrependReactor("get", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom: forbidden")
	})

	opts := &webhookPruneOptions{
		apply:   true,
		configs: []string{webhookcontroller.ValidatingWebhookConfigurationName},
		output:  "text",
	}

	_, err := applyWebhookPrune(ctx, clientset, opts)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "boom: forbidden")

	cfg, err := clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx,
		webhookcontroller.ValidatingWebhookConfigurationName, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Len(t, cfg.Webhooks, 3, "on a read error the configuration is not changed")
}

// TestPlanWebhookPrune_MissingConfig — a missing configuration is not an error: the installation
// may not exist at all.
// Route: planWebhookPrune -> NotFound in planValidatingWebhooks/planMutatingWebhooks
func TestPlanWebhookPrune_MissingConfig(t *testing.T) {
	ctx := context.Background()
	clientset := k8sfake.NewClientset()

	opts := &webhookPruneOptions{configs: []string{"absent-webhooks"}, output: "text"}

	plans, err := planWebhookPrune(ctx, clientset, opts)
	require.NoError(t, err)
	require.Len(t, plans, 1)
	assert.False(t, plans[0].Found)

	results, err := applyWebhookPrune(ctx, clientset, opts)
	require.NoError(t, err)
	assert.Empty(t, results)
}

// TestApplyWebhookPrune_DeleteFailureIsReported — a delete error of the emptied configuration
// must be an error, not "deleted": otherwise --apply reports success while leaving garbage.
// The flip side is NotFound on delete: the configuration was removed concurrently, that is success.
// Route: pruneValidatingConfig -> Delete -> k8s_errors.IsNotFound
func TestApplyWebhookPrune_DeleteFailureIsReported(t *testing.T) {
	ctx := context.Background()

	newCluster := func(t *testing.T) *k8sfake.Clientset {
		t.Helper()

		clientset := k8sfake.NewClientset()

		_, err := clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Create(ctx,
			&admissionregistrationv1.ValidatingWebhookConfiguration{
				ObjectMeta: metav1.ObjectMeta{Name: webhookcontroller.ValidatingWebhookConfigurationName},
				Webhooks:   []admissionregistrationv1.ValidatingWebhook{validatingPruneEntry(pruneDeadNS)},
			}, metav1.CreateOptions{})
		require.NoError(t, err)

		return clientset
	}

	t.Run("delete_error_is_reported", func(t *testing.T) {
		clientset := newCluster(t)

		clientset.PrependReactor("delete", "validatingwebhookconfigurations", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("boom: forbidden")
		})

		results, err := applyWebhookPrune(ctx, clientset, &webhookPruneOptions{
			apply:   true,
			configs: []string{webhookcontroller.ValidatingWebhookConfigurationName},
			output:  "text",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "boom: forbidden")
		assert.Empty(t, results, "a failed delete must not get into the report as a success")
	})

	t.Run("delete_notfound_is_success", func(t *testing.T) {
		clientset := newCluster(t)

		clientset.PrependReactor("delete", "validatingwebhookconfigurations", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, k8serrors.NewNotFound(
				schema.GroupResource{Group: "admissionregistration.k8s.io", Resource: "validatingwebhookconfigurations"},
				webhookcontroller.ValidatingWebhookConfigurationName)
		})

		results, err := applyWebhookPrune(ctx, clientset, &webhookPruneOptions{
			apply:   true,
			configs: []string{webhookcontroller.ValidatingWebhookConfigurationName},
			output:  "text",
		})
		require.NoError(t, err)
		require.Len(t, results, 1)
		assert.True(t, results[0].Deleted, "the configuration was deleted concurrently — this is not an error")
	})
}

// TestPrintWebhookPrunePlan_Formats — the json plan stays machine-readable (for CI checks),
// text lists the entries and reasons.
// Route: printWebhookPrunePlan -> printWebhookPrunePlanText
func TestPrintWebhookPrunePlan_Formats(t *testing.T) {
	plans := []webhookConfigPlan{{
		Kind:      string(validatingWebhookConfig),
		Name:      webhookcontroller.ValidatingWebhookConfigurationName,
		Found:     true,
		DeleteAll: false,
		Orphans: []webhookOrphan{{
			Name:      pruneEntryName(pruneDeadNS),
			Namespace: pruneDeadNS,
			Service:   pruneService,
			Reason:    fmt.Sprintf("namespace %q not found", pruneDeadNS),
		}},
	}}

	var raw bytes.Buffer
	require.NoError(t, printWebhookPrunePlan(&raw, "json", plans))

	var decoded []webhookConfigPlan
	require.NoError(t, json.Unmarshal(raw.Bytes(), &decoded))
	require.Len(t, decoded, 1)
	assert.Equal(t, pruneEntryName(pruneDeadNS), decoded[0].Orphans[0].Name)

	var text bytes.Buffer
	require.NoError(t, printWebhookPrunePlan(&text, "text", plans))
	assert.Contains(t, text.String(), pruneEntryName(pruneDeadNS))
	assert.Contains(t, text.String(), pruneDeadNS+"/"+pruneService)

	var yamlOut bytes.Buffer
	require.NoError(t, printWebhookPrunePlan(&yamlOut, "yaml", plans))
	assert.Contains(t, yamlOut.String(), "orphans:")

	require.Error(t, printWebhookPrunePlan(&bytes.Buffer{}, "xml", plans))
}
