package controller

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"

	conf "github.com/kretto-io/kretto/config"
	webhookcontroller "github.com/kretto-io/kretto/internal/controller/webhook"
	"github.com/kretto-io/kretto/internal/testutil"
	kube "github.com/kretto-io/kretto/kubernetes"
)

// TestValidatingWebhook_RegisterWebhook checks that RegisterValidatingWebhookConfig registers
// two entries in ValidatingWebhookConfiguration:
//  1. CREATE with ObjectSelector owner=kretto;
//  2. UPDATE+DELETE without ObjectSelector (namespace-scoped) and with FailurePolicy=Ignore.
func TestValidatingWebhook_RegisterWebhook(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	manager := &webhookcontroller.ConfigManager{WebhookRegistry: webhookcontroller.NewWebhookRegistry()}

	RegisterValidatingWebhookConfig(manager, testutil.NewTestLogger(t))

	byConfigName := manager.WebhookRegistry.GetWebhooksByConfigName(webhookcontroller.ValidatingWebhookType)
	require.Len(t, byConfigName, 1)

	var webhooks []*webhookcontroller.WebhookConfig
	for _, wh := range byConfigName {
		webhooks = wh
	}
	require.Len(t, webhooks, 2)

	byName := make(map[string]*webhookcontroller.WebhookConfig, len(webhooks))
	for _, wh := range webhooks {
		byName[wh.Name] = wh
	}

	ns := conf.Config.Kubernetes.Namespace
	createName := fmt.Sprintf("kretto-job-validator.%s.svc", ns)
	updateName := fmt.Sprintf("kretto-job-update-validator.%s.svc", ns)

	createEntry := byName[createName]
	updateEntry := byName[updateName]

	require.NotNil(t, createEntry, "CREATE entry not found: %s", createName)
	require.NotNil(t, updateEntry, "UPDATE+DELETE entry not found: %s", updateName)

	// --- CREATE entry ---
	assert.Equal(t, webhookcontroller.ValidatingWebhookType, createEntry.Type)
	assert.Equal(t, "/job-validate", createEntry.Path)
	require.Len(t, createEntry.Rules, 1)
	assert.Equal(t, []admissionregistrationv1.OperationType{admissionregistrationv1.Create}, createEntry.Rules[0].Operations)
	assert.Equal(t, []string{"batch"}, createEntry.Rules[0].APIGroups)
	assert.Equal(t, []string{"v1"}, createEntry.Rules[0].APIVersions)
	assert.Equal(t, []string{"jobs"}, createEntry.Rules[0].Resources)
	require.NotNil(t, createEntry.Rules[0].Scope)
	assert.Equal(t, admissionregistrationv1.NamespacedScope, *createEntry.Rules[0].Scope)

	require.NotNil(t, createEntry.ObjectSelector)
	assert.Equal(t, kube.OwnerLabelValue, createEntry.ObjectSelector.MatchLabels[kube.OwnerLabelKey])
	require.NotNil(t, createEntry.NamespaceSelector)
	assert.Equal(t, ns, createEntry.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"])
	require.NotNil(t, createEntry.TimeoutSeconds)
	assert.Equal(t, int32(10), *createEntry.TimeoutSeconds)
	assert.Nil(t, createEntry.FailurePolicy)

	// --- UPDATE+DELETE entry ---
	assert.Equal(t, webhookcontroller.ValidatingWebhookType, updateEntry.Type)
	assert.Equal(t, "/job-validate", updateEntry.Path)
	require.Len(t, updateEntry.Rules, 1)
	assert.ElementsMatch(t,
		[]admissionregistrationv1.OperationType{admissionregistrationv1.Update, admissionregistrationv1.Delete},
		updateEntry.Rules[0].Operations,
	)
	assert.Equal(t, []string{"batch"}, updateEntry.Rules[0].APIGroups)
	assert.Equal(t, []string{"v1"}, updateEntry.Rules[0].APIVersions)
	assert.Equal(t, []string{"jobs"}, updateEntry.Rules[0].Resources)
	require.NotNil(t, updateEntry.Rules[0].Scope)
	assert.Equal(t, admissionregistrationv1.NamespacedScope, *updateEntry.Rules[0].Scope)

	assert.Nil(t, updateEntry.ObjectSelector, "the UPDATE/DELETE entry must be namespace-scoped without ObjectSelector")
	require.NotNil(t, updateEntry.NamespaceSelector)
	assert.Equal(t, ns, updateEntry.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"])
	require.NotNil(t, updateEntry.TimeoutSeconds)
	assert.Equal(t, int32(10), *updateEntry.TimeoutSeconds)
	require.NotNil(t, updateEntry.FailurePolicy)
	assert.Equal(t, admissionregistrationv1.Ignore, *updateEntry.FailurePolicy)
}
