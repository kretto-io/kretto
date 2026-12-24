package actionexecution

// The tests pin a webhook handling defect: a webhook handling error is lost (the delivery sticks until a process
// restart), and a webhook removed from an Action leaves an already started delivery in Pending/Retrying forever.
//
// All tests in this file FAIL on the unfixed code — that is the confirmation of the problem.
// Expected behavior: Reconcile schedules a retry, and a "stuck" delivery after the wait
// window (30m) expires is finalized as Failed with a reason.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// deliveryStuckAge — the "age" of the last attempt, deliberately larger than the delivery wait window (30m).
const deliveryStuckAge = 45 * time.Minute

// setupTestReconcilerWithInterceptors — setupTestReconciler with API call interceptors.
func setupTestReconcilerWithInterceptors(t *testing.T, funcs interceptor.Funcs, objects ...runtime.Object) *Reconciler {
	t.Helper()

	reconciler, _, _ := setupTestReconcilerWith(t, func(builder *fake.ClientBuilder) {
		builder.WithInterceptorFuncs(funcs)
	}, objects...)

	return reconciler
}

// failFirstStatusPatch simulates a one-off API failure (timeout/5xx): the first status patch is rejected,
// the subsequent ones go to the regular client implementation.
func failFirstStatusPatch(patchErr error) interceptor.Funcs {
	var calls int32

	return interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, subResourceName string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if atomic.AddInt32(&calls, 1) == 1 {
				return patchErr
			}

			return c.SubResource(subResourceName).Patch(ctx, obj, patch, opts...)
		},
	}
}

// stuckDeliveryStatus returns a "stuck" delivery: attempts have not progressed longer than the wait
// window, and the scheduled attempt stayed in the past (i.e. nothing is scheduled).
func stuckDeliveryStatus() *actionv1.DeliveryStatus {
	lastAttempt := metav1.NewTime(time.Now().Add(-deliveryStuckAge))

	return &actionv1.DeliveryStatus{
		State: actionv1.DeliveryStateRetrying,
		Attempts: []actionv1.DeliveryAttempt{
			{
				AttemptNumber: 1,
				TimeStamp:     lastAttempt,
				StatusCode:    http.StatusInternalServerError,
				Error:         "unexpected status code 500",
			},
		},
		LastAttemptAt: &lastAttempt,
		NextRetryTime: &metav1.Time{Time: lastAttempt.Time.Add(time.Minute)},
	}
}

// TestReconcile_WebhookErrorKeepsDeliveryRetryable checks that a failure to record the attempt result
// does not lose the delivery: reconciliation must be restarted.
// Before the fix: the attempt reached the receiver (see the request counter), but the result was lost, and
// Reconcile returned ctrl.Result{} without RequeueAfter — there was no retry until a process restart.
func TestReconcile_WebhookErrorKeepsDeliveryRetryable(t *testing.T) {
	var requests int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	r := setupTestReconcilerWithInterceptors(t, failFirstStatusPatch(errors.New("api server is unavailable (test)")), action, ae)
	drainStartupEvents(r.startupEvents)

	result, err := r.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)

	assert.Equal(t, int32(1), atomic.LoadInt32(&requests), "the webhook must have been sent")

	updated := fetchExecution(t, r, ae)
	require.NotNil(t, updated.Status.Delivery)
	assert.Equal(t, actionv1.DeliveryStatePending, updated.Status.Delivery.State,
		"the attempt result is not saved — on disk the delivery stayed Pending")
	assert.Empty(t, updated.Status.Delivery.Attempts)

	assert.Greater(t, result.RequeueAfter, time.Duration(0),
		"after a reconciliation error the delivery must be retried (before the fix reconciliation was cut off)")
}

