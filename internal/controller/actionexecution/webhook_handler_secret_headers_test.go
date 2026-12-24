package actionexecution

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
)

// testActionWithWebhook assembles an Action with the given webhook configuration
func testActionWithWebhook(name string, webhook *actionv1.WebhookConfig) *actionv1.Action {
	return &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Completion: actionv1.CompletionConfig{Webhook: webhook},
			},
		},
	}
}

// sendWebhookForAction creates the Action and ActionExecution in the API and performs one delivery attempt
func sendWebhookForAction(t *testing.T, reconciler *Reconciler, action *actionv1.Action) actionv1.DeliveryAttempt {
	t.Helper()

	ctx := context.Background()

	require.NoError(t, reconciler.Create(ctx, action))

	ae := testActionExecution("test-execution", action.Name, actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})
	require.NoError(t, reconciler.Create(ctx, ae))

	return reconciler.sendWebhook(ctx, ae, action)
}

// TestSendWebhook_WithSecretHeader checks a header whose value is read from a Secret.
//
// Route: Webhook.HeadersFromSecrets -> webhookSecretKey -> req.Header
func TestSendWebhook_WithSecretHeader(t *testing.T) {
	var receivedHeader string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedHeader = r.Header.Get("X-Api-Token")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "headers-secret"},
		Data:       map[string][]byte{"token": []byte("s3cret-token")},
	}

	reconciler, _, clientset := setupTestReconciler(t, secret)

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

	action := testActionWithWebhook("test-action", &actionv1.WebhookConfig{
		URL:             server.URL,
		Method:          http.MethodPost,
		SuccessStatuses: []int32{200},
		TimeoutSeconds:  30,
		HeadersFromSecrets: map[string]actionv1.SecretKeySelector{
			"X-Api-Token": {Name: "headers-secret", Key: "token"},
		},
	})

	attempt := sendWebhookForAction(t, reconciler, action)

	assert.Empty(t, attempt.Error)
	assert.Equal(t, int32(200), attempt.StatusCode)
	assert.Equal(t, "s3cret-token", receivedHeader)
}

// TestSendWebhook_WithSecretHeader_OverridesPlaintext checks the priority: the value from the Secret
// overrides a same-named header from headers
func TestSendWebhook_WithSecretHeader_OverridesPlaintext(t *testing.T) {
	var receivedHeader string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedHeader = r.Header.Get("X-Api-Token")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "headers-secret"},
		Data:       map[string][]byte{"token": []byte("from-secret")},
	}

	reconciler, _, clientset := setupTestReconciler(t, secret)

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

	action := testActionWithWebhook("test-action", &actionv1.WebhookConfig{
		URL:             server.URL,
		Method:          http.MethodPost,
		SuccessStatuses: []int32{200},
		TimeoutSeconds:  30,
		Headers: map[string]string{
			"X-Api-Token": "from-plaintext",
		},
		HeadersFromSecrets: map[string]actionv1.SecretKeySelector{
			"X-Api-Token": {Name: "headers-secret", Key: "token"},
		},
	})

	attempt := sendWebhookForAction(t, reconciler, action)

	assert.Empty(t, attempt.Error)
	assert.Equal(t, int32(200), attempt.StatusCode)
	assert.Equal(t, "from-secret", receivedHeader)
}

// TestSendWebhook_WithSecretHeader_MissingKey checks behavior when the key is absent in the Secret:
// the delivery attempt fails with a clear error and the request is not sent
func TestSendWebhook_WithSecretHeader_MissingKey(t *testing.T) {
	var requests int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "headers-secret"},
		Data:       map[string][]byte{"another-key": []byte("value")},
	}

	reconciler, _, clientset := setupTestReconciler(t, secret)

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

	action := testActionWithWebhook("test-action", &actionv1.WebhookConfig{
		URL:             server.URL,
		Method:          http.MethodPost,
		SuccessStatuses: []int32{200},
		TimeoutSeconds:  30,
		HeadersFromSecrets: map[string]actionv1.SecretKeySelector{
			"X-Api-Token": {Name: "headers-secret", Key: "missing-key"},
		},
	})

	attempt := sendWebhookForAction(t, reconciler, action)

	require.NotEmpty(t, attempt.Error)
	assert.Contains(t, attempt.Error, "failed to get header X-Api-Token from secret")
	assert.Contains(t, attempt.Error, "does not contain key missing-key")
	assert.Equal(t, int32(0), attempt.StatusCode)
	assert.Equal(t, int32(0), atomic.LoadInt32(&requests), "request must not be sent without the required header")
}

// TestSendWebhook_WithSecretHeader_ReservedHeaderSkipped checks that headers managed
// by the delivery cannot be overridden via a Secret
func TestSendWebhook_WithSecretHeader_ReservedHeaderSkipped(t *testing.T) {
	var receivedAuth string
	var receivedContentType string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedAuth = r.Header.Get("Authorization")
		receivedContentType = r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "headers-secret"},
		Data: map[string][]byte{
			"auth":         []byte("hijacked"),
			"content_type": []byte("text/hijacked"),
		},
	}

	reconciler, _, clientset := setupTestReconciler(t, secret)

	_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

	action := testActionWithWebhook("test-action", &actionv1.WebhookConfig{
		URL:             server.URL,
		Method:          http.MethodPost,
		SuccessStatuses: []int32{200},
		TimeoutSeconds:  30,
		HeadersFromSecrets: map[string]actionv1.SecretKeySelector{
			"Authorization": {Name: "headers-secret", Key: "auth"},
			"Content-Type":  {Name: "headers-secret", Key: "content_type"},
		},
	})

	attempt := sendWebhookForAction(t, reconciler, action)

	assert.Empty(t, attempt.Error)
	assert.Equal(t, int32(200), attempt.StatusCode)
	assert.NotEqual(t, "hijacked", receivedAuth, "reserved Authorization header must be skipped")
	assert.NotEqual(t, "text/hijacked", receivedContentType, "reserved Content-Type header must be skipped")
}
