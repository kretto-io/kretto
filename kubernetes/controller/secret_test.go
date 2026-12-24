package controller

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_k8s "github.com/kretto-io/kretto/internal/testutil/k8s"
	"github.com/kretto-io/kretto/system/auth"
	"github.com/kretto-io/kretto/system/certificates"
	"github.com/kretto-io/kretto/system/health"
)

// setupSecretTestController creates a controller with real subscribers
func setupSecretTestController(t *testing.T, clientset *k8sfake.Clientset, subscribers ...SecretSubscriber) (*testutil.TestConfig, *controllerSecret, *k8sfake.Clientset, context.CancelFunc) {
	t.Helper()

	return setupSecretTestControllerWithHook(t, clientset, nil, subscribers...)
}

// setupSecretTestControllerWithHook — like setupSecretTestController, but with a hook that runs
// after the config and client initialization, but BEFORE the controller starts. Needed by tests where the subscriber
// must initialize before the controller starts polling it (the production order:
// auth/certificates Init → then the k8s controller start), otherwise `-race` records a race on the subscriber's
// provider/cert state field.
func setupSecretTestControllerWithHook(t *testing.T, clientset *k8sfake.Clientset, beforeStart func(), subscribers ...SecretSubscriber) (*testutil.TestConfig, *controllerSecret, *k8sfake.Clientset, context.CancelFunc) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())

	config := testutil.NewTestConfig(t)
	config.Setup()

	// Create a test directory for CA certificates
	certDir := t.TempDir()
	config.WithWebhookCertDir(certDir)

	// Generate test certificates for the webhook (CA)
	caPEM, keyPEM := testutil.GenerateTestCertificates(t, certDir, false)
	testutil.WriteTestCertificates(t, certDir, caPEM, keyPEM)

	ownedClientset := clientset == nil

	var k8s *testutil_k8s.TestK8s
	if ownedClientset {
		k8s = testutil_k8s.NewTestK8s(t)
		clientset = k8s.Client
	}

	health.InitHealthManager()

	// The hook runs before creating and starting the controller: subscribers initialize as in production
	if beforeStart != nil {
		beforeStart()
	}

	cs := newSecretEventHandler(clientset, testutil.NewTestLogger(t), subscribers...)

	readyCh := make(chan error, 1)
	go cs.run(ctx, readyCh)

	select {
	case err := <-readyCh:
		require.NoError(t, err, "failed to initialize secret controller")

	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for controller to initialize")
	}

	time.Sleep(500 * time.Millisecond)

	t.Cleanup(func() {
		cancel()
		time.Sleep(200 * time.Millisecond)

		// The client is cleaned up before reverting the config: Cleanup accesses conf.Config.Kubernetes.Namespace
		if ownedClientset {
			k8s.Cleanup()
		}

		config.Cleanup()
	})

	return config, cs, clientset, cancel
}

// testPasswordHash hashes a test password at the minimum bcrypt cost: the credential checks run
// inside Eventually conditions, and a cost-10 hash takes seconds under `-race` on a busy runner.
func testPasswordHash(t *testing.T, password string) []byte {
	t.Helper()

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	require.NoError(t, err)

	return hash
}

// bearerAccepted reports whether the token passes validation: the boolean view of ValidateBearer
// for assertions that check acceptance only; the client name is asserted in system/auth and web tests.
func bearerAccepted(am *auth.Manager, token string) bool {
	_, ok := am.ValidateBearer(token)

	return ok
}

// TestSecretController_SecretModifyEvent checks that when a secret changes
// the controller notifies the subscriber
func TestSecretController_SecretModifyEvent(t *testing.T) {
	secretName := "test-tls-secret"
	oldCertPEM, oldKeyPEM := testutil.GenerateTestCertificates(t, "", false)
	newCertPEM, newKeyPEM := testutil.GenerateTestCertificates(t, "", false)

	mockSub := testutil_k8s.NewMockSecretSubscriber("cert-subscriber", secretName)

	_, cs, clientset, cancel := setupSecretTestController(t, nil, mockSub)
	defer cancel()

	// Create the initial secret
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"tls.crt": oldCertPEM,
			"tls.key": oldKeyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

	cs.handleWatchEvent(secretName, watch.Event{
		Type:   watch.Added,
		Object: secret,
	})

	// Wait for the notification
	assert.Eventually(t, func() bool {
		return mockSub.WasNotifiedAboutChange(secretName)
	}, 5*time.Second, 200*time.Millisecond, "Subscriber should be notified about added secret")

	oldCert := mockSub.GetChangedSecretData(secretName)["tls.crt"]

	secret.ResourceVersion = "2"
	secret.Data["tls.crt"] = newCertPEM
	secret.Data["tls.key"] = newKeyPEM

	_, err = clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Update(context.Background(), secret, metav1.UpdateOptions{})
	require.NoError(t, err)

	cs.handleWatchEvent(secretName, watch.Event{
		Type:   watch.Modified,
		Object: secret,
	})

	// Check the update
	assert.Eventually(t, func() bool {
		newCert := mockSub.GetChangedSecretData(secretName)["tls.crt"]
		return newCert != nil && !bytes.Equal(oldCert, newCert)
	}, 5*time.Second, 200*time.Millisecond, "Subscriber should be notified about updated data")
}

