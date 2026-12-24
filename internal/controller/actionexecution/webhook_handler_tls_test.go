package actionexecution

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
)

// TestSendWebhook_WithTLSFromSecret checks webhook delivery to an HTTPS endpoint
// using TLS certificates from a Kubernetes Secret.
// Checked:
// - the client certificate is loaded from the Secret correctly
// - the TLS connection is established successfully
// - the webhook is delivered with status 200 OK
func TestSendWebhook_WithTLSFromSecret(t *testing.T) {
	serverCertPEM, serverKeyPEM := testutil.GenerateTestCertificates(t, "", false)

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	cert, err := tls.X509KeyPair(serverCertPEM, serverKeyPEM)
	require.NoError(t, err)

	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	defer server.Close()

	// Create a secret with TLS certificates
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "webhook-tls-secret",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			"ca.crt":  serverCertPEM,
			"tls.crt": serverCertPEM,
			"tls.key": serverKeyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	reconciler, _, clientset := setupTestReconciler(t)

	_, err = clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

	reconciler.CertificateManager.RegisterTLSSecret("webhook-tls-secret", "test-action")

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-action",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Completion: actionv1.CompletionConfig{
					Webhook: &actionv1.WebhookConfig{
						URL:    server.URL,
						Method: http.MethodPost,
						TLS: &actionv1.WebhookTLSConfig{
							SecretName: "webhook-tls-secret",
						},
						SuccessStatuses: []int32{200},
						TimeoutSeconds:  30,
					},
				},
			},
		},
	}

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	err = reconciler.Create(context.Background(), action)
	require.NoError(t, err)

	err = reconciler.Create(context.Background(), ae)
	require.NoError(t, err)

	attempt := reconciler.sendWebhook(context.Background(), ae, action)

	assert.Empty(t, attempt.Error)
	assert.Equal(t, int32(200), attempt.StatusCode)
}

// TestSendWebhook_WithTLSExpired checks webhook delivery with an expired certificate.
// Checked:
// - an expired certificate produces a TLS error
// - the "HTTP request failed" error is returned
// - the status code = 0
func TestSendWebhook_WithTLSExpired(t *testing.T) {
	serverCertPEM, serverKeyPEM := testutil.GenerateTestCertificates(t, "", true)

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	cert, err := tls.X509KeyPair(serverCertPEM, serverKeyPEM)
	require.NoError(t, err)

	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	defer server.Close()

	// Create a secret with TLS certificates
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "expired-secret",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			"ca.crt":  serverCertPEM,
			"tls.crt": serverCertPEM,
			"tls.key": serverKeyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	reconciler, _, clientset := setupTestReconciler(t)

	_, err = clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

	reconciler.CertificateManager.RegisterTLSSecret("expired-secret", "test-action")

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-action",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Completion: actionv1.CompletionConfig{
					Webhook: &actionv1.WebhookConfig{
						URL:    server.URL,
						Method: http.MethodPost,
						TLS: &actionv1.WebhookTLSConfig{
							SecretName:         "expired-secret",
							InsecureSkipVerify: false,
						},
						SuccessStatuses: []int32{200},
						TimeoutSeconds:  30,
					},
				},
			},
		},
	}

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	attempt := reconciler.sendWebhook(context.Background(), ae, action)

	assert.NotEmpty(t, attempt.Error)
	assert.Contains(t, attempt.Error, "HTTP request failed")
	assert.Equal(t, int32(0), attempt.StatusCode)
}

// TestSendWebhook_WithTLSAndCABundle checks webhook delivery with CA certificate validation.
// Checked:
// - the CA certificate is loaded from the Secret
// - the server certificate is validated by the CA successfully
// - delivery succeeds
func TestSendWebhook_WithTLSAndCABundle(t *testing.T) {
	// Generate the CA and the server certificate
	caCertPEM, caKeyPEM := testutil.GenerateCACertificate()
	serverCertPEM, serverKeyPEM := testutil.GenerateServerCertificateWithCA(caCertPEM, caKeyPEM, "localhost")

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	cert, err := tls.X509KeyPair(serverCertPEM, serverKeyPEM)
	require.NoError(t, err)

	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	defer server.Close()

	// Create a secret with TLS certificates
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "ca-validated-secret",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			"ca.crt":  caCertPEM,
			"tls.crt": serverCertPEM,
			"tls.key": serverKeyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	reconciler, _, clientset := setupTestReconciler(t)

	_, err = clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

	reconciler.CertificateManager.RegisterTLSSecret("ca-validated-secret", "test-action")

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-action",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Completion: actionv1.CompletionConfig{
					Webhook: &actionv1.WebhookConfig{
						URL:    server.URL,
						Method: http.MethodPost,
						TLS: &actionv1.WebhookTLSConfig{
							SecretName: "ca-validated-secret",
						},
						SuccessStatuses: []int32{200},
						TimeoutSeconds:  30,
					},
				},
			},
		},
	}

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	err = reconciler.Create(context.Background(), action)
	require.NoError(t, err)

	err = reconciler.Create(context.Background(), ae)
	require.NoError(t, err)

	attempt := reconciler.sendWebhook(context.Background(), ae, action)

	assert.Empty(t, attempt.Error)
	assert.Equal(t, int32(200), attempt.StatusCode)
}

