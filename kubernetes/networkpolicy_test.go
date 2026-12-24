package k8s

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// actionSpecWithNetworkPolicy builds an ActionSpec with the given isolation config
func actionSpecWithNetworkPolicy(cfg *actionv1.NetworkPolicyConfig) actionv1.ActionSpec {
	return actionv1.ActionSpec{
		Spec: &actionv1.SpecConfig{NetworkPolicy: cfg},
	}
}

func testNetworkPolicyOwnerRef() metav1.OwnerReference {
	return metav1.OwnerReference{
		APIVersion: "apps/v1",
		Kind:       "Deployment",
		Name:       "kretto",
		UID:        "test-uid",
	}
}

// TestNetworkPolicyName checks forming the NetworkPolicy name from the Action name.
// Route: NetworkPolicyName(actionName) -> "networkpolicy-<name>"
func TestNetworkPolicyName(t *testing.T) {
	assert.Equal(t, "networkpolicy-video-processing", NetworkPolicyName("video-processing"))
}

// TestNetworkPolicyEnabled checks detecting the network isolation request.
// Route: NetworkPolicyEnabled(ActionSpec) -> bool
func TestNetworkPolicyEnabled(t *testing.T) {
	tests := []struct {
		name     string
		spec     actionv1.ActionSpec
		expected bool
	}{
		{name: "nil spec", spec: actionv1.ActionSpec{}, expected: false},
		{name: "nil networkPolicy", spec: actionv1.ActionSpec{Spec: &actionv1.SpecConfig{}}, expected: false},
		{name: "disabled", spec: actionSpecWithNetworkPolicy(&actionv1.NetworkPolicyConfig{Enabled: false}), expected: false},
		{name: "enabled", spec: actionSpecWithNetworkPolicy(&actionv1.NetworkPolicyConfig{Enabled: true}), expected: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, NetworkPolicyEnabled(tt.spec))
		})
	}
}

// TestPrepareNetworkPolicy_NotRequested checks that without an isolation request no policy is created.
// Route: PrepareNetworkPolicy -> nil (no spec / no networkPolicy / enabled=false)
func TestPrepareNetworkPolicy_NotRequested(t *testing.T) {
	tests := []struct {
		name string
		spec actionv1.ActionSpec
	}{
		{name: "nil spec", spec: actionv1.ActionSpec{}},
		{name: "nil networkPolicy", spec: actionv1.ActionSpec{Spec: &actionv1.SpecConfig{}}},
		{name: "disabled", spec: actionSpecWithNetworkPolicy(&actionv1.NetworkPolicyConfig{Enabled: false})},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Nil(t, PrepareNetworkPolicy("test-action", tt.spec, testNetworkPolicyOwnerRef()))
		})
	}
}

// TestPrepareNetworkPolicy_DefaultRules checks the default policy: egress-only,
// traffic within the namespace and DNS is allowed, podSelector by job pod labels.
// Route: PrepareNetworkPolicy(enabled) -> NetworkPolicy{Egress: [same-namespace, dns]}
func TestPrepareNetworkPolicy_DefaultRules(t *testing.T) {
	spec := actionSpecWithNetworkPolicy(&actionv1.NetworkPolicyConfig{Enabled: true})

	policy := PrepareNetworkPolicy("video-processing", spec, testNetworkPolicyOwnerRef())
	require.NotNil(t, policy)

	assert.Equal(t, "networkpolicy-video-processing", policy.Name)
	assert.Equal(t, []networkingv1.PolicyType{networkingv1.PolicyTypeEgress}, policy.Spec.PolicyTypes)
	assert.Empty(t, policy.Spec.Ingress)

	expectedSelector := map[string]string{
		"owner":    "kretto",
		"job_type": "video-processing",
	}
	assert.Equal(t, expectedSelector, policy.Spec.PodSelector.MatchLabels)
	assert.Equal(t, expectedSelector, policy.Labels)
	require.Len(t, policy.OwnerReferences, 1)
	assert.Equal(t, testNetworkPolicyOwnerRef(), policy.OwnerReferences[0])

	require.Len(t, policy.Spec.Egress, 2)

	// The first rule — the whole namespace
	sameNamespaceRule := policy.Spec.Egress[0]
	require.Len(t, sameNamespaceRule.To, 1)
	require.NotNil(t, sameNamespaceRule.To[0].PodSelector)
	assert.Empty(t, sameNamespaceRule.To[0].PodSelector.MatchLabels)
	assert.Nil(t, sameNamespaceRule.To[0].NamespaceSelector)

	// The second rule — DNS to CoreDNS
	dnsRule := policy.Spec.Egress[1]
	require.Len(t, dnsRule.To, 1)
	require.NotNil(t, dnsRule.To[0].NamespaceSelector)
	require.NotNil(t, dnsRule.To[0].PodSelector)
	assert.Equal(t, "kube-system", dnsRule.To[0].NamespaceSelector.MatchLabels[corev1.LabelMetadataName])
	assert.Equal(t, "kube-dns", dnsRule.To[0].PodSelector.MatchLabels["k8s-app"])
	require.Len(t, dnsRule.Ports, 2)
	assert.Equal(t, corev1.ProtocolUDP, *dnsRule.Ports[0].Protocol)
	assert.Equal(t, corev1.ProtocolTCP, *dnsRule.Ports[1].Protocol)
	assert.Equal(t, int32(53), dnsRule.Ports[0].Port.IntVal)
	assert.Equal(t, int32(53), dnsRule.Ports[1].Port.IntVal)
}

