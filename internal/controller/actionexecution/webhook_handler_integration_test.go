package actionexecution

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// TestHandleWebhook_NoWebhookConfigured checks skipping processing when the webhook is not configured.
// Checked:
// - if the Action has no webhook configuration, Delivery is not initialized
// - nil result and nil error are returned
// - the Delivery status remains nil
func TestHandleWebhook_NoWebhookConfigured(t *testing.T) {
	action := testAction("test-action", "", 0, 30) // An Action without a webhook
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, nil)
	reconciler, _, _ := setupTestReconciler(t, action, ae)

	result, err := reconciler.handleWebhook(context.Background(), ae)

	assert.NoError(t, err)
	assert.Nil(t, result)

	// Check that Delivery was not initialized
	updatedAE := &actionv1.ActionExecution{}
	err = reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: ae.Namespace,
	}, updatedAE)
	require.NoError(t, err)
	assert.Nil(t, updatedAE.Status.Delivery, "Delivery must not be initialized without a webhook configuration")
}

// TestHandleWebhook_ParentActionNotFound checks that a deleted Action is a normal
// state for the AE history, not a reconcile error. The delivery is not initialized,
// no ERROR is logged (handleWebhook returns nil, nil).
func TestHandleWebhook_ParentActionNotFound(t *testing.T) {
	ae := testActionExecution("test-execution", "deleted-action", actionv1.ExecutionSucceeded, nil)
	reconciler, _, _ := setupTestReconciler(t, ae)

	result, err := reconciler.handleWebhook(context.Background(), ae)

	require.NoError(t, err)
	assert.Nil(t, result)

	updatedAE := &actionv1.ActionExecution{}
	require.NoError(t, reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: ae.Namespace,
	}, updatedAE))
	assert.Nil(t, updatedAE.Status.Delivery, "the delivery must not be initialized without a parent")
}

// TestHandleWebhook_ParentActionNotFoundPendingDelivery checks that deleting an Action
// does not leave a started delivery in Pending/Retrying forever: it is finalized as Failed,
// so the AE can expire by retention.
func TestHandleWebhook_ParentActionNotFoundPendingDelivery(t *testing.T) {
	ae := testActionExecution("test-execution", "deleted-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})
	reconciler, _, _ := setupTestReconciler(t, ae)

	result, err := reconciler.handleWebhook(context.Background(), ae)

	require.NoError(t, err)
	assert.Nil(t, result)

	updatedAE := &actionv1.ActionExecution{}
	require.NoError(t, reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: ae.Namespace,
	}, updatedAE))
	require.NotNil(t, updatedAE.Status.Delivery)
	assert.Equal(t, actionv1.DeliveryStateFailed, updatedAE.Status.Delivery.State)
}

// TestHandleWebhook_InitDelivery checks delivery status initialization.
// Checked:
// - on the first call a DeliveryStatus with the Pending state is created
// - the attempt list is empty
// - an event is emitted to the startupEvents channel
func TestHandleWebhook_InitDelivery(t *testing.T) {
	action := testAction("test-action", "https://example.com/webhook", 0, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, nil)
	reconciler, _, _ := setupTestReconciler(t, action, ae)

	result, err := reconciler.handleWebhook(context.Background(), ae)

	assert.NoError(t, err)
	assert.Nil(t, result)

	// Check that Delivery is initialized
	updatedAE := &actionv1.ActionExecution{}
	err = reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: ae.Namespace,
	}, updatedAE)
	require.NoError(t, err)
	require.NotNil(t, updatedAE.Status.Delivery, "Delivery must be initialized")
	assert.Equal(t, actionv1.DeliveryStatePending, updatedAE.Status.Delivery.State)
	assert.Empty(t, updatedAE.Status.Delivery.Attempts, "the attempt list must be empty")

	// Check that the event is sent to startupEvents for immediate processing
	select {
	case evt := <-reconciler.startupEvents:
		assert.Equal(t, ae.Name, evt.Object.GetName())

	case <-time.After(1 * time.Second):
		t.Fatal("an event in the startupEvents channel was expected")
	}
}

// TestHandleWebhook_SuccessfulDelivery checks the full cycle of successful webhook delivery.
// Checked:
// - the webhook is sent to the test server
// - the delivery status changes to Delivered
// - one successful attempt with code 200 is recorded
// - NextRetryTime is absent (delivery is finished)
func TestHandleWebhook_SuccessfulDelivery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})
	reconciler, _, _ := setupTestReconciler(t, action, ae)

	result, err := reconciler.handleWebhook(context.Background(), ae)

	assert.NoError(t, err)
	assert.Nil(t, result)

	// Check the final delivery status
	updatedAE := &actionv1.ActionExecution{}
	err = reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: ae.Namespace,
	}, updatedAE)
	require.NoError(t, err)

	assert.Equal(t, actionv1.DeliveryStateDelivered, updatedAE.Status.Delivery.State, "the status must be Delivered after a successful send")
	assert.Len(t, updatedAE.Status.Delivery.Attempts, 1, "there must be exactly 1 attempt")
	assert.Equal(t, int32(200), updatedAE.Status.Delivery.Attempts[0].StatusCode)
	assert.Empty(t, updatedAE.Status.Delivery.Attempts[0].Error, "a successful attempt must not contain an error")
	assert.Nil(t, updatedAE.Status.Delivery.NextRetryTime, "NextRetryTime must be nil after successful delivery")
}

// TestHandleWebhook_DeliveredStateNoAction checks that with the Delivered state no processing happens.
// Checked:
// - if the delivery is already finished successfully, repeated processing is not performed
// - the status and the number of attempts do not change
func TestHandleWebhook_DeliveredStateNoAction(t *testing.T) {
	action := testAction("test-action", "https://example.com/webhook", 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State: actionv1.DeliveryStateDelivered,
		Attempts: []actionv1.DeliveryAttempt{
			{
				AttemptNumber: 1,
				StatusCode:    200,
				TimeStamp:     metav1.Now(),
				Duration:      actionv1.Duration{Duration: 100 * time.Millisecond},
			},
		},
	})

	reconciler, _, _ := setupTestReconciler(t, action, ae)

	result, err := reconciler.handleWebhook(context.Background(), ae)
	assert.NoError(t, err)
	assert.Nil(t, result)

	// Check that the status has not changed
	updatedAE := &actionv1.ActionExecution{}
	err = reconciler.Get(context.Background(), types.NamespacedName{
		Name:      ae.Name,
		Namespace: ae.Namespace,
	}, updatedAE)
	require.NoError(t, err)
	assert.Equal(t, actionv1.DeliveryStateDelivered, updatedAE.Status.Delivery.State, "the status must not change from Delivered")
	assert.Len(t, updatedAE.Status.Delivery.Attempts, 1, "the number of attempts must not change")
}