// TestSecretController_SecretDeleteEvent checks that when a secret is deleted
// the controller notifies the subscriber about the deletion
func TestSecretController_SecretDeleteEvent(t *testing.T) {
	secretName := "test-tls-secret"
	certPEM, keyPEM := testutil.GenerateTestCertificates(t, "", false)

	mockSub := testutil_k8s.NewMockSecretSubscriber("cert-subscriber", secretName)

	_, cs, clientset, cancel := setupSecretTestController(t, nil, mockSub)
	defer cancel()

	// Create the initial secret
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"tls.crt": certPEM,
			"tls.key": keyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

	cs.handleWatchEvent(secretName, watch.Event{
		Type:   watch.Added,
		Object: secret,
	})

	// Wait for the first certificate load
	assert.Eventually(t, func() bool {
		return mockSub.WasNotifiedAboutChange(secretName)
	}, 5*time.Second, 200*time.Millisecond)

	// Delete the secret
	err = clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Delete(context.Background(), secretName, metav1.DeleteOptions{})
	require.NoError(t, err)

	cs.handleWatchEvent(secretName, watch.Event{
		Type:   watch.Deleted,
		Object: secret,
	})

	// Wait for the secret to stop being tracked
	assert.Eventually(t, func() bool {
		return mockSub.WasNotifiedAboutDelete(secretName)
	}, 5*time.Second, 200*time.Millisecond, "Secret should be notified about deleted secret")
}

// TestSecretController_UntrackedSecretIgnored checks that untracked
// secrets are ignored
func TestSecretController_UntrackedSecretIgnored(t *testing.T) {
	trackedName := "tracked-secret"
	untrackedName := "untracked-secret"

	certPEM, keyPEM := testutil.GenerateTestCertificates(t, "", false)

	mockSub := testutil_k8s.NewMockSecretSubscriber("cert-subscriber", trackedName)

	_, cs, clientset, cancel := setupSecretTestController(t, nil, mockSub)
	defer cancel()

	trackedSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            trackedName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"tls.crt": certPEM,
			"tls.key": keyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), trackedSecret, metav1.CreateOptions{})
	require.NoError(t, err)

	// Create an untracked secret
	untrackedSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            untrackedName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"tls.crt": certPEM,
			"tls.key": keyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	_, err = clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), untrackedSecret, metav1.CreateOptions{})
	require.NoError(t, err)

	// Untracked - ignored
	cs.handleWatchEvent(untrackedName, watch.Event{
		Type:   watch.Added,
		Object: untrackedSecret,
	})

	assert.Never(t, func() bool {
		return mockSub.WasNotifiedAboutChange(untrackedName)
	}, 1*time.Second, 100*time.Millisecond, "Untracked secret should notify subscriber")

	// Tracked - notifies
	cs.handleWatchEvent(trackedName, watch.Event{
		Type:   watch.Added,
		Object: trackedSecret,
	})

	// Wait for the tracked secret to load
	assert.Eventually(t, func() bool {
		return mockSub.WasNotifiedAboutChange(trackedName)
	}, 5*time.Second, 200*time.Millisecond)
}

