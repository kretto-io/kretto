package certificates

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	"github.com/kretto-io/kretto/system/secrets"
)

// TestCertificateManager_SecretSubscriberInterface checks the Secret-subscriber contract:
// InterestedIn and GetWatchedSecretNames expose only the registered TLS secrets, a Secret without
// tls.crt does not stop tracking, and the secret is unregistered only when its last Action
// reference is gone (KeepLastGood policy).
func TestCertificateManager_SecretSubscriberInterface(t *testing.T) {
	config, clientset := setupTestController(t)

	certDir := t.TempDir()
	config.WithWebhookCertDir(certDir)

	certPEM, keyPEM := testutil.GenerateTestCertificates(t, certDir, false)
	testutil.WriteTestCertificates(t, certDir, certPEM, keyPEM)

	ctx := context.Background()
	certManager := NewCertificateManager(ctx, clientset, testutil.NewTestLogger(t))
	t.Cleanup(certManager.Shutdown)

	secretName := "subscriber-test-secret"
	err := certManager.Init(ctx, map[string]TLSSecretRef{
		secretName: {Name: secretName},
	}, map[string][]string{
		secretName: {"test-action"},
	})
	require.NoError(t, err)

	// Check InterestedIn
	assert.True(t, certManager.InterestedIn(secretName))
	assert.False(t, certManager.InterestedIn("unknown-secret"))

	// Check GetWatchedSecretNames
	names := certManager.GetWatchedSecretNames()
	assert.Contains(t, names, secretName)
	assert.NotContains(t, names, admissionWebhookCertName)

	// Check OnSecretChanged: the snapshot is applied by the Secret event.
	// A Secret without tls.crt is invalid — the subscriber does not fail and keeps the previous value (fail-safe)
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: conf.Config.Kubernetes.Namespace,
		},
	}
	certManager.OnSecretChanged(ctx, secret)
	assert.True(t, certManager.IsSecretTracked(secretName))

	// Check OnSecretDeleted: the KeepLastGood policy — tracking is preserved,
	// only the disappearance of the last Action reference removes it (UnregisterTLSSecret)
	certManager.OnSecretDeleted(ctx, secretName)
	assert.True(t, certManager.IsSecretTracked(secretName))

	certManager.UnregisterTLSSecret(secretName, "test-action")
	assert.False(t, certManager.IsSecretTracked(secretName), "Secret should be unregistered after last reference is gone")
}

// TestCertificateManager_LazySecretLoading checks that secrets are loaded lazily
func TestCertificateManager_LazySecretLoading(t *testing.T) {
	config, clientset := setupTestController(t)

	certDir := t.TempDir()
	config.WithWebhookCertDir(certDir)

	certPEM, keyPEM := testutil.GenerateTestCertificates(t, certDir, false)
	testutil.WriteTestCertificates(t, certDir, certPEM, keyPEM)

	ctx := context.Background()
	certManager := NewCertificateManager(ctx, clientset, testutil.NewTestLogger(t))
	defer t.Cleanup(certManager.Shutdown)

	// Create a test secret in Kubernetes
	secretCertPEM, secretKeyPEM := testutil.GenerateTestCertificates(t, "", false)
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-tls-secret",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			"tls.crt": secretCertPEM,
			"tls.key": secretKeyPEM,
			"ca.crt":  certPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	// Initialize with secret tracking
	err = certManager.Init(ctx, map[string]TLSSecretRef{
		"test-tls-secret": {Name: "test-tls-secret"},
	}, map[string][]string{
		"test-tls-secret": {"test-action"},
	})
	require.NoError(t, err)

	// Loading is lazy: delete the Secret from the API — if the bundle were read at Init,
	// the access would still succeed
	require.NoError(t, clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Delete(ctx, "test-tls-secret", metav1.DeleteOptions{}))

	_, err = certManager.GetTLSBundle("test-tls-secret")
	require.Error(t, err, "lazy load must read the Secret from the API")

	// Return the Secret and get the bundle
	_, err = clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	bundle, err := certManager.GetTLSBundle("test-tls-secret")
	require.NoError(t, err)
	assert.NotNil(t, bundle)
	assert.NotNil(t, bundle.Certificate)
	assert.NotNil(t, bundle.RootCAs)
	assert.Equal(t, "secret", bundle.Source)
	assert.Equal(t, "test-tls-secret", bundle.SecretRef.Name)

	// A repeated access returns the same object — the snapshot is cached by the provider
	cachedBundle, err := certManager.GetTLSBundle("test-tls-secret")
	require.NoError(t, err)
	assert.Same(t, bundle, cachedBundle, "Cached bundle should be the same object")
}

