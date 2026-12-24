package actionexecution

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// TestCalculateNextRetry checks the next attempt time calculation for the webhook retry mechanism.
//
// Scenarios:
//   - First attempt: returns initialBackoff (default: 1s)
//   - Second attempt: initialBackoff * multiplier (default: 2s)
//   - Custom policy: multiplier=3.0 check (15s for attemptCount=2)
//   - Missing multiplier: default 2.0 is used
//   - maxBackoff cap: the delay does not exceed 30s even with many attempts
//
// Formula: backoff = min(initialBackoff * (multiplier ^ (attemptCount-1)), maxBackoff)
func TestCalculateNextRetry(t *testing.T) {
	tests := []struct {
		name         string
		attemptCount int
		policy       *actionv1.WebhookRetryPolicy
		expectedMin  time.Duration
		expectedMax  time.Duration
	}{
		{
			name:         "first retry with default policy",
			attemptCount: 1,
			policy:       nil,
			expectedMin:  1 * time.Second,
			expectedMax:  1*time.Second + 100*time.Millisecond,
		},
		{
			name:         "second retry with default policy",
			attemptCount: 2,
			policy:       nil,
			expectedMin:  2 * time.Second,
			expectedMax:  2*time.Second + 100*time.Millisecond,
		},
		{
			name:         "custom policy with multiplier",
			attemptCount: 2,
			policy: &actionv1.WebhookRetryPolicy{
				InitialBackoff:    actionv1.Duration{Duration: 5 * time.Second},
				MaxBackoff:        actionv1.Duration{Duration: 1 * time.Minute},
				BackoffMultiplier: "3.0",
			},
			expectedMin: 15 * time.Second,
			expectedMax: 15*time.Second + 100*time.Millisecond,
		},
		{
			name:         "custom policy with default multiplier",
			attemptCount: 3,
			policy: &actionv1.WebhookRetryPolicy{
				InitialBackoff:    actionv1.Duration{Duration: 2 * time.Second},
				MaxBackoff:        actionv1.Duration{Duration: 30 * time.Second},
				BackoffMultiplier: "",
			},
			expectedMin: 8 * time.Second,
			expectedMax: 8*time.Second + 100*time.Millisecond,
		},
		{
			name:         "short initial backoff is not rounded to zero",
			attemptCount: 3,
			policy: &actionv1.WebhookRetryPolicy{
				InitialBackoff:    actionv1.Duration{Duration: 100 * time.Millisecond},
				MaxBackoff:        actionv1.Duration{Duration: 30 * time.Second},
				BackoffMultiplier: "2.0",
			},
			// 100ms * 2^2 = 400ms. The previous implementation rounded to whole seconds
			// (round(0.4) = 0) and scheduled the attempt "now" — hence a zero,
			// or due to two clock readings even a negative delay
			expectedMin: 400 * time.Millisecond,
			expectedMax: 400*time.Millisecond + 100*time.Millisecond,
		},
		{
			name:         "capped by max backoff",
			attemptCount: 5,
			policy: &actionv1.WebhookRetryPolicy{
				InitialBackoff:    actionv1.Duration{Duration: 10 * time.Second},
				MaxBackoff:        actionv1.Duration{Duration: 30 * time.Second},
				BackoffMultiplier: "2.0",
			},
			expectedMin: 30 * time.Second,
			expectedMax: 30*time.Second + 5*time.Second,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &Reconciler{}
			startTime := time.Now()
			retryTime := r.calculateNextRetry(tt.attemptCount, tt.policy)
			elapsed := retryTime.Sub(startTime)

			assert.GreaterOrEqual(t, elapsed, tt.expectedMin)
			assert.LessOrEqual(t, elapsed, tt.expectedMax)
		})
	}
}