// TestReconcile_FinalizesStuckDelivery checks that a delivery that does not progress longer than the wait
// window is finalized as Failed with a reason.
// Before the fix: the delivery stayed Retrying forever, so the record was excluded from the TTL
// (isDeliveryUnfinalized) and "hung" without a reason, while a result write failure also cut reconciliation off.
func TestReconcile_FinalizesStuckDelivery(t *testing.T) {
	// The receiver replies with an error: the delivery attempt fails and must go to retry.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, stuckDeliveryStatus())

	r := setupTestReconcilerWithInterceptors(t, failFirstStatusPatch(errors.New("api server is unavailable (test)")), action, ae)
	drainStartupEvents(r.startupEvents)

	result, err := r.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)

	updated := fetchExecution(t, r, ae)
	require.NotNil(t, updated.Status.Delivery)

	assert.Equal(t, actionv1.DeliveryStateFailed, updated.Status.Delivery.State,
		"the stuck delivery must be finalized, otherwise the record is immortal and visible as \"eternal Pending\"")
	assert.Nil(t, updated.Status.Delivery.NextRetryTime)
	assert.Equal(t, ctrl.Result{}, result, "after finalization no repeated reconciliation is needed")

	lastAttempt := updated.Status.Delivery.Attempts[len(updated.Status.Delivery.Attempts)-1]
	assert.Contains(t, lastAttempt.Error, "did not progress",
		"the finalization reason must be visible in the attempt history")
}

// TestReconcile_FinalizesDeliveryWhenWebhookRemoved checks that removing the webhook from an Action does not
// leave an already started delivery in Pending/Retrying forever.
// Before the fix: isWebhookConfigured == false → handleWebhook silently returned (nil, nil) without an error,
// so the delivery was never finalized and the record was excluded from the TTL forever.
func TestReconcile_FinalizesDeliveryWhenWebhookRemoved(t *testing.T) {
	// An Action without a webhook — notifications are no longer needed (or the parameters were temporarily removed).
	action := testAction("test-action", "", 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, stuckDeliveryStatus())

	r, _, _ := setupTestReconciler(t, action, ae)
	drainStartupEvents(r.startupEvents)

	_, err := r.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)

	updated := fetchExecution(t, r, ae)
	require.NotNil(t, updated.Status.Delivery)

	assert.Equal(t, actionv1.DeliveryStateFailed, updated.Status.Delivery.State,
		"a delivery without a webhook must be closed with a reason, otherwise the record is immortal")

	lastAttempt := updated.Status.Delivery.Attempts[len(updated.Status.Delivery.Attempts)-1]
	assert.Contains(t, strings.ToLower(lastAttempt.Error), "webhook is not configured",
		"the reason must explain why the delivery is closed")
}

// TestReconcile_WaitsForScheduledRetry — a guard test: an attempt scheduled in the future must not
// be finalized "by window" (the window applies only to deliveries without an attempt plan).
func TestReconcile_WaitsForScheduledRetry(t *testing.T) {
	var requests int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)

	delivery := stuckDeliveryStatus()
	delivery.NextRetryTime = &metav1.Time{Time: time.Now().Add(10 * time.Minute)}

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, delivery)

	r, _, _ := setupTestReconciler(t, action, ae)
	drainStartupEvents(r.startupEvents)

	result, err := r.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)

	assert.Equal(t, int32(0), atomic.LoadInt32(&requests), "the webhook is not sent before the attempt moment")

	updated := fetchExecution(t, r, ae)
	require.NotNil(t, updated.Status.Delivery)
	assert.Equal(t, actionv1.DeliveryStateRetrying, updated.Status.Delivery.State,
		"a delivery with a scheduled attempt must not be finalized")

	assert.Greater(t, result.RequeueAfter, time.Duration(0))
	assert.LessOrEqual(t, result.RequeueAfter, 10*time.Minute)
}

// TestReconcile_WebhookErrorBeforeDeliveryInit checks the case when the API failure happened before the
// delivery record was created: processing must be repeated, not lost.
// Before the fix the silent case was the worst: the record had no Delivery status, so it did not block the
// TTL and was deleted by MaxAge together with the undelivered notification.
func TestReconcile_WebhookErrorBeforeDeliveryInit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, nil)

	r := setupTestReconcilerWithInterceptors(t, failFirstStatusPatch(errors.New("api server is unavailable (test)")), action, ae)
	drainStartupEvents(r.startupEvents)

	result, err := r.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)

	assert.Nil(t, fetchExecution(t, r, ae).Status.Delivery,
		"the delivery record is not created — nothing to finalize")

	assert.Greater(t, result.RequeueAfter, time.Duration(0),
		"the delivery is not initialized due to a failure — processing must be repeated (before the fix reconciliation was cut off)")
}