// TestPrepareNetworkPolicy_AllowSameNamespaceFalse checks disabling access within the namespace.
// Route: PrepareNetworkPolicy(allowSameNamespace=false) -> DNS rule only
func TestPrepareNetworkPolicy_AllowSameNamespaceFalse(t *testing.T) {
	spec := actionSpecWithNetworkPolicy(&actionv1.NetworkPolicyConfig{
		Enabled:            true,
		AllowSameNamespace: ptr.To(false),
	})

	policy := PrepareNetworkPolicy("test-action", spec, testNetworkPolicyOwnerRef())
	require.NotNil(t, policy)
	require.Len(t, policy.Spec.Egress, 1)
	require.Len(t, policy.Spec.Egress[0].To, 1)
	assert.NotNil(t, policy.Spec.Egress[0].To[0].NamespaceSelector)
}

// TestPrepareNetworkPolicy_AllowDNSFalse checks disabling the DNS rule.
// Route: PrepareNetworkPolicy(allowDNS=false) -> only in-namespace rules
func TestPrepareNetworkPolicy_AllowDNSFalse(t *testing.T) {
	spec := actionSpecWithNetworkPolicy(&actionv1.NetworkPolicyConfig{
		Enabled:  true,
		AllowDNS: ptr.To(false),
	})

	policy := PrepareNetworkPolicy("test-action", spec, testNetworkPolicyOwnerRef())
	require.NotNil(t, policy)
	require.Len(t, policy.Spec.Egress, 1)
	require.Len(t, policy.Spec.Egress[0].To, 1)
	assert.Nil(t, policy.Spec.Egress[0].To[0].NamespaceSelector)
	assert.Empty(t, policy.Spec.Egress[0].To[0].PodSelector.MatchLabels)
}

// TestPrepareNetworkPolicy_BlocksAllEgress checks full default-deny egress.
// Route: PrepareNetworkPolicy(allowSameNamespace=false, allowDNS=false) -> empty egress
func TestPrepareNetworkPolicy_BlocksAllEgress(t *testing.T) {
	spec := actionSpecWithNetworkPolicy(&actionv1.NetworkPolicyConfig{
		Enabled:            true,
		AllowSameNamespace: ptr.To(false),
		AllowDNS:           ptr.To(false),
	})

	policy := PrepareNetworkPolicy("test-action", spec, testNetworkPolicyOwnerRef())
	require.NotNil(t, policy)
	assert.Empty(t, policy.Spec.Egress)
}

// TestPrepareNetworkPolicy_AllowEgressToNamespaces checks the egress rule to a specific namespace.
// Route: PrepareNetworkPolicy(allowEgressToNamespaces) -> peer{namespaceSelector: kubernetes.io/metadata.name}
func TestPrepareNetworkPolicy_AllowEgressToNamespaces(t *testing.T) {
	spec := actionSpecWithNetworkPolicy(&actionv1.NetworkPolicyConfig{
		Enabled:                 true,
		AllowEgressToNamespaces: []string{"monitoring"},
	})

	policy := PrepareNetworkPolicy("test-action", spec, testNetworkPolicyOwnerRef())
	require.NotNil(t, policy)
	require.Len(t, policy.Spec.Egress, 3)

	rule := policy.Spec.Egress[2]
	require.Len(t, rule.To, 1)
	require.NotNil(t, rule.To[0].NamespaceSelector)
	assert.Equal(t, "monitoring", rule.To[0].NamespaceSelector.MatchLabels[corev1.LabelMetadataName])
	assert.Nil(t, rule.To[0].PodSelector)
	assert.Nil(t, rule.To[0].IPBlock)
	assert.Empty(t, rule.Ports)
}

