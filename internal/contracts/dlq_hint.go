package contracts

import (
	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// DLQHint is the trace of the last time a job entered the DLQ (Redis key dlq:hint:<id> with a TTL)
type DLQHint struct {
	// ID is the job key (the job id, also the Job and ActionExecution name)
	ID string `json:"id"`
	// Action is the job type (the Action name)
	Action string `json:"action"`
	// Reason is the machine-readable reason for entering the DLQ
	Reason DeadLetterReason `json:"reason"`
	// At is when the job entered the DLQ
	At time.Time `json:"at"`
}

// Recoverable reports whether the failure can clear on its own
func (h DLQHint) Recoverable() bool {
	return HintRecoverable(h.Reason)
}

// HintRecoverable is the single DLQ reason classification for the poll API
func HintRecoverable(reason DeadLetterReason) bool {
	switch reason {
	case DeadLetterReasonUndefinedType, DeadLetterReasonIDReused, DeadLetterReasonK8sValidation, DeadLetterReasonK8sForbidden,
		DeadLetterReasonValidationFailed, DeadLetterReasonAttemptsExhausted, DeadLetterReasonLimitMisconfigured:
		return false

	case DeadLetterReasonManualRunDisabled, DeadLetterReasonActionDisabled, DeadLetterReasonConcurrencyBlocked, DeadLetterReasonUnrecognizedFormat,
		DeadLetterReasonPayloadError, DeadLetterReasonTransferFailed, DeadLetterReasonTransferBusy, DeadLetterReasonNotFound, DeadLetterReasonUnknown:
		return true

	default:
		return true
	}
}

// NewExecutionResultFromHint builds the poll response from a DLQ hint. There is no
// ActionExecution record, so executionName is empty and duration and delivery state are absent
func NewExecutionResultFromHint(h DLQHint, ttl time.Duration) ExecutionResultResponse {
	status := v1alpha1.ExecutionFailedInfra
	if h.Recoverable() {
		status = v1alpha1.ExecutionInProgress
	}

	at := metav1.NewTime(h.At.UTC())

	result := ExecutionResultResponse{
		ExecutionPayload: ExecutionPayload{
			ID:         h.ID,
			ActionName: h.Action,
			Status:     string(status),
		},
		Rejection: &ExecutionRejection{
			Reason:      string(h.Reason),
			Action:      h.Action,
			At:          &at,
			Recoverable: h.Recoverable(),
		},
	}

	if ttl > 0 {
		expiresAt := metav1.NewTime(h.At.Add(ttl).UTC())
		result.RecordExpiresAt = &expiresAt
	}

	return result
}
