package k8s

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
)

// TestParseK8sMinorVersion checks extracting the minor version from the cluster version string.
func TestParseK8sMinorVersion(t *testing.T) {
	tests := []struct {
		name    string
		version string
		want    int
		wantErr bool
	}{
		{name: "v1.28.3", version: "v1.28.3", want: 28},
		{name: "v1.28.3 with suffix", version: "v1.28.3+k3s1", want: 28},
		{name: "v1.29.0", version: "v1.29.0", want: 29},
		{name: "without v prefix", version: "1.27.4", want: 27},
		{name: "empty", version: "", wantErr: true},
		{name: "no minor", version: "v1", wantErr: true},
		{name: "invalid minor", version: "v1.abc", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseK8sMinorVersion(tt.version)
			if tt.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// setSidecarsEnabled switches the global config to check the sidecar
// behavior (a minimal config sufficient for SidecarsEnabled).
func setSidecarsEnabled(t *testing.T, minor int, gates map[string]bool) {
	t.Helper()

	old := conf.Config
	conf.Config = &conf.Configuration{
		Kubernetes:   conf.KubernetesConfiguration{VersionMinor: minor},
		FeatureGates: gates,
	}
	t.Cleanup(func() { conf.Config = old })
}
