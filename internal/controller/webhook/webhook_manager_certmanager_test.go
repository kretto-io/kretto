package webhookcontroller

import (
	"testing"

	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
)

// TestCertManagerCAInjectionTarget checks the cert-manager inject-ca-from target: a configured
// certificate name is used as is, and an empty name falls back to the default webhook certificate.
func TestCertManagerCAInjectionTarget(t *testing.T) {
	assert.Equal(t, "ns/kretto-webhook-cert", certManagerCAInjectionTarget("ns", ""))
	assert.Equal(t, "ns/custom-cert", certManagerCAInjectionTarget("ns", "custom-cert"))
}

// TestEnsureCertManagerAnnotationUsesConfiguredCertificate checks that the inject-ca-from
// annotation uses the configured namespace and certificate name and that a repeated call leaves
// an existing annotation alone (returns false).
func TestEnsureCertManagerAnnotationUsesConfiguredCertificate(t *testing.T) {
	testConfig := testutil.NewTestConfig(t)
	testConfig.Setup()
	t.Cleanup(testConfig.Cleanup)

	conf.Config.Kubernetes.WebhookUseCertManager = true
	conf.Config.Kubernetes.WebhookCertManagerCertName = "custom-cert"
	conf.Config.Kubernetes.Namespace = "test-ns"

	meta := &metav1.ObjectMeta{}
	manager := &ConfigManager{}

	assert.True(t, manager.ensureCertManagerAnnotation(meta))
	assert.Equal(t, "test-ns/custom-cert", meta.Annotations["cert-manager.io/inject-ca-from"])
	assert.False(t, manager.ensureCertManagerAnnotation(meta), "a repeated call must not change the annotation")
}
