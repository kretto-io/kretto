package actionexecution

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// fetchExecution reads the ActionExecution from the reconciler's fake client.
func fetchExecution(t *testing.T, reconciler *Reconciler, ae *actionv1.ActionExecution) *actionv1.ActionExecution {
	t.Helper()

	exec := &actionv1.ActionExecution{}
	require.NoError(t, reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: ae.Namespace,
	}, exec))

	return exec
}

// TestSendWebhook_CompletionTimeFromOutcome checks that the completion time is taken from
// the recorded result (not from "now") and is therefore the same in all attempts;
// the outcome reason is sent in the body too.
func TestSendWebhook_CompletionTimeFromOutcome(t *testing.T) {
	var (
		mu       sync.Mutex
		payloads []map[string]interface{}
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)

		var payload map[string]interface{}
		require.NoError(t, json.Unmarshal(body, &payload))

		mu.Lock()
		payloads = append(payloads, payload)
		mu.Unlock()

		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})
	ae.Status.Outcome.Reason = "deadline exceeded"

	r, _, _ := setupTestReconciler(t)

	require.Empty(t, r.sendWebhook(context.Background(), ae, action).Error)
	require.Empty(t, r.sendWebhook(context.Background(), ae, action).Error)

	mu.Lock()
	defer mu.Unlock()

	require.Len(t, payloads, 2)
	assert.Equal(t, payloads[0]["completionTime"], payloads[1]["completionTime"],
		"the completion time must not change between attempts")
	assert.Equal(t, "deadline exceeded", payloads[0]["reason"])

	completionTime, ok := payloads[0]["completionTime"].(string)
	require.True(t, ok, "completionTime must be present when the completion time is known")

	parsed, err := time.Parse(time.RFC3339, completionTime)
	require.NoError(t, err)
	assert.True(t, ae.Status.Outcome.FinishedAt.Time.UTC().Truncate(time.Second).Equal(parsed.UTC()),
		"completionTime must equal outcome.finishedAt")
}

// TestSendWebhook_NoCompletionTimeWithoutFinishedAt checks that with an unknown
// completion time the field is simply not sent (and not replaced by the attempt time).
func TestSendWebhook_NoCompletionTimeWithoutFinishedAt(t *testing.T) {
	var (
		mu      sync.Mutex
		payload map[string]interface{}
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)

		var received map[string]interface{}
		require.NoError(t, json.Unmarshal(body, &received))

		mu.Lock()
		payload = received
		mu.Unlock()

		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})
	// The completion time is unknown (e.g. the Job had no completionTime)
	ae.Status.Outcome.FinishedAt = nil

	r, _, _ := setupTestReconciler(t)
	attempt := r.sendWebhook(context.Background(), ae, action)

	require.Empty(t, attempt.Error)

	mu.Lock()
	defer mu.Unlock()

	_, hasCompletionTime := payload["completionTime"]
	assert.False(t, hasCompletionTime, "the completion time field is not sent when it is unknown")
	assert.Equal(t, "Succeeded", payload["status"])
	assert.Equal(t, int32(200), attempt.StatusCode)
}

// TestHandleWebhook_NoDeliveryWithoutOutcome checks that before the result is recorded
// the delivery is not initialized at all (including with the InProgress outcome).
func TestHandleWebhook_NoDeliveryWithoutOutcome(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionInProgress, nil)

	reconciler, _, _ := setupTestReconciler(t, action, ae)

	result, err := reconciler.handleWebhook(context.Background(), ae)
	require.NoError(t, err)
	assert.Nil(t, result)

	updated := fetchExecution(t, reconciler, ae)
	assert.Nil(t, updated.Status.Delivery, "without a recorded result the delivery is not created")
}

// TestHandleWebhook_FinalizesStaleDeliveryWithoutOutcome checks that a delivery
// initialized before the result appeared (a record created before the result passport existed) is finalized:
// otherwise the record stays unfinalized forever and blocks TTL cleanup.
func TestHandleWebhook_FinalizesStaleDeliveryWithoutOutcome(t *testing.T) {
	action := testAction("test-action", "", 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionInProgress, &actionv1.DeliveryStatus{
		State:         actionv1.DeliveryStatePending,
		Attempts:      []actionv1.DeliveryAttempt{{AttemptNumber: 1, TimeStamp: metav1.Now()}},
		NextRetryTime: &metav1.Time{Time: time.Now().Add(time.Minute)},
	})

	reconciler, _, _ := setupTestReconciler(t, action, ae)

	_, err := reconciler.handleWebhook(context.Background(), ae)
	require.NoError(t, err)

	updated := fetchExecution(t, reconciler, ae)
	require.NotNil(t, updated.Status.Delivery)
	assert.Equal(t, actionv1.DeliveryStateFailed, updated.Status.Delivery.State)
	assert.Nil(t, updated.Status.Delivery.NextRetryTime)
}

// TestReconcile_DeliversOnlyAfterOutcomeFixed checks the "in progress → result" scenario:
// before the result is recorded there are no notifications, after — exactly one,
// and it carries the final status.
func TestReconcile_DeliversOnlyAfterOutcomeFixed(t *testing.T) {
	var (
		mu       sync.Mutex
		statuses []string
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)

		var payload map[string]interface{}
		require.NoError(t, json.Unmarshal(body, &payload))

		mu.Lock()
		statuses = append(statuses, fmt.Sprint(payload["status"]))
		mu.Unlock()

		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionInProgress, nil)

	// The Job is still active: state recovery from the Job changes nothing
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: ae.Spec.JobName},
		Status: batchv1.JobStatus{
			StartTime: &metav1.Time{Time: time.Now().Add(-time.Minute)},
			Active:    1,
			Ready:     ptr.To(int32(1)),
		},
	}

	reconciler, _, _ := setupTestReconciler(t, action, ae, job)

	// 1) the result is not recorded — no delivery
	_, err := reconciler.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)
	assert.Nil(t, fetchExecution(t, reconciler, ae).Status.Delivery, "before the result is recorded the delivery is not created")

	// 2) the execution succeeded — record the result (as mergeStatus does)
	exec := fetchExecution(t, reconciler, ae)
	patch := client.MergeFrom(exec.DeepCopy())

	exec.Status.State = actionv1.ExecutionSucceeded
	exec.Status.Outcome = &actionv1.ExecutionOutcome{
		FinishedAt: &metav1.Time{Time: time.Now().Truncate(time.Second)},
		Duration:   &actionv1.Duration{Duration: 42 * time.Second},
	}

	require.NoError(t, reconciler.Status().Patch(context.Background(), exec, patch))

	// 3) reconcile initializes the delivery, the next one sends it
	_, err = reconciler.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)

	_, err = reconciler.Reconcile(context.Background(), reconcileRequest(ae))
	require.NoError(t, err)

	drainStartupEvents(reconciler.startupEvents)

	updated := fetchExecution(t, reconciler, ae)
	require.NotNil(t, updated.Status.Delivery)
	assert.Len(t, updated.Status.Delivery.Attempts, 1)

	mu.Lock()
	defer mu.Unlock()

	assert.Equal(t, []string{"Succeeded"}, statuses, "the notification is sent exactly once and only with the final result")
}
