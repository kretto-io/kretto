package k8s

import (
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

const (
	// NetworkPolicyNamePrefix is the name prefix of a generated NetworkPolicy
	NetworkPolicyNamePrefix = "networkpolicy-"

	// The job pod label the podSelector of a generated policy is built from. The owner key and
	// value are a package-wide contract (see owner.go)
	networkPolicyJobTypeLabelKey = "job_type"

	// The CoreDNS address allowed for DNS egress
	networkPolicyDNSPort = 53
)

// NetworkPolicyName returns the NetworkPolicy name of an Action
func NetworkPolicyName(actionName string) string {
	return NetworkPolicyNamePrefix + actionName
}

// NetworkPolicyEnabled reports whether network isolation is requested for the Action
func NetworkPolicyEnabled(metadata actionv1.ActionSpec) bool {
	return metadata.Spec != nil && metadata.Spec.NetworkPolicy != nil && metadata.Spec.NetworkPolicy.Enabled
}

func PrepareNetworkPolicy(actionName string, metadata actionv1.ActionSpec, ownerReference metav1.OwnerReference) *networkingv1.NetworkPolicy {
	if metadata.Spec == nil || metadata.Spec.NetworkPolicy == nil {
		return nil
	}

	cfg := metadata.Spec.NetworkPolicy
	if !cfg.Enabled {
		return nil
	}

	jobType := sanitizeLabelValue(actionName)

	policyTypes := []networkingv1.PolicyType{networkingv1.PolicyTypeEgress}
	if cfg.RestrictIngress {
		policyTypes = append(policyTypes, networkingv1.PolicyTypeIngress)
	}

	var ownerReferences []metav1.OwnerReference
	if ownerReference.UID != "" {
		ownerReferences = []metav1.OwnerReference{ownerReference}
	}

	return &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name: NetworkPolicyName(actionName),
			Labels: map[string]string{
				OwnerLabelKey:                OwnerLabelValue,
				networkPolicyJobTypeLabelKey: jobType,
			},
			OwnerReferences: ownerReferences,
		},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{
				MatchLabels: map[string]string{
					OwnerLabelKey:                OwnerLabelValue,
					networkPolicyJobTypeLabelKey: jobType,
				},
			},
			PolicyTypes: policyTypes,
			Egress:      buildNetworkPolicyEgressRules(cfg),
			Ingress:     buildNetworkPolicyIngressRules(cfg),
		},
	}
}

// buildNetworkPolicyEgressRules builds the egress rules. An empty result means a full
// default-deny egress
func buildNetworkPolicyEgressRules(cfg *actionv1.NetworkPolicyConfig) []networkingv1.NetworkPolicyEgressRule {
	rules := make([]networkingv1.NetworkPolicyEgressRule, 0, 3+len(cfg.AllowEgressToNamespaces)+len(cfg.AllowEgressToCIDRs))

	if allowSameNamespace(cfg) {
		rules = append(rules, networkingv1.NetworkPolicyEgressRule{
			To: []networkingv1.NetworkPolicyPeer{
				{PodSelector: &metav1.LabelSelector{}},
			},
		})
	}

	if allowDNS(cfg) {
		udpPort := intstr.FromInt32(networkPolicyDNSPort)
		tcpPort := intstr.FromInt32(networkPolicyDNSPort)

		rules = append(rules, networkingv1.NetworkPolicyEgressRule{
			To: []networkingv1.NetworkPolicyPeer{
				{
					NamespaceSelector: &metav1.LabelSelector{
						MatchLabels: map[string]string{corev1.LabelMetadataName: "kube-system"},
					},
					PodSelector: &metav1.LabelSelector{
						MatchLabels: map[string]string{"k8s-app": "kube-dns"},
					},
				},
			},
			Ports: []networkingv1.NetworkPolicyPort{
				{Protocol: ptr.To(corev1.ProtocolUDP), Port: &udpPort},
				{Protocol: ptr.To(corev1.ProtocolTCP), Port: &tcpPort},
			},
		})
	}

	ports := networkPolicyEgressPorts(cfg)

	for _, namespace := range cfg.AllowEgressToNamespaces {
		rules = append(rules, networkingv1.NetworkPolicyEgressRule{
			To: []networkingv1.NetworkPolicyPeer{
				{
					NamespaceSelector: &metav1.LabelSelector{
						MatchLabels: map[string]string{corev1.LabelMetadataName: namespace},
					},
				},
			},
			Ports: ports,
		})
	}

	for _, cidr := range cfg.AllowEgressToCIDRs {
		rules = append(rules, networkingv1.NetworkPolicyEgressRule{
			To: []networkingv1.NetworkPolicyPeer{
				{
					IPBlock: &networkingv1.IPBlock{CIDR: cidr},
				},
			},
			Ports: ports,
		})
	}

	if cfg.AllowEgressToAPIServer {
		rules = append(rules, networkingv1.NetworkPolicyEgressRule{
			To: []networkingv1.NetworkPolicyPeer{
				{
					NamespaceSelector: &metav1.LabelSelector{
						MatchLabels: map[string]string{corev1.LabelMetadataName: "default"},
					},
				},
			},
			Ports: []networkingv1.NetworkPolicyPort{
				{
					Protocol: ptr.To(corev1.ProtocolTCP),
					Port:     ptr.To(intstr.FromInt32(443)),
				},
			},
		})
	}

	return rules
}

// buildNetworkPolicyIngressRules with RestrictIngress=true allows inbound traffic from the
// pods of its own namespace only; otherwise ingress is unrestricted
func buildNetworkPolicyIngressRules(cfg *actionv1.NetworkPolicyConfig) []networkingv1.NetworkPolicyIngressRule {
	if !cfg.RestrictIngress || !allowSameNamespace(cfg) {
		return nil
	}

	return []networkingv1.NetworkPolicyIngressRule{
		{
			From: []networkingv1.NetworkPolicyPeer{
				{PodSelector: &metav1.LabelSelector{}},
			},
		},
	}
}

// allowSameNamespace treats nil as the default true
func allowSameNamespace(cfg *actionv1.NetworkPolicyConfig) bool {
	return cfg.AllowSameNamespace == nil || *cfg.AllowSameNamespace
}

// allowDNS treats nil as the default true
func allowDNS(cfg *actionv1.NetworkPolicyConfig) bool {
	return cfg.AllowDNS == nil || *cfg.AllowDNS
}

// networkPolicyEgressPorts turns the allowed port list into NetworkPolicy rules
func networkPolicyEgressPorts(cfg *actionv1.NetworkPolicyConfig) []networkingv1.NetworkPolicyPort {
	if len(cfg.AllowEgressPorts) == 0 {
		return nil
	}

	ports := make([]networkingv1.NetworkPolicyPort, 0, len(cfg.AllowEgressPorts))
	for _, port := range cfg.AllowEgressPorts {
		ports = append(ports, networkingv1.NetworkPolicyPort{
			Protocol: ptr.To(corev1.ProtocolTCP),
			Port:     ptr.To(intstr.FromInt32(port)),
		})
	}

	return ports
}