// TestDeliveryLastProgress checks the choice of the wait window start point: the last attempt time,
// and for legacy records — the time of the last record in the attempt history.
func TestDeliveryLastProgress(t *testing.T) {
	lastAttempt := metav1.NewTime(time.Now().Add(-time.Hour))
	lastRecorded := metav1.NewTime(time.Now().Add(-2 * time.Hour))

	tests := []struct {
		name     string
		delivery *actionv1.DeliveryStatus
		expected time.Time
		ok       bool
	}{
		{
			name:     "no attempts and no LastAttemptAt",
			delivery: &actionv1.DeliveryStatus{State: actionv1.DeliveryStatePending},
			ok:       false,
		},
		{
			name: "LastAttemptAt is taken",
			delivery: &actionv1.DeliveryStatus{
				State:         actionv1.DeliveryStateRetrying,
				LastAttemptAt: &lastAttempt,
				Attempts:      []actionv1.DeliveryAttempt{{AttemptNumber: 1, TimeStamp: lastRecorded}},
			},
			expected: lastAttempt.Time,
			ok:       true,
		},
		{
			name: "without LastAttemptAt the time of the last history record is taken",
			delivery: &actionv1.DeliveryStatus{
				State:    actionv1.DeliveryStateRetrying,
				Attempts: []actionv1.DeliveryAttempt{{AttemptNumber: 1, TimeStamp: lastRecorded}},
			},
			expected: lastRecorded.Time,
			ok:       true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := deliveryLastProgress(tc.delivery)

			assert.Equal(t, tc.ok, ok)
			assert.WithinDuration(t, tc.expected, got, time.Second)
		})
	}
}

// TestReconcile_DoesNotFinalizeWithinWindow — a guard test: before the wait window expires the delivery is not
// finalized, only rechecked.
func TestReconcile_DoesNotFinalizeWithinWindow(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)

	// Progress was 29 minutes ago — the window (30m) has not expired yet.
	recent := metav1.NewTime(time.Now().Add(-29 * time.Minute))
	delivery := &actionv1.DeliveryStatus{
		State:         actionv1.DeliveryStateRetrying,
		Attempts:      []actionv1.DeliveryAttempt{{AttemptNumber: 1, TimeStamp: recent, StatusCode: http.StatusInternalServerError}},
		LastAttemptAt: &recent,
		NextRetryTime: &metav1.Time{Time: recent.Add(time.Minute)},
	}

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, delivery)

	r := setupTestReconcilerWithInterceptors(t, failFirstStatusPatch(errors.New("api server is unavailable (test)")), action, ae)
	drainStartupEvents(r.startupEvents)

	result, err := r.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)

	updated := fetchExecution(t, r, ae)
	require.NotNil(t, updated.Status.Delivery)
	assert.Equal(t, actionv1.DeliveryStateRetrying, updated.Status.Delivery.State,
		"within the window the delivery must not be finalized")
	assert.Len(t, updated.Status.Delivery.Attempts, 1, "the failed attempt record was not applied")
	assert.Equal(t, deliveryRequeueInterval, result.RequeueAfter)
}

// TestRetryOrFinalizeStuckDelivery_FinalizedDeliveryJustRequeues checks the "nothing to finalize" branch:
// for an already finished delivery the error handler changes nothing and only schedules a retry.
func TestRetryOrFinalizeStuckDelivery_FinalizedDeliveryJustRequeues(t *testing.T) {
	action := testAction("test-action", "http://127.0.0.1:1", 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:         actionv1.DeliveryStateFailed,
		Attempts:      []actionv1.DeliveryAttempt{{AttemptNumber: 1, TimeStamp: metav1.Now(), Error: "gave up"}},
		LastAttemptAt: &metav1.Time{Time: time.Now().Add(-deliveryStuckAge)},
	})

	r, _, _ := setupTestReconciler(t, action, ae)

	result, err := r.retryOrFinalizeStuckDelivery(context.Background(), ae, errors.New("transient failure"))
	require.NoError(t, err)

	updated := fetchExecution(t, r, ae)
	require.NotNil(t, updated.Status.Delivery)
	assert.Equal(t, actionv1.DeliveryStateFailed, updated.Status.Delivery.State, "a finished delivery is not rewritten")
	assert.Len(t, updated.Status.Delivery.Attempts, 1, "nothing is added")
	assert.Equal(t, deliveryRequeueInterval, result.RequeueAfter)
}
