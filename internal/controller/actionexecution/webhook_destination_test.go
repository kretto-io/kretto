package actionexecution

// Tests that pin the defect "the target and its parameters are taken from the informer cache, not from the API".
// Because of that an Action edit (URL, method, webhook presence) is applied with a delay — or not applied
// at all if the cache is stale — and the attempt record does not show where the notification went.
//
// The "…FromAPI…" test FAILS on the unfixed code; the credentials test is a guard (always green:
// Secret values are read at send time, not frozen).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
)

// setupReconcilerWithStaleCache assembles a reconciler whose "cache" (r.Client) and API (r.APIClient)
// return DIFFERENT versions of the Action — this reproduces the informer lagging behind the actual state
// in the API (exactly the case that reading the target via APIClient must fix).
func setupReconcilerWithStaleCache(t *testing.T, cachedAction, actualAction *actionv1.Action, objects ...runtime.Object) *Reconciler {
	t.Helper()

	r, _, _ := setupTestReconcilerWith(t, nil, append([]runtime.Object{cachedAction}, objects...)...)

	// The API returns the actual state; the namespace is set manually — setupTestReconciler did not touch it.
	actualAction.Namespace = conf.Config.Kubernetes.Namespace

	r.APIClient = testutil.NewFakeClientBuilder().
		WithScheme(r.Scheme).
		WithRuntimeObjects(append([]runtime.Object{actualAction}, objects...)...).
		WithStatusSubresource(&actionv1.ActionExecution{}).
		Build()

	return r
}

// TestReconcile_DestinationReadFromAPINotCache checks that the URL and method are taken from the API, not from the cache:
// an Action edit (fix-forward) must apply to the very next attempt.
// Before the fix: the target was read by the cache client → the attempt went to the stale URL with the old method.
func TestReconcile_DestinationReadFromAPINotCache(t *testing.T) {
	var (
		mu      sync.Mutex
		methods []string
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		methods = append(methods, r.Method)
		mu.Unlock()

		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	// The cache is stale: the old (dead) URL and POST. In the API — the already fixed URL and method.
	cachedAction := testAction("test-action", "http://127.0.0.1:1", 3, 30)
	actualAction := testAction("test-action", server.URL, 3, 30)
	actualAction.Spec.Params.Completion.Webhook.Method = http.MethodPatch

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	r := setupReconcilerWithStaleCache(t, cachedAction, actualAction, ae)
	drainStartupEvents(r.startupEvents)

	_, err := r.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)

	updated := fetchExecution(t, r, ae)
	require.NotNil(t, updated.Status.Delivery)

	assert.Equal(t, actionv1.DeliveryStateDelivered, updated.Status.Delivery.State,
		"the target must be read from the API: an Action edit must apply to the very next attempt")
	require.Len(t, updated.Status.Delivery.Attempts, 1)
	assert.Equal(t, int32(http.StatusOK), updated.Status.Delivery.Attempts[0].StatusCode)
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{http.MethodPatch}, methods,
		"the request must go to the actual URL with the actual method")
}

// TestReconcile_DeliveryWhenWebhookOnlyInAPI checks that the webhook presence is determined by the API:
// if the cache configuration is still "empty" (or already removed) while the API has a webhook — the delivery must be performed.
// Before the fix: the configuration was taken from the cache → the delivery was closed with the "webhook is not configured" reason.
func TestReconcile_DeliveryWhenWebhookOnlyInAPI(t *testing.T) {
	var requests int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	// The cache has no webhook, the API does (e.g. the edit was just applied via GitOps).
	cachedAction := testAction("test-action", "", 3, 30)
	actualAction := testAction("test-action", server.URL, 3, 30)

	lastAttempt := metav1.NewTime(time.Now().Add(-deliveryStuckAge))
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State: actionv1.DeliveryStateRetrying,
		Attempts: []actionv1.DeliveryAttempt{
			{AttemptNumber: 1, TimeStamp: lastAttempt, StatusCode: http.StatusServiceUnavailable, Error: "unexpected status code 503"},
		},
		LastAttemptAt: &lastAttempt,
		NextRetryTime: &metav1.Time{Time: lastAttempt.Time.Add(time.Minute)},
	})

	r := setupReconcilerWithStaleCache(t, cachedAction, actualAction, ae)
	drainStartupEvents(r.startupEvents)

	_, err := r.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)

	updated := fetchExecution(t, r, ae)
	require.NotNil(t, updated.Status.Delivery)

	assert.Equal(t, actionv1.DeliveryStateDelivered, updated.Status.Delivery.State,
		"the webhook presence must be determined by the API, otherwise the delivery is closed as \"not configured\" by a stale cache")
	assert.Equal(t, int32(1), atomic.LoadInt32(&requests))
}

