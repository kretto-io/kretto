package conf

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/version"
)

// TestInstanceNameOrDefault checks the installation name default: an empty value means
// "not set" (manual run, tests) and turns into the product name. In the chart env is always set.
//
// Route: KubernetesConfiguration{InstanceName} -> InstanceNameOrDefault()
func TestInstanceNameOrDefault(t *testing.T) {
	tests := []struct {
		name string
		set  string
		want string
	}{
		{name: "not set", set: "", want: DefaultInstanceName},
		{name: "set by flag or env", set: "kretto-operator", want: "kretto-operator"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, KubernetesConfiguration{InstanceName: tt.set}.InstanceNameOrDefault())
		})
	}

	require.Equal(t, "kretto", DefaultInstanceName, "the default is the product name")
	require.Equal(t, version.ProductName, DefaultInstanceName,
		"the default must not drift from the build product name (version.ProductName)")
}

// TestLoadInstanceNameEnv checks reading INSTANCE_NAME from env: empty by default
// (InstanceNameOrDefault applies the default), an explicit value is kept.
//
// Route: INSTANCE_NAME -> loadFromEnv -> cfg.Kubernetes.InstanceName
func TestLoadInstanceNameEnv(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{name: "not set by default", env: nil, want: ""},
		{name: "from env", env: map[string]string{"INSTANCE_NAME": "kretto-operator"}, want: "kretto-operator"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for key, value := range tt.env {
				t.Setenv(key, value)
			}

			cfg := &Configuration{flagsSet: map[string]bool{}}
			require.NoError(t, cfg.loadFromEnv())
			require.Equal(t, tt.want, cfg.Kubernetes.InstanceName)
		})
	}
}

// TestLoadInstanceNameFlagPriority checks that an explicit flag wins over env: otherwise
// the installation name could not be overridden in the chart, where env is always set.
//
// Route: flagsSet["instance-name"] + INSTANCE_NAME -> loadFromEnv -> the flag value
func TestLoadInstanceNameFlagPriority(t *testing.T) {
	t.Setenv("INSTANCE_NAME", "from-env")

	cfg := &Configuration{flagsSet: map[string]bool{"instance-name": true}}
	cfg.Kubernetes.InstanceName = "from-flag"

	require.NoError(t, cfg.loadFromEnv())
	require.Equal(t, "from-flag", cfg.Kubernetes.InstanceName)
}