// TestSecretController_MultipleMockSubscribers checks that several
// mock subscribers receive notifications
func TestSecretController_MultipleMockSubscribers(t *testing.T) {
	secretName := "shared-secret"

	certPEM, keyPEM := testutil.GenerateTestCertificates(t, "", false)

	mockSub1 := testutil_k8s.NewMockSecretSubscriber("subscriber-1", secretName)
	mockSub2 := testutil_k8s.NewMockSecretSubscriber("subscriber-2", secretName)

	_, cs, clientset, cancel := setupSecretTestController(t, nil, mockSub1, mockSub2)
	defer cancel()

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"tls.crt": certPEM,
			"tls.key": keyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

	cs.handleWatchEvent(secretName, watch.Event{
		Type:   watch.Added,
		Object: secret,
	})

	// Both received the notification
	assert.Eventually(t, func() bool {
		return mockSub1.WasNotifiedAboutChange(secretName) && mockSub2.WasNotifiedAboutChange(secretName)
	}, 5*time.Second, 200*time.Millisecond, "Both subscribers should be notified")
}

// TestSecretController_CertificateManagerAsSubscriber checks the integration
// with the real CertificateManager
func TestSecretController_CertificateManagerAsSubscriber(t *testing.T) {
	secretName := "test-tls-secret"
	oldCertPEM, oldKeyPEM := testutil.GenerateTestCertificates(t, "", false)
	newCertPEM, newKeyPEM := testutil.GenerateTestCertificates(t, "", false)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Create the clientset in advance
	k8s := testutil_k8s.NewTestK8s(t)
	defer k8s.Cleanup()

	clientset := k8s.Client

	certManager := certificates.NewCertificateManager(context.Background(), clientset, testutil.NewTestLogger(t))
	defer t.Cleanup(certManager.Shutdown)

	_, cs, clientset, cancel := setupSecretTestController(t, clientset, certManager)
	defer cancel()

	trackedSecrets := map[string]certificates.TLSSecretRef{
		secretName: {
			Name: secretName,
		},
	}

	secretOwners := map[string][]string{
		secretName: {"test-action"},
	}

	err := certManager.Init(context.Background(), trackedSecrets, secretOwners)
	require.NoError(t, err)

	// Create the secret
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			Namespace:       conf.Config.Kubernetes.Namespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"tls.crt": oldCertPEM,
			"tls.key": oldKeyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	_, err = clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
	require.NoError(t, err)

	cs.handleWatchEvent(secretName, watch.Event{
		Type:   watch.Added,
		Object: secret,
	})

	// Check the load
	assert.Eventually(t, func() bool {
		bundle, err := certManager.GetTLSBundle(secretName)

		return err == nil && bundle != nil
	}, 5*time.Second, 200*time.Millisecond)

	// Save the old certificate
	oldBundle, err := certManager.GetTLSBundle(secretName)
	require.NoError(t, err)
	oldCertBytes := oldBundle.Certificate.Certificate[0]

	// Change it
	secret.ResourceVersion = "2"
	secret.Data["tls.crt"] = newCertPEM
	secret.Data["tls.key"] = newKeyPEM

	_, err = clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Update(ctx, secret, metav1.UpdateOptions{})
	require.NoError(t, err)

	cs.handleWatchEvent(secretName, watch.Event{
		Type:   watch.Added,
		Object: secret,
	})

	// Check the load
	assert.Eventually(t, func() bool {
		bundle, err := certManager.GetTLSBundle(secretName)
		if err != nil || bundle == nil || len(bundle.Certificate.Certificate) == 0 {
			return false
		}

		return !bytes.Equal(oldCertBytes, bundle.Certificate.Certificate[0])
	}, 5*time.Second, 200*time.Millisecond, "Certificate should be reloaded after invalidation")
}