// TestPrepareNetworkPolicy_AllowEgressToCIDR checks the egress rule to a specific CIDR.
// Route: PrepareNetworkPolicy(allowEgressToCIDRs) -> peer{ipBlock.cidr}
func TestPrepareNetworkPolicy_AllowEgressToCIDR(t *testing.T) {
	spec := actionSpecWithNetworkPolicy(&actionv1.NetworkPolicyConfig{
		Enabled:            true,
		AllowEgressToCIDRs: []string{"10.0.0.0/8"},
	})

	policy := PrepareNetworkPolicy("test-action", spec, testNetworkPolicyOwnerRef())
	require.NotNil(t, policy)
	require.Len(t, policy.Spec.Egress, 3)

	rule := policy.Spec.Egress[2]
	require.Len(t, rule.To, 1)
	require.NotNil(t, rule.To[0].IPBlock)
	assert.Equal(t, "10.0.0.0/8", rule.To[0].IPBlock.CIDR)
	assert.Nil(t, rule.To[0].NamespaceSelector)
}

// TestPrepareNetworkPolicy_AllowEgressPorts checks that allowEgressPorts applies only
// to new destinations (namespace/CIDR), not to same-namespace and DNS.
// Route: networkPolicyEgressPorts -> Ports of namespace/CIDR rules
func TestPrepareNetworkPolicy_AllowEgressPorts(t *testing.T) {
	spec := actionSpecWithNetworkPolicy(&actionv1.NetworkPolicyConfig{
		Enabled:                 true,
		AllowEgressToNamespaces: []string{"monitoring"},
		AllowEgressToCIDRs:      []string{"10.0.0.0/8"},
		AllowEgressPorts:        []int32{8080, 8443},
	})

	policy := PrepareNetworkPolicy("test-action", spec, testNetworkPolicyOwnerRef())
	require.NotNil(t, policy)
	require.Len(t, policy.Spec.Egress, 4)

	// same-namespace and DNS do not change their logic
	assert.Empty(t, policy.Spec.Egress[0].Ports)
	require.Len(t, policy.Spec.Egress[1].Ports, 2)

	// namespace and CIDR — the given ports, TCP
	for _, idx := range []int{2, 3} {
		require.Len(t, policy.Spec.Egress[idx].Ports, 2)
		assert.Equal(t, int32(8080), policy.Spec.Egress[idx].Ports[0].Port.IntVal)
		assert.Equal(t, int32(8443), policy.Spec.Egress[idx].Ports[1].Port.IntVal)
		assert.Equal(t, corev1.ProtocolTCP, *policy.Spec.Egress[idx].Ports[0].Protocol)
	}
}

// TestPrepareNetworkPolicy_APIServerShortcut checks the Kubernetes API access shortcut.
// Route: PrepareNetworkPolicy(allowEgressToAPIServer) -> peer{namespaceSelector: default}, port 443
func TestPrepareNetworkPolicy_APIServerShortcut(t *testing.T) {
	spec := actionSpecWithNetworkPolicy(&actionv1.NetworkPolicyConfig{
		Enabled:                true,
		AllowEgressToAPIServer: true,
	})

	policy := PrepareNetworkPolicy("test-action", spec, testNetworkPolicyOwnerRef())
	require.NotNil(t, policy)
	require.Len(t, policy.Spec.Egress, 3)

	rule := policy.Spec.Egress[2]
	require.Len(t, rule.To, 1)
	require.NotNil(t, rule.To[0].NamespaceSelector)

	// the kubernetes Service lives in the default namespace, not kube-system
	assert.Equal(t, "default", rule.To[0].NamespaceSelector.MatchLabels[corev1.LabelMetadataName])
	require.Len(t, rule.Ports, 1)
	assert.Equal(t, corev1.ProtocolTCP, *rule.Ports[0].Protocol)
	assert.Equal(t, int32(443), rule.Ports[0].Port.IntVal)
}

