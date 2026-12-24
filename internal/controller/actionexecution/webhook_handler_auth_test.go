package actionexecution

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
)

// TestSendWebhook_WithBasicAuth checks webhook delivery with Basic Authentication.
// Checked:
// - successful authentication on the server
// - the username is loaded from the configuration correctly
// - the password is loaded from the Kubernetes Secret correctly
func TestSendWebhook_WithBasicAuth(t *testing.T) {
	var receivedAuthHeader string
	expectedUsername := "testuser"
	expectedPassword := "supersecretpassword"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedAuthHeader = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	// Create a secret with the password
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "basic-auth-secret",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			"password": []byte(expectedPassword),
		},
	}

	reconciler, _, clientset := setupTestReconciler(t, secret)

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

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
						Auth: &actionv1.AuthConfig{
							BasicAuth: &actionv1.BasicAuthConfig{
								Username: expectedUsername,
								Password: &actionv1.SecretKeySelector{
									Name: "basic-auth-secret",
									Key:  "password",
								},
							},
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
	assert.NotEmpty(t, receivedAuthHeader)
	assert.Contains(t, receivedAuthHeader, "Basic")

	// Decode and check the credentials
	encodedPart := strings.TrimPrefix(receivedAuthHeader, "Basic ")
	decoded, err := base64.StdEncoding.DecodeString(encodedPart)
	require.NoError(t, err)
	assert.Equal(t, expectedUsername+":"+expectedPassword, string(decoded))
}

// TestSendWebhook_WithBasicAuthMissingSecret checks handling of a missing Secret for BasicAuth.
// Checked:
// - the "failed to get basic auth credentials" error is returned
// - the status code = 0
func TestSendWebhook_WithBasicAuthMissingSecret(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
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
						Auth: &actionv1.AuthConfig{
							BasicAuth: &actionv1.BasicAuthConfig{
								Username: "testuser",
								Password: &actionv1.SecretKeySelector{
									Name: "non-existent-secret",
									Key:  "password",
								},
							},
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
	assert.Contains(t, attempt.Error, "failed to get basic auth credentials")
	assert.Equal(t, int32(0), attempt.StatusCode)
}

// TestSendWebhook_WithBasicAuthMissingKey checks handling of a missing key in the Secret for BasicAuth.
// Checked:
// - the "secret does not contain key" error is returned
// - the status code = 0
func TestSendWebhook_WithBasicAuthMissingKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	// Create a secret with the password
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "basic-auth-secret",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			"wrong-key": []byte("somepassword"),
		},
	}

	reconciler, _, clientset := setupTestReconciler(t, secret)

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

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
						Auth: &actionv1.AuthConfig{
							BasicAuth: &actionv1.BasicAuthConfig{
								Username: "testuser",
								Password: &actionv1.SecretKeySelector{
									Name: "basic-auth-secret",
									Key:  "password",
								},
							},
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
	assert.Contains(t, attempt.Error, "does not contain key")
	assert.Equal(t, int32(0), attempt.StatusCode)
}

// TestSendWebhook_WithBasicAuthEmptyPassword checks handling of an empty password in the Secret.
// Checked:
// - the "password is empty" error is returned
// - the status code = 0
func TestSendWebhook_WithBasicAuthEmptyPassword(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	// Create a secret with the password
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "basic-auth-secret",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			"password": []byte(""),
		},
	}

	reconciler, _, clientset := setupTestReconciler(t, secret)

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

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
						Auth: &actionv1.AuthConfig{
							BasicAuth: &actionv1.BasicAuthConfig{
								Username: "testuser",
								Password: &actionv1.SecretKeySelector{
									Name: "basic-auth-secret",
									Key:  "password",
								},
							},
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
	assert.Contains(t, attempt.Error, "password is empty")
	assert.Equal(t, int32(0), attempt.StatusCode)
}

// TestSendWebhook_WithBearerToken checks webhook delivery with Bearer Token authentication.
// Checked:
// - successful authentication with a Bearer Token
// - the token is loaded from the Kubernetes Secret correctly
// - the Authorization header is correct
func TestSendWebhook_WithBearerToken(t *testing.T) {
	var receivedAuthHeader string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedAuthHeader = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	// Create a secret with the token
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "bearer-token-secret",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			"token": []byte("eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.test-token"),
		},
	}

	reconciler, _, clientset := setupTestReconciler(t, secret)

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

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
						Auth: &actionv1.AuthConfig{
							BearerToken: &actionv1.BearerTokenConfig{
								TokenSecretRef: &actionv1.SecretKeySelector{
									Name: "bearer-token-secret",
									Key:  "token",
								},
							},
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
	assert.NotEmpty(t, receivedAuthHeader)
	assert.Contains(t, receivedAuthHeader, "Bearer")
	assert.Contains(t, receivedAuthHeader, "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.test-token")
}

// TestSendWebhook_WithBearerTokenMissingSecret checks handling of a missing Secret for Bearer Token.
// Checked:
// - the "failed to get bearer token" error is returned
// - the status code = 0
func TestSendWebhook_WithBearerTokenMissingSecret(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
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
						Auth: &actionv1.AuthConfig{
							BearerToken: &actionv1.BearerTokenConfig{
								TokenSecretRef: &actionv1.SecretKeySelector{
									Name: "non-existent-secret",
									Key:  "token",
								},
							},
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
	assert.Contains(t, attempt.Error, "failed to get bearer token")
	assert.Equal(t, int32(0), attempt.StatusCode)
}

// TestSendWebhook_WithBearerTokenMissingKey checks handling of a missing key in the Secret for Bearer Token.
// Checked:
// - the "does not contain key" error is returned
// - the status code = 0
func TestSendWebhook_WithBearerTokenMissingKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "bearer-token-secret",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			"wrong-key": []byte("some-token"),
		},
	}

	reconciler, _, clientset := setupTestReconciler(t, secret)

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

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
						Auth: &actionv1.AuthConfig{
							BearerToken: &actionv1.BearerTokenConfig{
								TokenSecretRef: &actionv1.SecretKeySelector{
									Name: "bearer-token-secret",
									Key:  "token",
								},
							},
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
	assert.Contains(t, attempt.Error, "does not contain key")
	assert.Equal(t, int32(0), attempt.StatusCode)
}

// TestSendWebhook_WithBearerTokenEmpty checks handling of an empty token in the Secret.
// Checked:
// - the "token is empty" error is returned
// - the status code = 0
func TestSendWebhook_WithBearerTokenEmpty(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "bearer-token-secret",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{
			"token": []byte(""),
		},
	}

	reconciler, _, clientset := setupTestReconciler(t, secret)

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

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
						Auth: &actionv1.AuthConfig{
							BearerToken: &actionv1.BearerTokenConfig{
								TokenSecretRef: &actionv1.SecretKeySelector{
									Name: "bearer-token-secret",
									Key:  "token",
								},
							},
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
	assert.Contains(t, attempt.Error, "token is empty")
	assert.Equal(t, int32(0), attempt.StatusCode)
}