// TestReconcile_CredentialsResolvedFromRegistry — a guard test: Secret values are not frozen
// in the status, but taken from the registry snapshot at send time, so the Secret can appear/change
// after the delivery has started. The target lives in the Action, the credentials — in Secret references.
func TestReconcile_CredentialsResolvedFromRegistry(t *testing.T) {
	var (
		mu            sync.Mutex
		authorization string
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		authorization = r.Header.Get("Authorization")
		mu.Unlock()

		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)
	action.Spec.Params.Completion.Webhook.Auth = &actionv1.AuthConfig{
		BearerToken: &actionv1.BearerTokenConfig{
			TokenSecretRef: &actionv1.SecretKeySelector{
				Name: "webhook-token",
				Key:  "token",
			},
		},
	}

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	r, _, _ := setupTestReconciler(t, action, ae)
	drainStartupEvents(r.startupEvents)

	// The Secret appears after the delivery has started: in production the reference is registered by
	// the Action reconciliation (syncWebhookCredentialSecrets), and the value arrives with a Secret event. Here both steps
	// are called explicitly — the action controller and the secret controller are not running in the test.
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "webhook-token",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Data: map[string][]byte{"token": []byte("s3cret-token")},
	}
	require.NoError(t, r.Create(context.Background(), secret))

	registerDeliverySecret(t, r.SecretRegistry, "webhook-token", "test-action", secret)

	_, err := r.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)

	updated := fetchExecution(t, r, ae)
	require.NotNil(t, updated.Status.Delivery)
	require.Equal(t, actionv1.DeliveryStateDelivered, updated.Status.Delivery.State)

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, "Bearer s3cret-token", authorization,
		"the credentials must be read from the Secret at send time, not frozen in the status")
}

// TestSendWebhook_TruncatesRejectionBody checks that the receiver response body does not bloat the record:
// the error text keeps at most maxRejectionBodyBytes of the body.
func TestSendWebhook_TruncatesRejectionBody(t *testing.T) {
	longBody := strings.Repeat("x", 5000)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(longBody))
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	r, _, _ := setupTestReconciler(t)

	attempt := r.sendWebhook(context.Background(), ae, action)

	require.Contains(t, attempt.Error, "unexpected status code 502")
	assert.LessOrEqual(t, len(attempt.Error), 600,
		"the error text must keep at most maxRejectionBodyBytes (512) characters of the response body")
}

// reconcileOnce runs the reconciliation of an execution record (a wrapper for brevity in tests).
func reconcileOnce(t *testing.T, r *Reconciler, ae *actionv1.ActionExecution) error {
	t.Helper()

	_, err := r.Reconcile(context.Background(), reconcileRequest(ae))

	return err
}

// makeRetryDue moves the scheduled attempt into the past so the next Reconcile sends the request right away.
func makeRetryDue(t *testing.T, r *Reconciler, ae *actionv1.ActionExecution) {
	t.Helper()

	exec := fetchExecution(t, r, ae)
	patch := client.MergeFrom(exec.DeepCopy())

	past := metav1.NewTime(time.Now().Add(-time.Minute))
	exec.Status.Delivery.NextRetryTime = &past

	require.NoError(t, r.Status().Patch(context.Background(), exec, patch))
}

// updateActionWebhookURL edits the webhook URL in the Action (the GitOps/administrator role).
func updateActionWebhookURL(t *testing.T, r *Reconciler, action *actionv1.Action, webhookURL string) {
	t.Helper()

	updated := &actionv1.Action{}
	require.NoError(t, r.Get(context.Background(), types.NamespacedName{
		Name:      action.Name,
		Namespace: action.Namespace,
	}, updated))

	updated.Spec.Params.Completion.Webhook.URL = webhookURL
	require.NoError(t, r.Update(context.Background(), updated))
}

