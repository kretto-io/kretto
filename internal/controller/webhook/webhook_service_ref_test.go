package webhookcontroller

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
)

// TestWebhookServiceReference_UsesInstanceName checks that clientConfig.service is built
// from the installation name, not from a literal. The name in the cluster is set by whoever deploys and
// may differ from the product name. A hardcoded
// name would lead the webhooks to a non-existent Service, and Job validation/mutation would silently
// stop working.
//
// Route: webhookServiceReference(path) -> ServiceReference{Namespace, Name, Path, Port}
func TestWebhookServiceReference_UsesInstanceName(t *testing.T) {
	original := conf.Config
	t.Cleanup(func() { conf.Config = original })

	conf.Config = &conf.Configuration{}
	conf.Config.Kubernetes.Namespace = "test-ns"

	tests := []struct {
		name     string
		instance string
		want     string
	}{
		{name: "name from the config", instance: "kretto-operator", want: "kretto-operator"},
		{name: "empty = historical default", instance: "", want: conf.DefaultInstanceName},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conf.Config.Kubernetes.InstanceName = tt.instance

			ref := webhookServiceReference("/job-validate", 8443)

			require.NotNil(t, ref)
			assert.Equal(t, tt.want, ref.Name, "the Service name is taken from the installation config")
			assert.Equal(t, conf.Config.Kubernetes.Namespace, ref.Namespace)
			require.NotNil(t, ref.Path)
			assert.Equal(t, "/job-validate", *ref.Path)
			require.NotNil(t, ref.Port)
			assert.Equal(t, int32(8443), *ref.Port)
		})
	}
}