// TestSendWebhook_WithTLSInsecureSkipVerify checks webhook delivery with certificate verification disabled.
// Checked:
// - with InsecureSkipVerify=true the request succeeds even with a self-signed certificate
// - no TLS error occurs
// - delivery succeeds
func TestSendWebhook_WithTLSInsecureSkipVerify(t *testing.T) {
	serverCertPEM, serverKeyPEM := testutil.GenerateTestCertificates(t, "", false)

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	cert, err := tls.X509KeyPair(serverCertPEM, serverKeyPEM)
	require.NoError(t, err)

	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	defer server.Close()

	// Create a secret with TLS certificates
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "insecure-secret",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			//"ca.crt":  serverCertPEM,
			"tls.crt": serverCertPEM,
			"tls.key": serverKeyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	reconciler, _, clientset := setupTestReconciler(t)

	_, err = clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

	reconciler.CertificateManager.RegisterTLSSecret("insecure-secret", "test-action")

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-action",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Completion: actionv1.CompletionConfig{
					Webhook: &actionv1.WebhookConfig{
						URL:    server.URL,
						Method: http.MethodPost,
						TLS: &actionv1.WebhookTLSConfig{
							SecretName:         "insecure-secret",
							InsecureSkipVerify: true,
						},
						SuccessStatuses: []int32{200},
						TimeoutSeconds:  30,
					},
				},
			},
		},
	}

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	err = reconciler.Create(context.Background(), action)
	require.NoError(t, err)

	err = reconciler.Create(context.Background(), ae)
	require.NoError(t, err)

	attempt := reconciler.sendWebhook(context.Background(), ae, action)

	assert.Empty(t, attempt.Error, "with InsecureSkipVerify = true no error must occur")
	assert.Equal(t, int32(200), attempt.StatusCode)
}

// TestSendWebhook_WithTLSMissingSecret checks handling of a missing TLS secret.
// Checked:
// - the "failed to get TLS bundle" error is returned
// - the status code = 0 (the request was not sent)
func TestSendWebhook_WithTLSMissingSecret(t *testing.T) {
	serverCertPEM, serverKeyPEM := testutil.GenerateTestCertificates(t, "", false)

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	cert, err := tls.X509KeyPair(serverCertPEM, serverKeyPEM)
	require.NoError(t, err)

	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	defer server.Close()

	reconciler, _, _ := setupTestReconciler(t)

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-action",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Completion: actionv1.CompletionConfig{
					Webhook: &actionv1.WebhookConfig{
						URL:    server.URL,
						Method: http.MethodPost,
						TLS: &actionv1.WebhookTLSConfig{
							SecretName: "non-existent-secret",
						},
						SuccessStatuses: []int32{200},
						TimeoutSeconds:  30,
					},
				},
			},
		},
	}

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	attempt := reconciler.sendWebhook(context.Background(), ae, action)

	assert.NotEmpty(t, attempt.Error)
	assert.Contains(t, attempt.Error, "failed to get TLS bundle")
	assert.Equal(t, int32(0), attempt.StatusCode)
}

// TestHandleWebhook_WithTLSSuccessfulDelivery checks the full cycle of successful webhook delivery to an HTTPS endpoint.
// Checked:
// - the webhook is sent to the HTTPS server with TLS from the Secret
// - the delivery status changes to Delivered
// - one successful attempt with code 200 is recorded
func TestHandleWebhook_WithTLSSuccessfulDelivery(t *testing.T) {
	serverCertPEM, serverKeyPEM := testutil.GenerateTestCertificates(t, "", false)

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	cert, err := tls.X509KeyPair(serverCertPEM, serverKeyPEM)
	require.NoError(t, err)

	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	defer server.Close()

	// Create a secret with TLS certificates
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "webhook-tls-secret",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			"ca.crt":  serverCertPEM,
			"tls.crt": serverCertPEM,
			"tls.key": serverKeyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	reconciler, _, clientset := setupTestReconciler(t)

	_, err = clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

	reconciler.CertificateManager.RegisterTLSSecret("webhook-tls-secret", "test-action")

	action := testAction("test-action", server.URL, 3, 30)
	action.Spec.Params.Completion.Webhook.TLS = &actionv1.WebhookTLSConfig{
		SecretName: "webhook-tls-secret",
	}

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	err = reconciler.Create(context.Background(), action)
	require.NoError(t, err)

	err = reconciler.Create(context.Background(), ae)
	require.NoError(t, err)

	result, err := reconciler.handleWebhook(context.Background(), ae)
	assert.NoError(t, err)
	assert.Nil(t, result)

	updatedAE := &actionv1.ActionExecution{}
	err = reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: ae.Namespace,
	}, updatedAE)
	require.NoError(t, err)

	assert.Equal(t, actionv1.DeliveryStateDelivered, updatedAE.Status.Delivery.State)
	assert.Len(t, updatedAE.Status.Delivery.Attempts, 1)
	assert.Equal(t, int32(200), updatedAE.Status.Delivery.Attempts[0].StatusCode)
}