// TestCertificateManager_SecretUpdateOnEvent checks that a Secret event replaces the bundle
func TestCertificateManager_SecretUpdateOnEvent(t *testing.T) {
	config, clientset := setupTestController(t)

	certDir := t.TempDir()
	config.WithWebhookCertDir(certDir)

	certPEM, keyPEM := testutil.GenerateTestCertificates(t, certDir, false)
	testutil.WriteTestCertificates(t, certDir, certPEM, keyPEM)

	ctx := context.Background()
	certManager := NewCertificateManager(ctx, clientset, testutil.NewTestLogger(t))
	defer t.Cleanup(certManager.Shutdown)

	// Create a test secret in Kubernetes
	oldCertPEM, oldKeyPEM := testutil.GenerateTestCertificates(t, "", false)
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "updatable-secret",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			"tls.crt": oldCertPEM,
			"tls.key": oldKeyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	err = certManager.Init(ctx, map[string]TLSSecretRef{
		"updatable-secret": {Name: "updatable-secret"},
	}, map[string][]string{
		"updatable-secret": {"test-action"},
	})
	require.NoError(t, err)

	// Load the initial bundle
	oldBundle, err := certManager.GetTLSBundle("updatable-secret")
	require.NoError(t, err)

	// The Secret event is applied from the payload — without re-reading from the API
	certManager.OnSecretChanged(ctx, secret)

	// Update the secret and apply the event: the bundle is updated right away from the payload
	newCertPEM, newKeyPEM := testutil.GenerateTestCertificates(t, "", true)
	updatedSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "updatable-secret",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			"tls.crt": newCertPEM,
			"tls.key": newKeyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	_, err = clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Update(ctx, updatedSecret, metav1.UpdateOptions{})
	require.NoError(t, err)

	certManager.OnSecretChanged(ctx, updatedSecret)

	// Load the updated bundle
	newBundle, err := certManager.GetTLSBundle("updatable-secret")
	require.NoError(t, err)

	// Check that it is a new object
	assert.NotSame(t, oldBundle, newBundle, "Bundle should be replaced on Secret change event")
	assert.NotEqual(t, oldBundle.ExpiresAt, newBundle.ExpiresAt, "Expiry times should differ for different certificates")
}

// TestCertificateManager_SecretLifecycle checks the full secret lifecycle
func TestCertificateManager_SecretLifecycle(t *testing.T) {
	config, clientset := setupTestController(t)

	certDir := t.TempDir()
	config.WithWebhookCertDir(certDir)

	certPEM, keyPEM := testutil.GenerateTestCertificates(t, certDir, false)
	testutil.WriteTestCertificates(t, certDir, certPEM, keyPEM)

	ctx := context.Background()
	certManager := NewCertificateManager(ctx, clientset, testutil.NewTestLogger(t))
	defer t.Cleanup(certManager.Shutdown)

	secretName := "lifecycle-secret"
	secretCertPEM, secretKeyPEM := testutil.GenerateTestCertificates(t, "", false)
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			"tls.crt": secretCertPEM,
			"tls.key": secretKeyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	err = certManager.Init(ctx, map[string]TLSSecretRef{}, map[string][]string{})
	require.NoError(t, err)

	// 1. Secret registration
	certManager.RegisterTLSSecret(secretName, "test-action")

	// Check that the secret is tracked
	assert.True(t, certManager.IsSecretTracked(secretName))

	// 2. Loading the bundle (lazy)
	bundle, err := certManager.GetTLSBundle(secretName)
	require.NoError(t, err)
	assert.NotNil(t, bundle)

	// 3. The Secret event updates the bundle
	certManager.OnSecretChanged(ctx, secret)

	updatedBundle, err := certManager.GetTLSBundle(secretName)
	require.NoError(t, err)
	assert.NotNil(t, updatedBundle)

	// 4. The second reference (a second action uses the same secret)
	certManager.RegisterTLSSecret(secretName, "another-action")
	assert.True(t, certManager.IsSecretTracked(secretName))

	// 5. Removing one reference: the secret keeps being tracked
	certManager.UnregisterTLSSecret(secretName, "test-action")
	assert.True(t, certManager.IsSecretTracked(secretName), "Secret must stay tracked while references remain")

	// 6. Removing the last reference: tracking stops
	certManager.UnregisterTLSSecret(secretName, "another-action")
	assert.False(t, certManager.IsSecretTracked(secretName))
}

