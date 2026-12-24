package conf

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFeatureGatesValue_Set checks parsing of the --feature-gates flag in the "Key=true|false" format.
func TestFeatureGatesValue_Set(t *testing.T) {
	m := map[string]bool{}
	f := &featureGatesValue{m: &m}

	err := f.Set("SidecarContainers=true,Other=false,Third=true")
	require.NoError(t, err)

	assert.True(t, m["SidecarContainers"])
	assert.False(t, m["Other"])
	assert.True(t, m["Third"])
}

// TestFeatureGatesValue_Set_Empty checks that an empty string does not break parsing.
func TestFeatureGatesValue_Set_Empty(t *testing.T) {
	m := map[string]bool{}
	f := &featureGatesValue{m: &m}

	require.NoError(t, f.Set(""))
	assert.Empty(t, m)
}

// TestFeatureGatesValue_Set_Invalid checks rejection of an invalid format.
func TestFeatureGatesValue_Set_Invalid(t *testing.T) {
	tests := []struct {
		name  string
		value string
	}{
		{name: "missing equals", value: "SidecarContainers"},
		{name: "invalid bool", value: "SidecarContainers=yes"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := map[string]bool{}
			f := &featureGatesValue{m: &m}
			require.Error(t, f.Set(tt.value))
		})
	}
}

// TestSidecarsEnabled checks the sidecar availability matrix by version and feature gate.
func TestSidecarsEnabled(t *testing.T) {
	tests := []struct {
		name    string
		minor   int
		gates   map[string]bool
		enabled bool
	}{
		{name: "1.27 always disabled", minor: 27, gates: nil, enabled: false},
		{name: "1.27 disabled even with gate", minor: 27, gates: map[string]bool{FeatureGatesSidecarContainers: true}, enabled: false},
		{name: "1.28 disabled without gate", minor: 28, gates: nil, enabled: false},
		{name: "1.28 enabled with gate", minor: 28, gates: map[string]bool{FeatureGatesSidecarContainers: true}, enabled: true},
		{name: "1.28 disabled with gate false", minor: 28, gates: map[string]bool{FeatureGatesSidecarContainers: false}, enabled: false},
		{name: "1.29 enabled by default", minor: 29, gates: nil, enabled: true},
		{name: "1.30 enabled by default", minor: 30, gates: nil, enabled: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Configuration{
				Kubernetes:   KubernetesConfiguration{VersionMinor: tt.minor},
				FeatureGates: tt.gates,
			}
			assert.Equal(t, tt.enabled, c.SidecarsEnabled())
		})
	}
}

// TestSidecarsDisabledReason checks the sidecar unavailability reason texts.
func TestSidecarsDisabledReason(t *testing.T) {
	c28 := &Configuration{Kubernetes: KubernetesConfiguration{VersionMinor: 28}}
	assert.Equal(t, "Kubernetes 1.28 requires --feature-gates=SidecarContainers=true", c28.SidecarsDisabledReason())

	c27 := &Configuration{Kubernetes: KubernetesConfiguration{VersionMinor: 27}}
	assert.Equal(t, "Kubernetes < 1.28 does not support sidecar containers", c27.SidecarsDisabledReason())

	c29 := &Configuration{Kubernetes: KubernetesConfiguration{VersionMinor: 29}}
	assert.Empty(t, c29.SidecarsDisabledReason())
}

// TestFeatureEnabled checks reading a feature gate by name.
func TestFeatureEnabled(t *testing.T) {
	c := &Configuration{FeatureGates: map[string]bool{"Other": true}}

	assert.True(t, c.FeatureEnabled("Other"))
	assert.False(t, c.FeatureEnabled("Missing"))
	assert.False(t, c.FeatureEnabled(FeatureGatesSidecarContainers))
}
