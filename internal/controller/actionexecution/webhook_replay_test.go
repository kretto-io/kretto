package actionexecution

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// TestReconcile_ReplayResumesDelivery checks that after a manual replay (marker in the history, state = Pending)
// the delivery goes out again, and the attempt budget is counted from the start of the new round: otherwise a replay
// after exhausting maxAttempts would be closed as Failed immediately without sending anything.
func TestReconcile_ReplayResumesDelivery(t *testing.T) {
	var requests int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)

	failedAt := metav1.NewTime(time.Now().Add(-time.Hour))
	replayedAt := metav1.NewTime(time.Now().Add(-time.Minute))

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State: actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{
			{AttemptNumber: 1, TimeStamp: failedAt, StatusCode: http.StatusServiceUnavailable, Error: "unexpected status code 503"},
			{AttemptNumber: 2, TimeStamp: failedAt, StatusCode: http.StatusServiceUnavailable, Error: "unexpected status code 503"},
			{AttemptNumber: 3, TimeStamp: failedAt, StatusCode: http.StatusServiceUnavailable, Error: "unexpected status code 503"},
			{AttemptNumber: 4, TimeStamp: replayedAt, Replay: true, Error: "manual replay after failed delivery"},
		},
		LastAttemptAt: &failedAt,
	})

	r, _, _ := setupTestReconciler(t, action, ae)
	drainStartupEvents(r.startupEvents)

	_, err := r.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)

	updated := fetchExecution(t, r, ae)
	require.NotNil(t, updated.Status.Delivery)
	assert.Equal(t, actionv1.DeliveryStateDelivered, updated.Status.Delivery.State,
		"after a replay the delivery must go out again, not be closed by the previous round limit")
	assert.Equal(t, int32(1), atomic.LoadInt32(&requests))

	require.Len(t, updated.Status.Delivery.Attempts, 5, "the history is kept: 3 failures + replay marker + new attempt")
	assert.False(t, updated.Status.Delivery.Attempts[4].Replay)
}

// TestReconcile_ReplayResetsStuckWindow checks that the progress wait window after a replay is counted
// from the replay marker, not from the old failure: otherwise the first reconciliation error would close the delivery Failed.
func TestReconcile_ReplayResetsStuckWindow(t *testing.T) {
	action := testAction("test-action", "http://127.0.0.1:1", 3, 30)

	oldFailure := metav1.NewTime(time.Now().Add(-deliveryStuckAge))
	replayedAt := metav1.NewTime(time.Now().Add(-time.Minute))

	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State: actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{
			{AttemptNumber: 1, TimeStamp: oldFailure, StatusCode: http.StatusServiceUnavailable, Error: "unexpected status code 503"},
			{AttemptNumber: 2, TimeStamp: replayedAt, Replay: true, Error: "manual replay after failed delivery"},
		},
		LastAttemptAt: &oldFailure,
	})

	r := setupTestReconcilerWithInterceptors(t, failFirstStatusPatch(errors.New("api server is unavailable (test)")), action, ae)
	drainStartupEvents(r.startupEvents)

	result, err := r.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)

	updated := fetchExecution(t, r, ae)
	require.NotNil(t, updated.Status.Delivery)
	assert.Equal(t, actionv1.DeliveryStatePending, updated.Status.Delivery.State,
		"within the window after a replay the delivery must not be finalized")
	assert.Greater(t, result.RequeueAfter, time.Duration(0))
}

// TestDeliveryAttemptsInRound checks counting attempts of the current round: after the replay marker the budget starts over.
func TestDeliveryAttemptsInRound(t *testing.T) {
	tests := []struct {
		name     string
		attempts []actionv1.DeliveryAttempt
		expected int32
	}{
		{"no attempts", nil, 0},
		{"without replay all attempts count", []actionv1.DeliveryAttempt{{}, {}, {}}, 3},
		{"after marker the round restarts", []actionv1.DeliveryAttempt{{}, {}, {Replay: true}}, 0},
		{"attempts after marker", []actionv1.DeliveryAttempt{{}, {Replay: true}, {}, {}}, 2},
		{"last marker wins", []actionv1.DeliveryAttempt{{}, {Replay: true}, {}, {Replay: true}, {}}, 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, deliveryAttemptsInRound(tc.attempts))
		})
	}
}