// TestHandleWebhook_WithTLSSecretRotation checks handling of TLS certificate rotation in the Secret.
// Checked:
// - after the Secret is updated and the cache invalidated, the new certificate is loaded
// - subsequent webhook requests use the new certificate
// - delivery keeps working without a service restart
func TestHandleWebhook_WithTLSSecretRotation(t *testing.T) {
	oldCertPEM, oldKeyPEM := testutil.GenerateTestCertificates(t, "", false)

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	cert, err := tls.X509KeyPair(oldCertPEM, oldKeyPEM)
	require.NoError(t, err)

	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	defer server.Close()

	// Create a secret with TLS certificates
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "rotating-secret",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			"ca.crt":  oldCertPEM,
			"tls.crt": oldCertPEM,
			"tls.key": oldKeyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	reconciler, _, clientset := setupTestReconciler(t)

	_, err = clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

	reconciler.CertificateManager.RegisterTLSSecret("rotating-secret", "test-action")

	action := testAction("test-action", server.URL, 3, 30)
	action.Spec.Params.Completion.Webhook.TLS = &actionv1.WebhookTLSConfig{
		SecretName: "rotating-secret",
	}

	ae := testActionExecution("execution-1", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	err = reconciler.Create(context.Background(), action)
	require.NoError(t, err)

	err = reconciler.Create(context.Background(), ae)
	require.NoError(t, err)

	// The first delivery succeeds
	result, err := reconciler.handleWebhook(context.Background(), ae)
	assert.NoError(t, err)
	assert.Nil(t, result)

	// Certificate rotation — generate a new one
	newCertPEM, newKeyPEM := testutil.GenerateTestCertificates(t, "", false)

	updatedSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "rotating-secret",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			"ca.crt":  newCertPEM,
			"tls.crt": newCertPEM,
			"tls.key": newKeyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	_, err = clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Update(context.Background(), updatedSecret, metav1.UpdateOptions{})
	require.NoError(t, err)

	// Apply the Secret update event — the same way the watch does it in production
	reconciler.CertificateManager.OnSecretChanged(context.Background(), updatedSecret)

	// Update the server with the new certificate
	newCert, err := tls.X509KeyPair(newCertPEM, newKeyPEM)
	require.NoError(t, err)
	server.TLS.Certificates = []tls.Certificate{newCert}

	// A new execution with the updated certificate
	ae2 := testActionExecution("execution-2", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	err = reconciler.Create(context.Background(), ae2)
	require.NoError(t, err)

	result, err = reconciler.handleWebhook(context.Background(), ae2)
	assert.NoError(t, err)
	assert.Nil(t, result)

	updatedAE2 := &actionv1.ActionExecution{}
	err = reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae2.Name,
		Namespace: ae2.Namespace,
	}, updatedAE2)
	require.NoError(t, err)

	assert.Equal(t, actionv1.DeliveryStateDelivered, updatedAE2.Status.Delivery.State, "after certificate rotation the delivery must succeed")
}

