package actionexecution

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	"github.com/kretto-io/kretto/system/secrets"
)

// TestWebhookSecretKey_UsesRegistrySnapshot checks that the value is taken from the registry
// snapshot, even if a different one lies in the cluster.
//
// Route: Register + OnSecretChanged (fixture) -> webhookSecretKey -> Registry.Get -> Data.Key
func TestWebhookSecretKey_UsesRegistrySnapshot(t *testing.T) {
	// The registry snapshot (filled by the fixture from the object) — one value...
	reconciler, _, clientset := setupTestReconciler(t, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "creds"},
		Data:       map[string][]byte{"password": []byte("from-snapshot")},
	})

	// ...in k8s — another one: if it comes back, we are reading around the registry again
	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "creds", Namespace: conf.Config.Kubernetes.Namespace},
		Data:       map[string][]byte{"password": []byte("from-api")},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	value, err := reconciler.webhookSecretKey(context.Background(), &actionv1.SecretKeySelector{Name: "creds", Key: "password"})
	require.NoError(t, err)
	assert.Equal(t, "from-snapshot", string(value))
}

// TestWebhookSecretKey_UnregisteredSecretReturnsError checks that an unregistered
// Secret is not read directly from the API: the value source is only the registry snapshot.
//
// Route: Secret in k8s without a reference from an Action -> webhookSecretKey -> ErrNotRegistered
func TestWebhookSecretKey_UnregisteredSecretReturnsError(t *testing.T) {
	reconciler, _, clientset := setupTestReconciler(t)

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "unregistered", Namespace: conf.Config.Kubernetes.Namespace},
		Data:       map[string][]byte{"password": []byte("value")},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	_, err = reconciler.webhookSecretKey(context.Background(), &actionv1.SecretKeySelector{Name: "unregistered", Key: "password"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is not registered")
}

// TestWebhookSecretKey_MissingKey returns an error if the Secret has no required key.
func TestWebhookSecretKey_MissingKey(t *testing.T) {
	reconciler, _, _ := setupTestReconciler(t, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "creds"},
		Data:       map[string][]byte{"other": []byte("x")},
	})

	_, err := reconciler.webhookSecretKey(context.Background(), &actionv1.SecretKeySelector{Name: "creds", Key: "password"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not contain key")
}

// TestWebhookSecretKey_MissingSecret returns an error if the registered Secret
// is absent in the cluster (the registry tries to load it via the k8s client on first access).
func TestWebhookSecretKey_MissingSecret(t *testing.T) {
	// The registry with a registered reference, but without an object in k8s
	reconciler, _, clientset := setupTestReconciler(t)

	registry := secrets.NewRegistry[*secrets.Data](
		clientset,
		conf.Config.Kubernetes.Namespace,
		secrets.DecodeData,
		testutil.NewTestLogger(t),
	)
	registry.Register("absent", "test")

	reconciler.SecretRegistry = registry

	_, err := reconciler.webhookSecretKey(context.Background(), &actionv1.SecretKeySelector{Name: "absent", Key: "password"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to get secret absent")
}

// TestWebhookSecretKey_InvalidRef rejects empty references.
func TestWebhookSecretKey_InvalidRef(t *testing.T) {
	reconciler, _, _ := setupTestReconciler(t)

	tests := []struct {
		name string
		ref  *actionv1.SecretKeySelector
	}{
		{name: "nil ref", ref: nil},
		{name: "empty name", ref: &actionv1.SecretKeySelector{Name: "", Key: "k"}},
		{name: "empty key", ref: &actionv1.SecretKeySelector{Name: "n", Key: ""}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := reconciler.webhookSecretKey(context.Background(), tt.ref)
			require.Error(t, err)
		})
	}
}
