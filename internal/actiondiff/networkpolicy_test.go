package actiondiff

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// newActionWithNetworkPolicy builds an Action with the given isolation configuration
func newActionWithNetworkPolicy(name string, cfg *actionv1.NetworkPolicyConfig) *actionv1.Action {
	return &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{NetworkPolicy: cfg},
		},
	}
}

// TestCompareActions_NetworkPolicyChange checks that a networkPolicy change gets into SpecChanges
// (otherwise the NetworkPolicy controller would not receive an event and would leave a stale policy).
// Route: CompareActions -> compareSpecs -> compareField("networkPolicy")
func TestCompareActions_NetworkPolicyChange(t *testing.T) {
	oldAction := newActionWithNetworkPolicy("test", &actionv1.NetworkPolicyConfig{Enabled: false})
	newAction := oldAction.DeepCopy()
	newAction.Spec.Spec.NetworkPolicy.Enabled = true

	diff := CompareActions(oldAction, newAction)

	require.NotNil(t, diff.ChangedAction)
	require.NotNil(t, diff.ChangedAction.SpecChanges)
	assert.Equal(t, "test", diff.ChangedAction.Action)
}

// TestCompareActions_NetworkPolicyAdded checks recording the addition of the networkPolicy block.
// Route: CompareActions -> compareSpecs -> compareField("networkPolicy") -> action "added"
func TestCompareActions_NetworkPolicyAdded(t *testing.T) {
	oldAction := newActionWithNetworkPolicy("test", nil)
	newAction := newActionWithNetworkPolicy("test", &actionv1.NetworkPolicyConfig{Enabled: true})

	diff := CompareActions(oldAction, newAction)

	require.NotNil(t, diff.ChangedAction)
	require.NotNil(t, diff.ChangedAction.SpecChanges)
	require.Len(t, diff.ChangedAction.SpecChanges.FieldChanges, 1)
	assert.Equal(t, "networkPolicy", diff.ChangedAction.SpecChanges.FieldChanges[0].Field)
	assert.Equal(t, "added", diff.ChangedAction.SpecChanges.FieldChanges[0].Action)
}

// TestCompareActions_NoNetworkPolicyChange checks there is no diff when isolation did not change.
// Route: CompareActions -> compareSpecs -> nil
func TestCompareActions_NoNetworkPolicyChange(t *testing.T) {
	oldAction := newActionWithNetworkPolicy("test", &actionv1.NetworkPolicyConfig{Enabled: true})
	newAction := oldAction.DeepCopy()

	diff := CompareActions(oldAction, newAction)

	assert.Nil(t, diff.ChangedAction)
}
