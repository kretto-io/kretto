package contracts

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// TestHintRecoverable_Policy pins the DLQ reason classification for the poll API:
// FailedInfra is returned only for reasons that cannot end successfully on their own.
// The rows must match the HintRecoverable table; an unknown reason is not declared final.
func TestHintRecoverable_Policy(t *testing.T) {
	tests := []struct {
		reason      DeadLetterReason
		recoverable bool
	}{
		{DeadLetterReasonUndefinedType, false},
		{DeadLetterReasonIDReused, false},
		{DeadLetterReasonK8sValidation, false},
		{DeadLetterReasonK8sForbidden, false},
		{DeadLetterReasonValidationFailed, false},
		{DeadLetterReasonAttemptsExhausted, false},
		{DeadLetterReasonLimitMisconfigured, false},
		{DeadLetterReasonManualRunDisabled, true},
		{DeadLetterReasonActionDisabled, true},
		{DeadLetterReasonConcurrencyBlocked, true},
		{DeadLetterReasonUnrecognizedFormat, true},
		{DeadLetterReasonPayloadError, true},
		{DeadLetterReasonTransferFailed, true},
		{DeadLetterReasonTransferBusy, true},
		{DeadLetterReasonNotFound, true},
		{DeadLetterReasonUnknown, true},
		// an unknown (new) reason is not declared final
		{DeadLetterReason("brand-new-reason"), true},
	}

	for _, tt := range tests {
		t.Run(string(tt.reason), func(t *testing.T) {
			assert.Equal(t, tt.recoverable, HintRecoverable(tt.reason))
		})
	}
}

// TestNewExecutionResultFromHint_Terminal checks a terminal failure:
// status = FailedInfra, the reason and the readability window are filled.
func TestNewExecutionResultFromHint_Terminal(t *testing.T) {
	at := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	hint := DLQHint{ID: "task-1", Action: "report", Reason: DeadLetterReasonUndefinedType, At: at}

	result := NewExecutionResultFromHint(hint, 48*time.Hour)

	assert.Equal(t, "task-1", result.ID)
	assert.Equal(t, "report", result.ActionName)
	assert.Empty(t, result.ExecutionName)
	assert.Equal(t, string(v1alpha1.ExecutionFailedInfra), result.Status)
	require.NotNil(t, result.Rejection)
	assert.Equal(t, string(DeadLetterReasonUndefinedType), result.Rejection.Reason)
	assert.Equal(t, "report", result.Rejection.Action)
	assert.False(t, result.Rejection.Recoverable)
	require.NotNil(t, result.RecordExpiresAt)
	assert.Equal(t, at.Add(48*time.Hour), result.RecordExpiresAt.Time)
}

// TestNewExecutionResultFromHint_Recoverable checks "parking": the task may
// complete on its own, so status = InProgress (the IS keeps polling).
func TestNewExecutionResultFromHint_Recoverable(t *testing.T) {
	hint := DLQHint{ID: "task-2", Action: "report", Reason: DeadLetterReasonActionDisabled, At: time.Now().UTC()}

	result := NewExecutionResultFromHint(hint, time.Hour)

	assert.Equal(t, string(v1alpha1.ExecutionInProgress), result.Status)
	require.NotNil(t, result.Rejection)
	assert.True(t, result.Rejection.Recoverable)
	assert.NotNil(t, result.RecordExpiresAt)
}

// TestNewExecutionResultFromHint_NoTTL checks that without a TTL the window is not declared
func TestNewExecutionResultFromHint_NoTTL(t *testing.T) {
	result := NewExecutionResultFromHint(DLQHint{ID: "task-3", Reason: DeadLetterReasonUnknown}, 0)

	assert.Nil(t, result.RecordExpiresAt)
	assert.Equal(t, string(v1alpha1.ExecutionInProgress), result.Status)
}
