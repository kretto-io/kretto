package actionexecution

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

func testAction(name, webhookURL string, maxAttempts, timeoutSeconds int32) *actionv1.Action {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Completion: actionv1.CompletionConfig{},
			},
		},
	}

	if webhookURL != "" {
		action.Spec.Params.Completion.Webhook = &actionv1.WebhookConfig{
			URL:             webhookURL,
			Method:          http.MethodPost,
			SuccessStatuses: []int32{200},
			TimeoutSeconds:  timeoutSeconds,
		}

		if maxAttempts > 0 {
			action.Spec.Params.Completion.Webhook.RetryPolicy = &actionv1.WebhookRetryPolicy{
				MaxAttempts:       maxAttempts,
				InitialBackoff:    actionv1.Duration{Duration: 1 * time.Second},
				MaxBackoff:        actionv1.Duration{Duration: 1 * time.Second},
				BackoffMultiplier: "2.0",
			}
		}
	}

	return action
}

func testActionExecution(name, actionName string, state actionv1.ExecutionState, delivery *actionv1.DeliveryStatus) *actionv1.ActionExecution {
	status := actionv1.ActionExecutionStatus{
		State:         state,
		LastStartTime: &metav1.Time{Time: time.Now().Add(-1 * time.Minute)},
		Delivery:      delivery,
	}

	// The result passport is filled only for a result state (`isResultState`):
	// `InProgress` and `Unknown` have no result.
	if isResultState(state) {
		status.Outcome = &actionv1.ExecutionOutcome{
			FinishedAt: &metav1.Time{Time: time.Now().Add(-30 * time.Second).Truncate(time.Second)},
			Duration:   &actionv1.Duration{Duration: 60 * time.Second},
		}
	}

	ae := &actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
		Spec: actionv1.ActionExecutionSpec{
			ID: "test-id-123",
			ParentRef: corev1.LocalObjectReference{
				Name: actionName,
			},
			JobName:   name + "-job",
			StartTime: &metav1.Time{Time: time.Now().Add(-1 * time.Minute)},
		},
		Status: status,
	}

	return ae
}

// TestSendWebhook_Success checks successful webhook delivery.
func TestSendWebhook_Success(t *testing.T) {
	var receivedPayload map[string]interface{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Check the headers
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.Equal(t, "kretto.io", r.Header.Get("User-Agent"))

		// Read and validate the payload
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		err = json.Unmarshal(body, &receivedPayload)
		require.NoError(t, err)

		// Check the payload id
		assert.Equal(t, "test-id-123", receivedPayload["id"])

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	r, _, _ := setupTestReconciler(t)

	attempt := r.sendWebhook(context.Background(), ae, action)

	assert.Empty(t, attempt.Error, "Should not have error")
	assert.Equal(t, int32(200), attempt.StatusCode)
	assert.Equal(t, int32(1), attempt.AttemptNumber)
	assert.Greater(t, attempt.Duration.Duration, time.Duration(0))
	assert.False(t, attempt.TimeStamp.IsZero())

	// Check the payload contents
	assert.Equal(t, "test-action", receivedPayload["actionName"])
	assert.Equal(t, "test-execution", receivedPayload["executionName"])
	assert.Equal(t, "Succeeded", receivedPayload["status"])
	assert.NotNil(t, receivedPayload["startTime"])
	assert.NotNil(t, receivedPayload["completionTime"])
	assert.Contains(t, receivedPayload["duration"], "m")
}

// TestSendWebhook_ServerError checks handling of an HTTP 500 error.
// Checked:
// - an error message is present in DeliveryAttempt.Error
// - the status code is correct (500)
// - the response body is present in the error message
func TestSendWebhook_ServerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte("Internal Server Error"))
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	r, _, _ := setupTestReconciler(t)
	attempt := r.sendWebhook(context.Background(), ae, action)

	assert.NotEmpty(t, attempt.Error, "the server error must be recorded")
	assert.Contains(t, attempt.Error, "500", "the message must contain the error code")
	assert.Contains(t, attempt.Error, "Internal Server Error", "the message must contain the response body")
}