// TestDeliveryAttempt_TargetRecordedAsDelta checks the delta in the target record: the URL goes into the attempt on first
// use and on change, while a repeat to the same URL stays empty ("as in the previous attempt") —
// otherwise the attempt history would duplicate the same URL N times.
func TestDeliveryAttempt_TargetRecordedAsDelta(t *testing.T) {
	var calls int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// The first two attempts fail, the third one (after the URL edit) succeeds.
		if atomic.AddInt32(&calls, 1) <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)

			return
		}

		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL+"/first", 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	r, _, _ := setupTestReconciler(t, action, ae)
	drainStartupEvents(r.startupEvents)

	// Attempt 1: the URL is used for the first time → recorded.
	require.NoError(t, reconcileOnce(t, r, ae))

	first := fetchExecution(t, r, ae)
	require.Len(t, first.Status.Delivery.Attempts, 1)
	assert.Equal(t, server.URL+"/first", first.Status.Delivery.Attempts[0].URL)
	assert.Equal(t, http.MethodPost, first.Status.Delivery.Attempts[0].Method)

	// Attempt 2 to the same URL → empty in the record (delta).
	makeRetryDue(t, r, ae)
	require.NoError(t, reconcileOnce(t, r, ae))

	second := fetchExecution(t, r, ae)
	require.Len(t, second.Status.Delivery.Attempts, 2)
	assert.Empty(t, second.Status.Delivery.Attempts[1].URL, "the URL did not change — not written again")
	assert.Empty(t, second.Status.Delivery.Attempts[1].Method)

	// Action edit (fix-forward) + attempt 3 → the new URL is recorded.
	updateActionWebhookURL(t, r, action, server.URL+"/second")
	makeRetryDue(t, r, ae)
	require.NoError(t, reconcileOnce(t, r, ae))

	third := fetchExecution(t, r, ae)
	require.Len(t, third.Status.Delivery.Attempts, 3)
	require.Equal(t, actionv1.DeliveryStateDelivered, third.Status.Delivery.State)
	assert.Equal(t, server.URL+"/second", third.Status.Delivery.Attempts[2].URL,
		"the URL change must be visible in the attempt history")
}

// TestRedactURLQuery checks that the URL gets into the audit without query and fragment (tokens may live there).
func TestRedactURLQuery(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		expected string
	}{
		{
			name:     "query and fragment cut out",
			raw:      "https://erp.example/hook?token=s3cret#fragment",
			expected: "https://erp.example/hook",
		},
		{
			name:     "a URL without query is unchanged",
			raw:      "https://erp.example:8443/hook/path",
			expected: "https://erp.example:8443/hook/path",
		},
		{
			name:     "a broken URL is returned as is",
			raw:      "://bad url",
			expected: "://bad url",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, redactURLQuery(tc.raw))
		})
	}
}

// TestLastRecordedTarget checks finding the last non-empty target in the history: the URL is stored as a delta,
// so empty (and synthetic, without a URL) attempts are skipped.
func TestLastRecordedTarget(t *testing.T) {
	tests := []struct {
		name           string
		attempts       []actionv1.DeliveryAttempt
		expectedURL    string
		expectedMethod string
	}{
		{
			name: "empty history",
		},
		{
			name:           "a single attempt with a URL",
			attempts:       []actionv1.DeliveryAttempt{{AttemptNumber: 1, URL: "https://a", Method: http.MethodPost}},
			expectedURL:    "https://a",
			expectedMethod: http.MethodPost,
		},
		{
			name: "the last change is taken, not the last record",
			attempts: []actionv1.DeliveryAttempt{
				{AttemptNumber: 1, URL: "https://a", Method: http.MethodPost},
				{AttemptNumber: 2},
				{AttemptNumber: 3, URL: "https://b", Method: http.MethodPatch},
				{AttemptNumber: 4},
			},
			expectedURL:    "https://b",
			expectedMethod: http.MethodPatch,
		},
		{
			name: "a synthetic attempt without a URL does not break the delta",
			attempts: []actionv1.DeliveryAttempt{
				{AttemptNumber: 1, URL: "https://a", Method: http.MethodPost},
				{AttemptNumber: 2, Error: "exceeded maximum attempts (3)"},
			},
			expectedURL:    "https://a",
			expectedMethod: http.MethodPost,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotURL, gotMethod := lastRecordedTarget(tc.attempts)

			assert.Equal(t, tc.expectedURL, gotURL)
			assert.Equal(t, tc.expectedMethod, gotMethod)
		})
	}
}
