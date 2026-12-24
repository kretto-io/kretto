package v1alpha1

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// actionWithNetworkPolicy builds a valid Action with the given isolation configuration
func actionWithNetworkPolicy(cfg *actionv1.NetworkPolicyConfig) *actionv1.Action {
	return &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "test"},
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				Container:     &actionv1.Container{Name: "main", Image: "nginx:latest"},
				NetworkPolicy: cfg,
			},
		},
	}
}

// TestValidateNetworkPolicy_BlocksAllTraffic checks rejection of a configuration
// that blocks all traffic without a single allowance.
// Route: ValidateCreate -> actionrules.Validate -> validateSpec -> validateNetworkPolicy
func TestValidateNetworkPolicy_BlocksAllTraffic(t *testing.T) {
	validator := &ActionValidator{}
	action := actionWithNetworkPolicy(&actionv1.NetworkPolicyConfig{
		Enabled:            true,
		AllowSameNamespace: ptr.To(false),
		AllowDNS:           ptr.To(false),
	})

	_, err := validator.ValidateCreate(context.Background(), action)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "blocks all traffic")
}

// TestValidateNetworkPolicy_InvalidCIDR checks rejection of an invalid CIDR.
// Route: validateNetworkPolicy -> allowEgressToCIDRs
func TestValidateNetworkPolicy_InvalidCIDR(t *testing.T) {
	validator := &ActionValidator{}
	action := actionWithNetworkPolicy(&actionv1.NetworkPolicyConfig{
		Enabled:            true,
		AllowEgressToCIDRs: []string{"not-a-cidr"},
	})

	_, err := validator.ValidateCreate(context.Background(), action)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid CIDR")
}

// TestValidateNetworkPolicy_BroadCIDRRejected checks that a "whole address space" CIDR
// is rejected: "allow everything" is expressed by enabled=false, not by a rule.
// Route: validateNetworkPolicy -> allowEgressToCIDRs (/0)
func TestValidateNetworkPolicy_BroadCIDRRejected(t *testing.T) {
	tests := []struct {
		name string
		cidr string
	}{
		{name: "all ipv4", cidr: "0.0.0.0/0"},
		{name: "all ipv6", cidr: "::/0"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			validator := &ActionValidator{}
			action := actionWithNetworkPolicy(&actionv1.NetworkPolicyConfig{
				Enabled:            true,
				AllowEgressToCIDRs: []string{tt.cidr},
			})

			_, err := validator.ValidateCreate(context.Background(), action)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "covers the whole address space")
		})
	}
}

// TestValidateNetworkPolicy_InvalidNamespace checks rejection of an invalid namespace name.
// Route: validateNetworkPolicy -> allowEgressToNamespaces
func TestValidateNetworkPolicy_InvalidNamespace(t *testing.T) {
	validator := &ActionValidator{}
	action := actionWithNetworkPolicy(&actionv1.NetworkPolicyConfig{
		Enabled:                 true,
		AllowEgressToNamespaces: []string{"Bad_Namespace"},
	})

	_, err := validator.ValidateCreate(context.Background(), action)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid namespace")
}

// TestValidateNetworkPolicy_PortOutOfRange checks rejection for ports outside the 1..65535 range.
// Route: validateNetworkPolicy -> allowEgressPorts
func TestValidateNetworkPolicy_PortOutOfRange(t *testing.T) {
	tests := []struct {
		name string
		port int32
	}{
		{name: "zero", port: 0},
		{name: "too big", port: 70000},
		{name: "negative", port: -1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			validator := &ActionValidator{}
			action := actionWithNetworkPolicy(&actionv1.NetworkPolicyConfig{
				Enabled:          true,
				AllowEgressPorts: []int32{tt.port},
			})

			_, err := validator.ValidateCreate(context.Background(), action)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "out of range")
		})
	}
}

// TestValidateNetworkPolicy_ValidConfig checks successful validation of a valid configuration.
// Route: validateNetworkPolicy -> nil
func TestValidateNetworkPolicy_ValidConfig(t *testing.T) {
	validator := &ActionValidator{}
	action := actionWithNetworkPolicy(&actionv1.NetworkPolicyConfig{
		Enabled:                 true,
		AllowEgressToNamespaces: []string{"monitoring"},
		AllowEgressToCIDRs:      []string{"10.0.0.0/8"},
		AllowEgressPorts:        []int32{443, 8080},
		AllowEgressToAPIServer:  true,
	})

	_, err := validator.ValidateCreate(context.Background(), action)
	require.NoError(t, err)
}

// TestValidateNetworkPolicy_DisabledSkipsChecks checks that a disabled policy is not validated.
// Route: validateNetworkPolicy(enabled=false) -> nil
func TestValidateNetworkPolicy_DisabledSkipsChecks(t *testing.T) {
	validator := &ActionValidator{}
	action := actionWithNetworkPolicy(&actionv1.NetworkPolicyConfig{
		Enabled:            false,
		AllowSameNamespace: ptr.To(false),
		AllowDNS:           ptr.To(false),
	})

	_, err := validator.ValidateCreate(context.Background(), action)
	require.NoError(t, err)
}