// TestCertificateManager_MultipleSecretWithSameName checks
// that several actions can use one secret
func TestCertificateManager_MultipleSecretWithSameName(t *testing.T) {
	config, clientset := setupTestController(t)

	certDir := t.TempDir()
	config.WithWebhookCertDir(certDir)

	certPEM, keyPEM := testutil.GenerateTestCertificates(t, certDir, false)
	testutil.WriteTestCertificates(t, certDir, certPEM, keyPEM)

	ctx := context.Background()
	certManager := NewCertificateManager(ctx, clientset, testutil.NewTestLogger(t))
	defer t.Cleanup(certManager.Shutdown)

	sharedSecretName := "shared-secret"
	secretCertPEM, secretKeyPEM := testutil.GenerateTestCertificates(t, "", false)
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      sharedSecretName,
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			"tls.crt": secretCertPEM,
			"tls.key": secretKeyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	err = certManager.Init(ctx, map[string]TLSSecretRef{}, map[string][]string{})
	require.NoError(t, err)

	// Register one secret on behalf of three different actions
	for _, actionName := range []string{"action1", "action2", "action3"} {
		certManager.RegisterTLSSecret(sharedSecretName, actionName)
	}

	// Two actions finished — the Secret stays tracked (one reference remains)
	certManager.UnregisterTLSSecret(sharedSecretName, "action1")
	certManager.UnregisterTLSSecret(sharedSecretName, "action2")

	assert.True(t, certManager.IsSecretTracked(sharedSecretName), "Secret must stay tracked while references remain")

	// The last action finished
	certManager.UnregisterTLSSecret(sharedSecretName, "action3")

	// The Secret must no longer be tracked
	assert.False(t, certManager.IsSecretTracked(sharedSecretName), "Secret must be unregistered when the last reference is gone")
	assert.NotContains(t, certManager.GetWatchedSecretNames(), sharedSecretName)
}

// TestCertificateManager_InitWithOwners_ReleasesPerAction: the startup Init registers owners
// by Action names, so deleting one Action does not remove the Secret while another references it.
//
// Route: Init(tlsSecretsOwners) -> UnregisterTLSSecret(owner) -> IsSecretTracked
func TestCertificateManager_InitWithOwners_ReleasesPerAction(t *testing.T) {
	config, clientset := setupTestController(t)

	certDir := t.TempDir()
	config.WithWebhookCertDir(certDir)

	certPEM, keyPEM := testutil.GenerateTestCertificates(t, certDir, false)
	testutil.WriteTestCertificates(t, certDir, certPEM, keyPEM)

	ctx := context.Background()
	certManager := NewCertificateManager(ctx, clientset, testutil.NewTestLogger(t))
	t.Cleanup(certManager.Shutdown)

	const sharedName = "shared-by-two-actions"

	require.NoError(t, certManager.Init(ctx,
		map[string]TLSSecretRef{sharedName: {Name: sharedName}},
		map[string][]string{sharedName: {"action-1", "action-2"}},
	))

	assert.True(t, certManager.IsSecretTracked(sharedName))

	// Action-1 deleted — its reference is removed, the Secret remains
	certManager.UnregisterTLSSecret(sharedName, "action-1")
	assert.True(t, certManager.IsSecretTracked(sharedName), "the second reference keeps the Secret watched")

	// Removing with an "unknown" name changes nothing
	certManager.UnregisterTLSSecret(sharedName, "action-unknown")
	assert.True(t, certManager.IsSecretTracked(sharedName))

	// Action-2 deleted — the last reference
	certManager.UnregisterTLSSecret(sharedName, "action-2")
	assert.False(t, certManager.IsSecretTracked(sharedName))
}

