package manager

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"

	conf "github.com/kretto-io/kretto/config"
	webhookcontroller "github.com/kretto-io/kretto/internal/controller/webhook"
	"github.com/kretto-io/kretto/internal/testutil"
)

// actionWebhookEntries returns registry entries intercepting operation op
// on resources `actions` of the kretto.io/v1alpha1 group.
//
// Route: RegisterWebhooks -> WebhookRegistry -> []*WebhookConfig (validating)
func actionWebhookEntries(t *testing.T, entries []*webhookcontroller.WebhookConfig, op admissionregistrationv1.OperationType) []*webhookcontroller.WebhookConfig {
	t.Helper()

	var matched []*webhookcontroller.WebhookConfig

	for _, entry := range entries {
		if entry.Type != webhookcontroller.ValidatingWebhookType {
			continue
		}

		if entryHandles(entry, "actions", op) {
			matched = append(matched, entry)
		}
	}

	return matched
}

// entryHandles answers whether a webhook entry covers operation op on resource resource.
func entryHandles(entry *webhookcontroller.WebhookConfig, resource string, op admissionregistrationv1.OperationType) bool {
	for _, rule := range entry.Rules {
		if !slices.Contains(rule.APIGroups, "kretto.io") ||
			!slices.Contains(rule.APIVersions, "v1alpha1") ||
			!slices.Contains(rule.Resources, resource) {
			continue
		}

		if slices.Contains(rule.Operations, op) {
			return true
		}
	}

	return false
}

// TestRegisterWebhooks_ActionDeleteWarningsAreDelivered holds the contract: ValidateDelete warnings
// (`CronJob`/`Job`/executions without a result) are delivered to the client only
// when the Action deletion is actually intercepted by the validator. We check the
// cluster configuration itself (the registry is its only source), not the handler: the handler unit test
// was green the whole time while the Delete operation was absent from the rules.
//
// The second assertion is the failure policy: deletion must degrade into "no
// warnings", not into "no deletion" (GitOps-prune must not hang),
// so the Delete entry goes with FailurePolicy=Ignore, while Create/Update stay Fail.
//
// Route: RegisterWebhooks -> ValidatingWebhookConfiguration -> apiserver admission DELETE
func TestRegisterWebhooks_ActionDeleteWarningsAreDelivered(t *testing.T) {
	original := conf.Config
	t.Cleanup(func() { conf.Config = original })

	conf.Config = &conf.Configuration{}
	conf.Config.Kubernetes.Namespace = "dispatcher"

	registry := webhookcontroller.NewWebhookRegistry()
	RegisterWebhooks(registry, testutil.NewTestLogger(t))

	configs := registry.GetWebhooksByConfigName(webhookcontroller.ValidatingWebhookType)

	var entries []*webhookcontroller.WebhookConfig

	for _, registered := range configs {
		entries = append(entries, registered...)
	}

	deleteEntries := actionWebhookEntries(t, entries, admissionregistrationv1.Delete)
	require.Len(t, deleteEntries, 1,
		"Action deletion must be intercepted by exactly one entry: without it ValidateDelete is not called and warnings are not delivered")

	deleteEntry := deleteEntries[0]
	assert.Equal(t, "/validate-kretto-io-v1alpha1-action", deleteEntry.Path,
		"the deletion entry must go to the same handler as create/update: otherwise ValidateDelete will not build warnings")
	require.NotNil(t, deleteEntry.FailurePolicy,
		"the failure policy of the Delete entry must not stay default (Fail): a webhook unavailability window would hang Action deletion")
	assert.Equal(t, admissionregistrationv1.Ignore, *deleteEntry.FailurePolicy,
		"warnings are advisory: with the webhook unavailable deletion passes without them instead of being blocked")
	require.NotNil(t, deleteEntry.NamespaceSelector,
		"the webhook must be limited to the installation namespace")
	assert.Equal(t, map[string]string{"kubernetes.io/metadata.name": "dispatcher"}, deleteEntry.NamespaceSelector.MatchLabels)

	// Create/Update stay blocking: relaxing the policy for Delete must not
	// make Action validation fail-open.
	for _, op := range []admissionregistrationv1.OperationType{
		admissionregistrationv1.Create,
		admissionregistrationv1.Update,
	} {
		entriesWithOp := actionWebhookEntries(t, entries, op)
		require.NotEmpty(t, entriesWithOp, "Action validation on %s must not disappear", op)

		for _, entry := range entriesWithOp {
			if entry.FailurePolicy == nil {
				continue
			}

			assert.NotEqual(t, admissionregistrationv1.Ignore, *entry.FailurePolicy,
				"entry %q covers %s and must stay Fail: otherwise an invalid Action would pass with the webhook unavailable", entry.Name, op)
		}
	}
}