// TestHandleWebhook_FailedDeliveryWithRetry checks handling of a failed attempt with retry.
// Checked:
// - on a server error the delivery moves to the Retrying state
// - NextRetryTime is set
// - a retry is scheduled: result is returned, and NextRetryTime points to the future
func TestHandleWebhook_FailedDeliveryWithRetry(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})
	reconciler, _, _ := setupTestReconciler(t, action, ae)

	before := time.Now()
	result, err := reconciler.handleWebhook(context.Background(), ae)

	assert.NoError(t, err)
	require.NotNil(t, result)

	// RequeueAfter is positive by construction: the next attempt moment is always in the future,
	// while "the moment has already come" is handled as "make the attempt now", not as
	// a negative delay (controller-runtime ignores it and "forgets" the object)
	assert.Greater(t, result.RequeueAfter, time.Duration(0), "RequeueAfter must schedule a retry")
	assert.LessOrEqual(t, result.RequeueAfter, time.Second, "RequeueAfter must match initialBackoff")

	// Check the status after the failed attempt
	updatedAE := &actionv1.ActionExecution{}
	err = reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: ae.Namespace,
	}, updatedAE)
	require.NoError(t, err)

	assert.Equal(t, actionv1.DeliveryStateRetrying, updatedAE.Status.Delivery.State, "the status must be Retrying after a failed send")
	assert.Len(t, updatedAE.Status.Delivery.Attempts, 1)
	assert.NotEmpty(t, updatedAE.Status.Delivery.Attempts[0].Error, "the error must be recorded")
	require.NotNil(t, updatedAE.Status.Delivery.NextRetryTime, "NextRetryTime must be set for the retry")
	assert.True(t, updatedAE.Status.Delivery.NextRetryTime.After(before), "NextRetryTime must be in the future")
}

// TestHandleWebhook_ExceedMaxAttempts checks exceeding the maximum number of attempts.
// Checked:
// - when the number of existing attempts >= maxAttempts, the delivery is marked Failed
// - a record about exceeding the attempt limit is added
// - NextRetryTime is reset to nil
func TestHandleWebhook_ExceedMaxAttempts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 2, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State: actionv1.DeliveryStateRetrying,
		Attempts: []actionv1.DeliveryAttempt{
			{
				AttemptNumber: 1,
				StatusCode:    500,
				Error:         "first error",
				TimeStamp:     metav1.Now(),
				Duration:      actionv1.Duration{Duration: 100 * time.Millisecond},
			},
			{
				AttemptNumber: 2,
				StatusCode:    500,
				Error:         "second error",
				TimeStamp:     metav1.Now(),
				Duration:      actionv1.Duration{Duration: 100 * time.Millisecond},
			},
		},
	})

	reconciler, _, _ := setupTestReconciler(t, action, ae)

	result, err := reconciler.handleWebhook(context.Background(), ae)
	assert.NoError(t, err)
	assert.Nil(t, result)

	// Check that the delivery is marked Failed
	updatedAE := &actionv1.ActionExecution{}
	err = reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: ae.Namespace,
	}, updatedAE)
	require.NoError(t, err)

	assert.Equal(t, actionv1.DeliveryStateFailed, updatedAE.Status.Delivery.State, "the status must be Failed when the attempt limit is exceeded")
	assert.Nil(t, updatedAE.Status.Delivery.NextRetryTime, "NextRetryTime must be nil after the final failure")

	// Check that the final record about exceeding attempts is added
	lastAttempt := updatedAE.Status.Delivery.Attempts[len(updatedAE.Status.Delivery.Attempts)-1]
	assert.Contains(t, lastAttempt.Error, "exceeded maximum attempts", "the last attempt must contain the limit exceeded message")
}

// TestHandleWebhook_OverdueRetryTimeAttemptsImmediately checks the behavior the flake grew
// from: if the attempt moment has already come (NextRetryTime in the past), reconcile
// makes the attempt immediately. No negative RequeueAfter arises in this case at all —
// previously it could appear and meant "do not reschedule" to controller-runtime.
//
// Route: AE in Retrying with NextRetryTime in the past -> handleWebhook -> attempt made, delivered
func TestHandleWebhook_OverdueRetryTimeAttemptsImmediately(t *testing.T) {
	var requests atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)
	overdue := metav1.Time{Time: time.Now().Add(-time.Minute)}
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:         actionv1.DeliveryStateRetrying,
		NextRetryTime: &overdue,
		Attempts: []actionv1.DeliveryAttempt{
			{
				AttemptNumber: 1,
				StatusCode:    500,
				Error:         "previous error",
				TimeStamp:     metav1.Now(),
				Duration:      actionv1.Duration{Duration: 100 * time.Millisecond},
			},
		},
	})

	reconciler, _, _ := setupTestReconciler(t, action, ae)

	result, err := reconciler.handleWebhook(context.Background(), ae)
	require.NoError(t, err)

	assert.EqualValues(t, 1, requests.Load(), "an overdue attempt must run in the same reconcile")
	assert.Nil(t, result, "after successful delivery no rescheduling is needed")

	updatedAE := &actionv1.ActionExecution{}
	require.NoError(t, reconciler.Get(context.Background(), types.NamespacedName{Name: ae.Name, Namespace: ae.Namespace}, updatedAE))
	assert.Equal(t, actionv1.DeliveryStateDelivered, updatedAE.Status.Delivery.State)
}