// TestCertificateManager_ConcurrentSecretAccess checks concurrent access to secrets
func TestCertificateManager_ConcurrentSecretAccess(t *testing.T) {
	config, clientset := setupTestController(t)

	certDir := t.TempDir()
	config.WithWebhookCertDir(certDir)

	certPEM, keyPEM := testutil.GenerateTestCertificates(t, certDir, false)
	testutil.WriteTestCertificates(t, certDir, certPEM, keyPEM)

	ctx := context.Background()
	certManager := NewCertificateManager(ctx, clientset, testutil.NewTestLogger(t))
	defer t.Cleanup(certManager.Shutdown)

	secretCount := 5
	for i := 0; i < secretCount; i++ {
		secretName := fmt.Sprintf("concurrent-secret-%d", i)
		secretCertPEM, secretKeyPEM := testutil.GenerateTestCertificates(t, "", false)
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      secretName,
				Namespace: conf.Config.Kubernetes.Namespace,
			},
			Data: map[string][]byte{
				"tls.crt": secretCertPEM,
				"tls.key": secretKeyPEM,
			},
			Type: corev1.SecretTypeTLS,
		}

		_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
		require.NoError(t, err)
	}

	tlsSecrets := make(map[string]TLSSecretRef)
	tlsSecretsOwners := make(map[string][]string)
	for i := 0; i < secretCount; i++ {
		name := fmt.Sprintf("concurrent-secret-%d", i)
		tlsSecrets[name] = TLSSecretRef{Name: name}
		tlsSecretsOwners[name] = []string{"action-1", "action-2"} // 2 Actions use each secret
	}

	err := certManager.Init(ctx, tlsSecrets, tlsSecretsOwners)
	require.NoError(t, err)

	var wg sync.WaitGroup
	numGoroutines := 10
	operationsPerGoroutine := 50

	// Concurrent reads from the secret cache
	for i := 0; i < numGoroutines; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < operationsPerGoroutine; j++ {
				secretIdx := (id + j) % secretCount
				secretName := fmt.Sprintf("concurrent-secret-%d", secretIdx)

				// Load the bundle. First time from the API, then from the cache
				bundle, err := certManager.GetTLSBundle(secretName)
				assert.NoError(t, err)
				assert.NotNil(t, bundle)
			}
		}(i)
	}

	// Concurrent secret management operations
	for i := 0; i < numGoroutines; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < operationsPerGoroutine; j++ {
				newSecretName := fmt.Sprintf("temp-secret-%d-%d", id, j)

				// Register a temporary secret in the cache
				certManager.RegisterTLSSecret(newSecretName, "temp-action")

				// Check that it is tracked
				assert.True(t, certManager.IsSecretTracked(newSecretName))

				// Invalidate the cache of an existing secret
				existingSecret := fmt.Sprintf("concurrent-secret-%d", j%secretCount)
				certManager.OnSecretChanged(ctx, &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{
						Name: existingSecret,
					},
				})

				// Remove the temporary secret
				certManager.UnregisterTLSSecret(newSecretName, "temp-action")
				assert.False(t, certManager.IsSecretTracked(newSecretName))
			}
		}(i)
	}

	wg.Wait()

	// Check that after all operations the main secrets are still tracked
	for i := 0; i < secretCount; i++ {
		secretName := fmt.Sprintf("concurrent-secret-%d", i)
		assert.True(t, certManager.IsSecretTracked(secretName))
	}
}

