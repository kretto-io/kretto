package contracts

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// finishedAtMSK — the completion time in a non-UTC zone: both the webhook body and the poll response must
// return it in UTC (otherwise the same event looks different in push and pull).
var finishedAtMSK = time.Date(2026, 10, 8, 12, 30, 0, 0, time.FixedZone("MSK", 3*60*60))

func executionFixture(state v1alpha1.ExecutionState, outcome *v1alpha1.ExecutionOutcome) *v1alpha1.ActionExecution {
	startTime := metav1.NewTime(time.Date(2026, 10, 8, 11, 0, 0, 0, time.UTC))

	return &v1alpha1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{Name: "task-123"},
		Spec: v1alpha1.ActionExecutionSpec{
			ID:        "task-123",
			StartTime: &startTime,
			ParentRef: corev1.LocalObjectReference{Name: "test-action"},
		},
		Status: v1alpha1.ActionExecutionStatus{
			State:   state,
			Outcome: outcome,
		},
	}
}

// TestNewExecutionPayload_Result checks the result body for a finished execution:
// exactly the fields the webhook receiver already parses.
func TestNewExecutionPayload_Result(t *testing.T) {
	exec := executionFixture(v1alpha1.ExecutionSucceeded, &v1alpha1.ExecutionOutcome{
		FinishedAt: &metav1.Time{Time: finishedAtMSK},
		Duration:   &v1alpha1.Duration{Duration: 100 * time.Second},
		Reason:     "Completed",
	})

	payload := NewExecutionPayload(exec)

	assert.Equal(t, "task-123", payload.ID)
	assert.Equal(t, "test-action", payload.ActionName)
	assert.Equal(t, "task-123", payload.ExecutionName)
	assert.Equal(t, "Succeeded", payload.Status)
	assert.Equal(t, exec.Spec.StartTime, payload.StartTime)
	assert.Equal(t, "1m40s", payload.Duration, "duration as a string, like in the webhook body")
	assert.Equal(t, "Completed", payload.Reason)
	require.NotNil(t, payload.CompletionTime)
	assert.True(t, payload.CompletionTime.Time.Equal(finishedAtMSK), "the completion time is kept without losing the instant")
	assert.Equal(t, time.UTC, payload.CompletionTime.Location(), "the time is normalized to UTC")
}

// TestNewExecutionPayload_WithoutResult checks the body for an execution without a result:
// the fields stay in place (the receiver must not relearn) but empty.
func TestNewExecutionPayload_WithoutResult(t *testing.T) {
	for _, state := range []v1alpha1.ExecutionState{v1alpha1.ExecutionInProgress, v1alpha1.ExecutionUnknown} {
		t.Run(string(state), func(t *testing.T) {
			payload := NewExecutionPayload(executionFixture(state, nil))

			assert.Equal(t, string(state), payload.Status)
			assert.Empty(t, payload.Reason)
			assert.Empty(t, payload.Duration)
			assert.Nil(t, payload.CompletionTime, "no completion time yet — the field is absent")
		})
	}
}

// TestNewExecutionPayload_JSONShape pins the body shape: the key set the receiver
// relies on. The same body goes both to the webhook (push) and to the poll API response (pull).
func TestNewExecutionPayload_JSONShape(t *testing.T) {
	payload := executionFixture(v1alpha1.ExecutionSucceeded, &v1alpha1.ExecutionOutcome{
		FinishedAt: &metav1.Time{Time: finishedAtMSK},
		Duration:   &v1alpha1.Duration{Duration: 100 * time.Second},
		Reason:     "Completed",
	})

	raw, err := json.Marshal(NewExecutionPayload(payload))
	require.NoError(t, err)

	var decoded map[string]interface{}
	require.NoError(t, json.Unmarshal(raw, &decoded))

	for _, key := range []string{"id", "actionName", "executionName", "status", "startTime", "duration", "reason", "completionTime"} {
		assert.Contains(t, decoded, key, "field %q must be in the body", key)
	}

	// Without a completion time the field is not emitted at all (same as in the webhook body)
	raw, err = json.Marshal(NewExecutionPayload(executionFixture(v1alpha1.ExecutionInProgress, nil)))
	require.NoError(t, err)

	var withoutResult map[string]interface{}
	require.NoError(t, json.Unmarshal(raw, &withoutResult))
	assert.NotContains(t, withoutResult, "completionTime")
}

// TestExecutionResultResponse_JSONShape checks that the poll API response is the webhook body (unwrapped)
// plus two envelope fields: the delivery state and the record availability deadline.
func TestExecutionResultResponse_JSONShape(t *testing.T) {
	expiresAt := metav1.NewTime(time.Date(2026, 10, 15, 11, 0, 0, 0, time.UTC))

	response := ExecutionResultResponse{
		ExecutionPayload: NewExecutionPayload(executionFixture(v1alpha1.ExecutionSucceeded, &v1alpha1.ExecutionOutcome{
			FinishedAt: &metav1.Time{Time: finishedAtMSK},
			Duration:   &v1alpha1.Duration{Duration: 100 * time.Second},
			Reason:     "Completed",
		})),
		DeliveryState:   "Delivered",
		RecordExpiresAt: &expiresAt,
	}

	raw, err := json.Marshal(response)
	require.NoError(t, err)

	var decoded map[string]interface{}
	require.NoError(t, json.Unmarshal(raw, &decoded))

	assert.Equal(t, "Succeeded", decoded["status"], "the result body is flat, as in the webhook")
	assert.Equal(t, "task-123", decoded["id"])
	assert.Equal(t, "Delivered", decoded["deliveryState"])
	assert.Equal(t, "2026-10-15T11:00:00Z", decoded["recordExpiresAt"])
}