// TestSecretController_AuthManagerAsSubscriber checks the integration
// with the real AuthManager
func TestSecretController_AuthManagerAsSubscriber(t *testing.T) {
	secretName := "job-operator-api-auth"

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Create the clientset in advance
	k8s := testutil_k8s.NewTestK8s(t)
	defer k8s.Cleanup()

	clientset := k8s.Client

	authManager := auth.NewAuthManager(ctx, clientset, testutil.NewTestLogger(t), nil)

	// Create the auth secret
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secretName,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"username":      []byte("admin"),
			"password-hash": testPasswordHash(t, "password"),
			"bearer-token":  []byte("sk-test-123"),
		},
	}

	// The Secret and the subscriber Init run BEFORE the controller starts: the production order (dispatcher.Run:
	// auth.Init, then the k8s controller start). Otherwise GetWatchedSecretNames reads the provider
	// from the controller goroutine concurrently with Init — a data race (caught by -race)
	_, cs, _, controllerCancel := setupSecretTestControllerWithHook(t, clientset, func() {
		secret.Namespace = conf.Config.Kubernetes.Namespace

		_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
		require.NoError(t, err)

		require.NoError(t, authManager.Init(ctx, secretName))
	}, authManager)
	defer controllerCancel()

	var err error

	cs.handleWatchEvent(secretName, watch.Event{
		Type:   watch.Added,
		Object: secret,
	})

	// Check the load
	assert.Eventually(t, func() bool {
		return authManager.ValidateCredentials("admin", "password") && bearerAccepted(authManager, "sk-test-123")
	}, 5*time.Second, 200*time.Millisecond, "AuthManager should load credential from secret")

	// Save the old credentials
	secret.ResourceVersion = "2"
	secret.Data["username"] = []byte("newadmin")
	secret.Data["password-hash"] = testPasswordHash(t, "newpassword")
	secret.Data["bearer-token"] = []byte("sk-test-456")

	_, err = clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Update(ctx, secret, metav1.UpdateOptions{})
	require.NoError(t, err)

	cs.handleWatchEvent(secretName, watch.Event{
		Type:   watch.Added,
		Object: secret,
	})

	// Check that the old credentials no longer work
	assert.Eventually(t, func() bool {
		return !authManager.ValidateCredentials("admin", "password") && !bearerAccepted(authManager, "sk-test-123")
	}, 5*time.Second, 200*time.Millisecond, "Old credentials should be invalidated")

	// Check that the new credentials work
	assert.Eventually(t, func() bool {
		return authManager.ValidateCredentials("newadmin", "newpassword") && bearerAccepted(authManager, "sk-test-456")
	}, 5*time.Second, 200*time.Millisecond, "AuthManager should load updated credentials")
}

// TestSecretController_MultipleRealSubscribers checks CertificateManager
// and AuthManager working at the same time
func TestSecretController_MultipleRealSubscribers(t *testing.T) {
	tlsSecretName := "test-tls-secret"
	authSecretName := "job-operator-api-auth"

	certPEM, keyPEM := testutil.GenerateTestCertificates(t, "", false)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Create the clientset in advance
	k8s := testutil_k8s.NewTestK8s(t)
	defer k8s.Cleanup()

	clientset := k8s.Client

	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)

	certManager := certificates.NewCertificateManager(context.Background(), clientset, testutil.NewTestLogger(t))
	defer t.Cleanup(certManager.Shutdown)

	authManager := auth.NewAuthManager(ctx, clientset, testutil.NewTestLogger(t), nil)

	// The Secrets and the subscriber Init run BEFORE the controller starts: the production order
	// (dispatcher.Run: certificates.Init/auth.Init, then the k8s controller start)
	tlsSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            tlsSecretName,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"tls.crt": certPEM,
			"tls.key": keyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	authSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            authSecretName,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"username":      []byte("admin"),
			"password-hash": testPasswordHash(t, "password"),
			"bearer-token":  []byte("sk-test-123"),
		},
	}

	_, cs, _, controllerCancel := setupSecretTestControllerWithHook(t, clientset, func() {
		tlsSecret.Namespace = conf.Config.Kubernetes.Namespace
		authSecret.Namespace = conf.Config.Kubernetes.Namespace

		_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, tlsSecret, metav1.CreateOptions{})
		require.NoError(t, err)

		_, err = clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, authSecret, metav1.CreateOptions{})
		require.NoError(t, err)

		require.NoError(t, certManager.Init(context.Background(),
			map[string]certificates.TLSSecretRef{tlsSecretName: {Name: tlsSecretName}},
			map[string][]string{tlsSecretName: {"test-action"}},
		))

		require.NoError(t, authManager.Init(ctx, authSecretName))
	}, certManager, authManager)
	defer controllerCancel()

	// Events
	cs.handleWatchEvent(tlsSecretName, watch.Event{
		Type:   watch.Added,
		Object: tlsSecret,
	})

	cs.handleWatchEvent(authSecretName, watch.Event{
		Type:   watch.Added,
		Object: authSecret,
	})

	// Check TLS
	assert.Eventually(t, func() bool {
		bundle, err := certManager.GetTLSBundle(tlsSecretName)

		return err == nil && bundle != nil
	}, 5*time.Second, 200*time.Millisecond, "CertificateManager should load TLS secret")

	// Check auth
	assert.Eventually(t, func() bool {
		return authManager.ValidateCredentials("admin", "password") && bearerAccepted(authManager, "sk-test-123")
	}, 5*time.Second, 200*time.Millisecond, "AuthManager should load auth secret")
}