// TestHandleWebhook_RespectRetryTime checks respecting the retry time.
// Checked:
// - if the next attempt time has not come yet, the webhook is not sent
// - RequeueAfter equal to the remaining time is returned
func TestHandleWebhook_RespectRetryTime(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)
	futureRetryTime := metav1.Time{Time: time.Now().Add(1 * time.Hour)} // Retry in an hour
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:         actionv1.DeliveryStateRetrying,
		NextRetryTime: &futureRetryTime,
		Attempts: []actionv1.DeliveryAttempt{
			{
				AttemptNumber: 1,
				StatusCode:    500,
				Error:         "previous error",
				TimeStamp:     metav1.Now(),
				Duration:      actionv1.Duration{Duration: 100 * time.Millisecond},
			},
		},
	})

	reconciler, _, _ := setupTestReconciler(t, action, ae)

	result, err := reconciler.handleWebhook(context.Background(), ae)
	assert.NoError(t, err)
	require.NotNil(t, result)
	assert.Greater(t, result.RequeueAfter, time.Duration(0), "RequeueAfter must be > 0 to wait for the next attempt")
	assert.Less(t, result.RequeueAfter, 1*time.Hour+time.Second, "RequeueAfter must be approximately the remaining time until the retry")
}

// TestHandleWebhook_MarkDeliveryFailed_MaxAttemptsExceeded checks marking the delivery failed
// when the number of existing attempts already exceeds maxAttempts.
// Checked:
// - with 3 existing attempts and maxAttempts=2 the delivery is marked Failed right away
// - a record about exceeding the limit is added
// - NextRetryTime is set to nil
func TestHandleWebhook_MarkDeliveryFailed_MaxAttemptsExceeded(t *testing.T) {
	action := testAction("test-action", "https://example.com/webhook", 2, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State: actionv1.DeliveryStateRetrying,
		// Already 3 attempts with maxAttempts = 2
		Attempts: []actionv1.DeliveryAttempt{
			{
				AttemptNumber: 1,
				StatusCode:    500,
				Error:         "error 1",
				TimeStamp:     metav1.Now(),
				Duration:      actionv1.Duration{Duration: 100 * time.Millisecond},
			},
			{
				AttemptNumber: 2,
				StatusCode:    500,
				Error:         "error 2",
				TimeStamp:     metav1.Now(),
				Duration:      actionv1.Duration{Duration: 100 * time.Millisecond},
			},
			{
				AttemptNumber: 3,
				StatusCode:    500,
				Error:         "error 3",
				TimeStamp:     metav1.Now(),
				Duration:      actionv1.Duration{Duration: 100 * time.Millisecond},
			},
		},
	})

	reconciler, _, _ := setupTestReconciler(t, action, ae)

	result, err := reconciler.handleWebhook(context.Background(), ae)
	assert.NoError(t, err)
	assert.Nil(t, result)

	updatedAE := &actionv1.ActionExecution{}
	err = reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: ae.Namespace,
	}, updatedAE)
	require.NoError(t, err)
	assert.Equal(t, actionv1.DeliveryStateFailed, updatedAE.Status.Delivery.State, "the status must be Failed")
	assert.Nil(t, updatedAE.Status.Delivery.NextRetryTime, "NextRetryTime must be nil")

	lastAttempt := updatedAE.Status.Delivery.Attempts[len(updatedAE.Status.Delivery.Attempts)-1]
	assert.Contains(t, lastAttempt.Error, "exceeded maximum attempts", "the last attempt must contain the limit exceeded reason")
}

// TestRetryResult_AlwaysPositive checks the Retrying state invariant: a retry
// is always scheduled. A flake showed how it breaks: the next attempt mark
// is stored in metav1.Time with second precision, and with a clock phase near 0.999
// "now + 1 s" after passing through the API client ended up in the past — the former
// check `delay > 0` returned false and yielded nil, i.e. the object fell out of
// the queue and the retry was postponed until the next event on the record.
//
// Route: retryResult(mark in the past | nil | in the future) -> RequeueAfter > 0
func TestRetryResult_AlwaysPositive(t *testing.T) {
	now := time.Now()

	tests := []struct {
		name string
		next *metav1.Time
	}{
		{name: "future", next: &metav1.Time{Time: now.Add(time.Second)}},
		{name: "past", next: &metav1.Time{Time: now.Add(-time.Second)}},
		{name: "exactly now", next: &metav1.Time{Time: now}},
		{name: "nil", next: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := retryResult(tt.next)

			require.NotNil(t, result, "Retrying must return a result: nil loses the retry")
			assert.Greater(t, result.RequeueAfter, time.Duration(0), "RequeueAfter must be positive")
		})
	}
}