// TestHandleWebhook_WithTLSExpiredCertificate checks handling of an expired certificate.
// Checked:
// - an expired certificate produces a TLS error
// - the delivery moves to the Retrying state
// - a retry is scheduled
func TestHandleWebhook_WithTLSExpiredCertificate(t *testing.T) {
	expiredCertPEM, expiredKeyPEM := testutil.GenerateTestCertificates(t, "", true)

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	cert, err := tls.X509KeyPair(expiredCertPEM, expiredKeyPEM)
	require.NoError(t, err)

	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	defer server.Close()

	// Create a secret with TLS certificates
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "expired-secret",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			"ca.crt":  expiredCertPEM,
			"tls.crt": expiredCertPEM,
			"tls.key": expiredKeyPEM,
		},
		Type: corev1.SecretTypeTLS,
	}

	reconciler, _, clientset := setupTestReconciler(t)

	_, err = clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

	reconciler.CertificateManager.RegisterTLSSecret("expired-secret", "test-action")

	action := testAction("test-action", server.URL, 3, 30)
	action.Spec.Params.Completion.Webhook.TLS = &actionv1.WebhookTLSConfig{
		SecretName:         "expired-secret",
		InsecureSkipVerify: false,
	}

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	err = reconciler.Create(context.Background(), action)
	require.NoError(t, err)

	err = reconciler.Create(context.Background(), ae)
	require.NoError(t, err)

	result, err := reconciler.handleWebhook(context.Background(), ae)
	assert.NoError(t, err)
	assert.NotNil(t, result, "a retry must be scheduled")
	assert.Greater(t, result.RequeueAfter, time.Duration(0))

	updatedAE := &actionv1.ActionExecution{}
	err = reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: ae.Namespace,
	}, updatedAE)
	require.NoError(t, err)

	assert.Equal(t, actionv1.DeliveryStateRetrying, updatedAE.Status.Delivery.State)
	assert.Contains(t, updatedAE.Status.Delivery.Attempts[0].Error, "certificate", "the error must be related to the certificate")
}

// TestBuildTLSConfig_InsecureSkipVerifyWithoutSecret — `tls.insecureSkipVerify: true` without
// `secretName` is a CRD-valid configuration. Server verification is disabled, there is no client
// certificate, and the Secret registry is not used (before the fix — ErrNotRegistered).
//
// Route: buildTLSConfig(TLS{InsecureSkipVerify}) -> tlsconfig.New(opts, Material{})
func TestBuildTLSConfig_InsecureSkipVerifyWithoutSecret(t *testing.T) {
	reconciler, _, _ := setupTestReconciler(t)

	cfg, err := reconciler.buildTLSConfig(&actionv1.WebhookConfig{
		TLS: &actionv1.WebhookTLSConfig{InsecureSkipVerify: true},
	})

	require.NoError(t, err)
	assert.True(t, cfg.InsecureSkipVerify, "server verification is disabled")
	assert.Nil(t, cfg.RootCAs, "no CA pool is set — system roots")
	assert.Nil(t, cfg.GetClientCertificate, "there is no client certificate")
	assert.Empty(t, cfg.Certificates)
}

// TestBuildTLSConfig_MissingSecretStillFails — invariant control: if `secretName` is set but the
// Secret is not registered, the error remains (no silent fallback to system roots).
//
// Route: buildTLSConfig(TLS{SecretName: missing}) -> GetTLSBundle -> ErrNotRegistered
func TestBuildTLSConfig_MissingSecretStillFails(t *testing.T) {
	reconciler, _, _ := setupTestReconciler(t)

	_, err := reconciler.buildTLSConfig(&actionv1.WebhookConfig{
		TLS: &actionv1.WebhookTLSConfig{SecretName: "missing-secret"},
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing-secret")
	assert.Contains(t, err.Error(), "secret is not registered")
}

// TestSendWebhook_InsecureSkipVerifyWithoutSecret — end-to-end scenario: a self-signed HTTPS
// receiver, `tls.insecureSkipVerify: true` without `secretName` → delivery succeeds (200) and the attempt
// has no "secret is not registered" error.
//
// Route: sendWebhook(TLS{InsecureSkipVerify}) -> createHTTPClient -> buildTLSConfig -> HTTPS
func TestSendWebhook_InsecureSkipVerifyWithoutSecret(t *testing.T) {
	serverCertPEM, serverKeyPEM := testutil.GenerateTestCertificates(t, "", false)

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	cert, err := tls.X509KeyPair(serverCertPEM, serverKeyPEM)
	require.NoError(t, err)

	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	defer server.Close()

	reconciler, _, _ := setupTestReconciler(t)

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-action-insecure",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Completion: actionv1.CompletionConfig{
					Webhook: &actionv1.WebhookConfig{
						URL:    server.URL,
						Method: http.MethodPost,
						TLS: &actionv1.WebhookTLSConfig{
							InsecureSkipVerify: true,
						},
						SuccessStatuses: []int32{200},
						TimeoutSeconds:  30,
					},
				},
			},
		},
	}

	ae := testActionExecution("test-execution-insecure", "test-action-insecure", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	require.NoError(t, reconciler.Create(context.Background(), action))
	require.NoError(t, reconciler.Create(context.Background(), ae))

	attempt := reconciler.sendWebhook(context.Background(), ae, action)

	assert.Empty(t, attempt.Error)
	assert.Equal(t, int32(200), attempt.StatusCode)
}