// TestCertificateManager_GetTrackedSecretNamesList_EmptyCache checks
// that the method does not panic on an empty cache
func TestCertificateManager_GetTrackedSecretNamesList_EmptyCache(t *testing.T) {
	config, clientset := setupTestController(t)

	certDir := t.TempDir()
	config.WithWebhookCertDir(certDir)

	certPEM, keyPEM := testutil.GenerateTestCertificates(t, certDir, false)
	testutil.WriteTestCertificates(t, certDir, certPEM, keyPEM)

	ctx := context.Background()
	certManager := NewCertificateManager(ctx, clientset, testutil.NewTestLogger(t))
	defer t.Cleanup(certManager.Shutdown)

	// Initialize without tracked secrets (webhook cert only)
	err := certManager.Init(ctx, map[string]TLSSecretRef{}, map[string][]string{})
	require.NoError(t, err)

	// Must not panic
	names := certManager.GetTrackedSecretNamesList()
	assert.Empty(t, names)

	// Through the SecretSubscriber interface too
	watched := certManager.GetWatchedSecretNames()
	assert.Empty(t, watched)
}

// TestCertificateManager_OnSecretDeleted_KeepsLastGoodBundle checks the KeepLastGood policy:
// after the Secret is deleted the last valid bundle stays in use.
//
// Route: GetTLSBundle -> Secret deleted -> OnSecretDeleted -> bundle kept
func TestCertificateManager_OnSecretDeleted_KeepsLastGoodBundle(t *testing.T) {
	config, clientset := setupTestController(t)

	certDir := t.TempDir()
	config.WithWebhookCertDir(certDir)

	certPEM, keyPEM := testutil.GenerateTestCertificates(t, certDir, false)
	testutil.WriteTestCertificates(t, certDir, certPEM, keyPEM)

	ctx := context.Background()
	certManager := NewCertificateManager(ctx, clientset, testutil.NewTestLogger(t))
	t.Cleanup(certManager.Shutdown)

	secretName := "keep-last-good-secret"
	secretCertPEM, secretKeyPEM := testutil.GenerateTestCertificates(t, "", false)
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			"tls.crt": secretCertPEM,
			"tls.key": secretKeyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	require.NoError(t, certManager.Init(ctx, map[string]TLSSecretRef{secretName: {Name: secretName}}, map[string][]string{secretName: {"test-action"}}))

	bundle, err := certManager.GetTLSBundle(secretName)
	require.NoError(t, err)

	// The Secret is deleted in k8s
	require.NoError(t, clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Delete(ctx, secretName, metav1.DeleteOptions{}))
	certManager.OnSecretDeleted(ctx, secretName)

	keptBundle, err := certManager.GetTLSBundle(secretName)
	require.NoError(t, err)
	assert.Same(t, bundle, keptBundle, "Last known bundle must be kept after Secret deletion")
}

// TestCertificateManager_GetTLSBundle_UnregisteredSecret checks that the bundle is not read
// around the registry: the value is available only to registered references (even if the Secret exists in the API).
//
// Route: GetTLSBundle(unregistered) -> Registry.Get -> ErrNotRegistered
func TestCertificateManager_GetTLSBundle_UnregisteredSecret(t *testing.T) {
	config, clientset := setupTestController(t)

	certDir := t.TempDir()
	config.WithWebhookCertDir(certDir)

	certPEM, keyPEM := testutil.GenerateTestCertificates(t, certDir, false)
	testutil.WriteTestCertificates(t, certDir, certPEM, keyPEM)

	ctx := context.Background()
	certManager := NewCertificateManager(ctx, clientset, testutil.NewTestLogger(t))
	t.Cleanup(certManager.Shutdown)

	require.NoError(t, certManager.Init(ctx, map[string]TLSSecretRef{}, map[string][]string{}))

	secretName := "unregistered-secret"
	secretCertPEM, secretKeyPEM := testutil.GenerateTestCertificates(t, "", false)
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			"tls.crt": secretCertPEM,
			"tls.key": secretKeyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	assert.False(t, certManager.IsSecretTracked(secretName))

	// The Secret exists in the API, but there are no Action references → a registration error, without reading around the registry
	_, err = certManager.GetTLSBundle(secretName)
	require.ErrorIs(t, err, secrets.ErrNotRegistered)

	// An unregistered secret missing in the API returns an error too
	_, err = certManager.GetTLSBundle("missing-secret")
	require.ErrorIs(t, err, secrets.ErrNotRegistered)
}