// TestPrepareNetworkPolicy_NoUserControlledSelectors checks the invariant: a destination is set
// only with concrete values; there are no free-form namespace selectors in the rules.
// Route: PrepareNetworkPolicy(namespaces/CIDRs/API) -> namespaceSelector only by kubernetes.io/metadata.name
func TestPrepareNetworkPolicy_NoUserControlledSelectors(t *testing.T) {
	spec := actionSpecWithNetworkPolicy(&actionv1.NetworkPolicyConfig{
		Enabled:                 true,
		AllowEgressToNamespaces: []string{"monitoring"},
		AllowEgressToCIDRs:      []string{"10.0.0.0/8"},
		AllowEgressToAPIServer:  true,
	})

	policy := PrepareNetworkPolicy("test-action", spec, testNetworkPolicyOwnerRef())
	require.NotNil(t, policy)

	for i, rule := range policy.Spec.Egress {
		for j, peer := range rule.To {
			if peer.NamespaceSelector == nil {
				continue
			}

			require.Len(t, peer.NamespaceSelector.MatchLabels, 1, "egress[%d].to[%d]: the namespace selector must be set by the operator", i, j)
			assert.Contains(t, peer.NamespaceSelector.MatchLabels, corev1.LabelMetadataName)
			assert.Empty(t, peer.NamespaceSelector.MatchExpressions)
		}
	}
}

// TestPrepareNetworkPolicy_RestrictIngress checks applying the policy to incoming traffic too.
// Route: PrepareNetworkPolicy(restrictIngress=true) -> PolicyTypes [Egress, Ingress] + ingress rule
func TestPrepareNetworkPolicy_RestrictIngress(t *testing.T) {
	spec := actionSpecWithNetworkPolicy(&actionv1.NetworkPolicyConfig{
		Enabled:         true,
		RestrictIngress: true,
	})

	policy := PrepareNetworkPolicy("test-action", spec, testNetworkPolicyOwnerRef())
	require.NotNil(t, policy)
	assert.Equal(t, []networkingv1.PolicyType{networkingv1.PolicyTypeEgress, networkingv1.PolicyTypeIngress}, policy.Spec.PolicyTypes)
	require.Len(t, policy.Spec.Ingress, 1)
	require.Len(t, policy.Spec.Ingress[0].From, 1)
	require.NotNil(t, policy.Spec.Ingress[0].From[0].PodSelector)
}

// TestPrepareNetworkPolicy_RestrictIngressWithoutSameNamespace checks deny-all ingress
// when restrictIngress=true and in-namespace access is disabled.
// Route: PrepareNetworkPolicy(restrictIngress=true, allowSameNamespace=false) -> empty ingress
func TestPrepareNetworkPolicy_RestrictIngressWithoutSameNamespace(t *testing.T) {
	spec := actionSpecWithNetworkPolicy(&actionv1.NetworkPolicyConfig{
		Enabled:            true,
		RestrictIngress:    true,
		AllowSameNamespace: ptr.To(false),
	})

	policy := PrepareNetworkPolicy("test-action", spec, testNetworkPolicyOwnerRef())
	require.NotNil(t, policy)
	assert.Contains(t, policy.Spec.PolicyTypes, networkingv1.PolicyTypeIngress)
	assert.Empty(t, policy.Spec.Ingress)
}

// TestPrepareNetworkPolicy_SanitizesLongActionName checks that the job_type value
// in the selector matches the sanitized pod label (63 character limit).
// Route: PrepareNetworkPolicy(longName) -> podSelector.job_type == sanitizeLabelValue(name)
func TestPrepareNetworkPolicy_SanitizesLongActionName(t *testing.T) {
	longName := "a" + strings.Repeat("b", 80)

	spec := actionSpecWithNetworkPolicy(&actionv1.NetworkPolicyConfig{Enabled: true})
	policy := PrepareNetworkPolicy(longName, spec, testNetworkPolicyOwnerRef())
	require.NotNil(t, policy)

	jobType := policy.Spec.PodSelector.MatchLabels["job_type"]
	assert.LessOrEqual(t, len(jobType), 63)
	assert.Equal(t, sanitizeLabelValue(longName), jobType)
}
