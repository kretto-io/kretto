package actionexecution

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
)

// TestSendWebhook_WithHTTPProxy checks webhook delivery through an HTTP proxy.
// Checked:
// - the request passes through the proxy successfully
// - the proxy receives the request (the target is plain HTTP, so no CONNECT tunnel is involved)
func TestSendWebhook_WithHTTPProxy(t *testing.T) {
	var proxyRequests []string

	// Create a test proxy server
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyRequests = append(proxyRequests, r.Method+" "+r.URL.String())

		if r.Method == http.MethodConnect {
			w.WriteHeader(http.StatusOK)
			return
		}

		// For plain http requests
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	}))
	defer proxyServer.Close()

	// Create the target server
	targetServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer targetServer.Close()

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Completion: actionv1.CompletionConfig{
					Webhook: &actionv1.WebhookConfig{
						URL:             targetServer.URL,
						Method:          http.MethodPost,
						SuccessStatuses: []int32{200},
						TimeoutSeconds:  30,
						Proxy: &actionv1.ProxyConfig{
							URL: proxyServer.URL,
						},
					},
				},
			},
		},
	}

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	r, _, _ := setupTestReconciler(t)

	attempt := r.sendWebhook(context.Background(), ae, action)
	assert.Empty(t, attempt.Error, "delivery through the proxy must succeed")
	assert.Equal(t, int32(200), attempt.StatusCode)
	assert.NotEmpty(t, proxyRequests, "the proxy must receive the request")
}

// TestSendWebhook_WithProxyBasicAuth checks webhook delivery through a proxy with Basic authentication.
// Checked:
// - the proxy receives the Proxy-Authorization header
// - the credentials are encoded in Base64 correctly
func TestSendWebhook_WithProxyBasicAuth(t *testing.T) {
	var receivedProxyAuth string
	expectedUsername := "proxyuser"
	expectedPassword := "proxypass"

	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedProxyAuth = r.Header.Get("Proxy-Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer proxyServer.Close()

	// Create the target server
	targetServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer targetServer.Close()

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "proxy-auth-secret",
		},
		Data: map[string][]byte{
			"password": []byte(expectedPassword),
		},
	}

	r, _, clientset := setupTestReconciler(t, secret)

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Completion: actionv1.CompletionConfig{
					Webhook: &actionv1.WebhookConfig{
						URL:             targetServer.URL,
						Method:          http.MethodPost,
						SuccessStatuses: []int32{200},
						TimeoutSeconds:  30,
						Proxy: &actionv1.ProxyConfig{
							URL: proxyServer.URL,
							Auth: &actionv1.BasicAuthConfig{
								Username: expectedUsername,
								Password: &actionv1.SecretKeySelector{
									Name: "proxy-auth-secret",
									Key:  "password",
								},
							},
						},
					},
				},
			},
		},
	}

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	err = r.Create(context.Background(), action)
	require.NoError(t, err)

	err = r.Create(context.Background(), ae)
	require.NoError(t, err)

	attempt := r.sendWebhook(context.Background(), ae, action)
	assert.Empty(t, attempt.Error)
	assert.Equal(t, int32(200), attempt.StatusCode)
	assert.NotEmpty(t, receivedProxyAuth, "the proxy must receive the Proxy-Authorization header")
	assert.Contains(t, receivedProxyAuth, "Basic")

	encodedPart := receivedProxyAuth[len("Basic "):]
	decoded, err := base64.StdEncoding.DecodeString(encodedPart)
	require.NoError(t, err)
	assert.Equal(t, expectedUsername+":"+expectedPassword, string(decoded))
}

// TestSendWebhook_WithProxyMissingAuthSecret checks handling of a missing Secret for proxy authentication.
func TestSendWebhook_WithProxyMissingAuthSecret(t *testing.T) {
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer proxyServer.Close()

	// Create the target server
	targetServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer targetServer.Close()

	r, _, _ := setupTestReconciler(t)

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Completion: actionv1.CompletionConfig{
					Webhook: &actionv1.WebhookConfig{
						URL:             targetServer.URL,
						Method:          http.MethodPost,
						SuccessStatuses: []int32{200},
						TimeoutSeconds:  30,
						Proxy: &actionv1.ProxyConfig{
							URL: proxyServer.URL,
							Auth: &actionv1.BasicAuthConfig{
								Username: "testuser",
								Password: &actionv1.SecretKeySelector{
									Name: "non-existent-secret",
									Key:  "password",
								},
							},
						},
					},
				},
			},
		},
	}

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	attempt := r.sendWebhook(context.Background(), ae, action)
	assert.NotEmpty(t, attempt.Error)
	assert.Contains(t, attempt.Error, "failed to get proxy auth secret")
	assert.Equal(t, int32(0), attempt.StatusCode)
}