// TestSendWebhook_ConnectionRefused checks handling of a connection error.
// Checked:
// - when the server is unreachable the "HTTP request failed" error is returned
// - the status code = 0 (could not connect)
func TestSendWebhook_ConnectionRefused(t *testing.T) {
	// Use a non-existent port for the connection error
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Completion: actionv1.CompletionConfig{
					Webhook: &actionv1.WebhookConfig{
						URL:            "http://localhost:1",
						TimeoutSeconds: 1,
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

	assert.NotEmpty(t, attempt.Error, "there must be a connection error")
	assert.Contains(t, attempt.Error, "HTTP request failed")
	assert.Equal(t, int32(0), attempt.StatusCode, "the status code must be 0 on a connection error")
}

// TestSendWebhook_Timeout checks that the HTTP request timeout fires.
// Checked:
// - the request is aborted when the timeout is exceeded
// - the execution time is less than the server response time (2s sleep with a 1s timeout)
// - the "HTTP request failed" error is returned
func TestSendWebhook_Timeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Completion: actionv1.CompletionConfig{
					Webhook: &actionv1.WebhookConfig{
						URL:            server.URL,
						TimeoutSeconds: 1,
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
	start := time.Now()
	attempt := r.sendWebhook(context.Background(), ae, action)
	elapsed := time.Since(start)

	assert.NotEmpty(t, attempt.Error)
	assert.Contains(t, attempt.Error, "HTTP request failed")
	assert.Less(t, elapsed, 2*time.Second, "the request must be aborted by the timeout before the server responds")
}

// TestSendWebhook_MultipleAttemptsNumbering checks correct attempt numbering.
// Checked:
// - the attempt number grows based on the number of previous attempts
// - with 2 previous attempts the new one gets number 3
func TestSendWebhook_MultipleAttemptsNumbering(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State: actionv1.DeliveryStatePending,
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

	r, _, _ := setupTestReconciler(t)
	attempt := r.sendWebhook(context.Background(), ae, action)

	assert.Equal(t, int32(3), attempt.AttemptNumber, "the attempt number must be 3 (after two previous ones)")
	assert.Empty(t, attempt.Error, "a successful attempt must not contain an error")
	assert.Equal(t, int32(200), attempt.StatusCode)
}

// TestSendWebhook_InvalidURL checks handling of an invalid URL.
// Checked:
// - when the HTTP request cannot be created (invalid URL)
// - the "failed to create request" error is returned
func TestSendWebhook_InvalidURL(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-action",
		},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Completion: actionv1.CompletionConfig{
					Webhook: &actionv1.WebhookConfig{
						URL: "http://[::1]:namedport",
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

	assert.NotEmpty(t, attempt.Error)
	assert.Contains(t, attempt.Error, "failed to create request")
}

// TestSendWebhook_PayloadFromOutcome checks that the delivery payload carries the status and
// duration from the result passport (Outcome), not from the deprecated status fields.
//
// Route: sendWebhook(ae with Outcome{Duration: 60s}, state=Succeeded) -> payload{status: Succeeded, duration: 1m}
func TestSendWebhook_PayloadFromOutcome(t *testing.T) {
	var receivedPayload map[string]interface{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(body, &receivedPayload))

		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})

	r, _, _ := setupTestReconciler(t)
	attempt := r.sendWebhook(context.Background(), ae, action)

	require.Empty(t, attempt.Error)
	assert.Equal(t, "Succeeded", receivedPayload["status"])
	assert.Equal(t, "1m", receivedPayload["duration"], "the duration is taken from the outcome in canonical form")
}

// TestSendWebhook_WithoutOutcomeFailsToSend checks that without a recorded
// result the request is not sent at all: there is nothing to deliver.
func TestSendWebhook_WithoutOutcomeFailsToSend(t *testing.T) {
	var requests atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	action := testAction("test-action", server.URL, 3, 30)
	ae := testActionExecution("test-execution", "test-action", actionv1.ExecutionSucceeded, &actionv1.DeliveryStatus{
		State:    actionv1.DeliveryStatePending,
		Attempts: []actionv1.DeliveryAttempt{},
	})
	// The result is not recorded (e.g. a record created before the result passport existed)
	ae.Status.Outcome = nil

	r, _, _ := setupTestReconciler(t)
	attempt := r.sendWebhook(context.Background(), ae, action)

	assert.Contains(t, attempt.Error, "delivery without outcome")
	assert.Equal(t, int32(0), attempt.StatusCode)
	assert.Equal(t, int32(0), requests.Load(), "the request must not go out without a recorded result")
}

// TestSendWebhook_DoesNotLeaveIdleConnections checks that a delivery leaves no open keep-alive
// connection on the receiver: the HTTP client is created per attempt, so an idle connection keeps
// readLoop/writeLoop goroutines and a descriptor alive; without cleanup goroutines and sockets
// grow with every delivery until the receiver timeout. Expects: no open connections after N
// deliveries.
func TestSendWebhook_DoesNotLeaveIdleConnections(t *testing.T) {
	var openConns atomic.Int32

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			openConns.Add(1)
		case http.StateClosed, http.StateHijacked:
			openConns.Add(-1)
		}
	}
	server.Start()
	defer server.Close()

	r, _, _ := setupTestReconciler(t)
	action := testAction("test-action", server.URL, 3, 30)

	const deliveries = 5
	for i := range deliveries {
		ae := testActionExecution(
			fmt.Sprintf("test-execution-%d", i),
			"test-action",
			actionv1.ExecutionSucceeded,
			&actionv1.DeliveryStatus{
				State:    actionv1.DeliveryStatePending,
				Attempts: []actionv1.DeliveryAttempt{},
			},
		)

		attempt := r.sendWebhook(context.Background(), ae, action)
		require.Empty(t, attempt.Error)
		require.Equal(t, int32(http.StatusOK), attempt.StatusCode)
	}

	require.Eventually(t, func() bool { return openConns.Load() == 0 }, 5*time.Second, 20*time.Millisecond,
		"receiver must not keep open connections after deliveries")
}
