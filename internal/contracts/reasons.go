package contracts

import "errors"

// Delivery reasons: terminal (DLQ) and retryable (retry without spending an attempt).
//
// Both enumerations are part of the observable contract: `reason` in a DLQ record, log and span is read by
// operators and the poll API. That is why they live in one file and change only together
// with the documentation.

// DeadLetterReason is the machine-readable reason a message ended up in the DLQ
// or cannot be returned to the main queue
type DeadLetterReason string

const (
	// DeadLetterReasonUndefinedType — the Action is missing or disabled (enabled=false)
	DeadLetterReasonUndefinedType DeadLetterReason = "undefined_type_task"
	// DeadLetterReasonManualRunDisabled — manual runs are disabled for this cron Action
	DeadLetterReasonManualRunDisabled DeadLetterReason = "manual_run_disabled"
	// DeadLetterReasonUnrecognizedFormat — the message does not match the task format
	DeadLetterReasonUnrecognizedFormat DeadLetterReason = "unrecognized_format"
	// DeadLetterReasonAttemptsExhausted — the execution attempt budget is exhausted
	DeadLetterReasonAttemptsExhausted DeadLetterReason = "attempts_exhausted"
	// DeadLetterReasonPayloadError — the message reached the DLQ because processing failed
	DeadLetterReasonPayloadError DeadLetterReason = "payload_error"
	// DeadLetterReasonValidationFailed — the message failed validation while being requeued from the DLQ
	DeadLetterReasonValidationFailed DeadLetterReason = "validation_failed"
	// DeadLetterReasonTransferFailed — the message could not be transferred (storage error)
	DeadLetterReasonTransferFailed DeadLetterReason = "transfer_failed"
	// DeadLetterReasonTransferBusy — another worker is transferring the message; retry later
	DeadLetterReasonTransferBusy DeadLetterReason = "transfer_busy"
	// DeadLetterReasonNotFound — the requested ID is no longer in the DLQ
	DeadLetterReasonNotFound DeadLetterReason = "not_found"
	// DeadLetterReasonUnknown — the reason is not determined
	DeadLetterReasonUnknown DeadLetterReason = "unknown"

	DeadLetterReasonActionDisabled DeadLetterReason = "action_disabled"

	DeadLetterReasonConcurrencyBlocked DeadLetterReason = "cronjob_concurrency_blocked"

	DeadLetterReasonIDReused DeadLetterReason = "id_reused"

	DeadLetterReasonK8sValidation DeadLetterReason = "k8s_validation_error"

	DeadLetterReasonK8sForbidden DeadLetterReason = "k8s_forbidden"
	// DeadLetterReasonLimitMisconfigured — execution parallelism exceeds the Action limit or the global pod cap
	DeadLetterReasonLimitMisconfigured DeadLetterReason = "limit_misconfigured"
)

// RequeueSkip describes a message that could not be requeued from the DLQ, with the machine reason
type RequeueSkip struct {
	ID     string           `json:"id"`
	Reason DeadLetterReason `json:"reason"`
}

// DeadLetterReasonFromError maps an error to the machine reason code.
// fallback is used for errors that are not validation errors
// (the caller knows what they were: task processing or requeue)
func DeadLetterReasonFromError(err error, fallback DeadLetterReason) DeadLetterReason {
	switch {
	case err == nil:
		return DeadLetterReasonUnknown

	case errors.Is(err, ErrUndefinedTypeTask):
		return DeadLetterReasonUndefinedType

	case errors.Is(err, ErrDisableManualRunCronJob):
		return DeadLetterReasonManualRunDisabled

	case errors.Is(err, ErrUnrecognizedFormatJSON), errors.Is(err, ErrUnrecognizedFormatTask):
		return DeadLetterReasonUnrecognizedFormat

	case errors.Is(err, ErrCronJobConcurrencyBlocked):
		return DeadLetterReasonConcurrencyBlocked

	case errors.Is(err, ErrIDReused):
		return DeadLetterReasonIDReused

	case errors.Is(err, ErrActionDisabled):
		return DeadLetterReasonActionDisabled

	case errors.Is(err, ErrJobManifestInvalid):
		return DeadLetterReasonK8sValidation

	case errors.Is(err, ErrJobForbidden):
		return DeadLetterReasonK8sForbidden

	case errors.Is(err, ErrAttemptExhausted):
		return DeadLetterReasonAttemptsExhausted

	default:
		return fallback
	}
}

// SummarizeSkipReasons counts skips by reason — for logs and metrics
func SummarizeSkipReasons(skipped []RequeueSkip) map[string]int {
	summary := make(map[string]int, len(skipped))

	for _, skip := range skipped {
		summary[string(skip.Reason)]++
	}

	return summary
}

// NormalizeSkips turns the skip list into a non-nil slice: the JSON response carries
// `skipped: []` rather than `null` or a missing field. The requeue response contract is the same
// for every outcome, so clients read skipped without a nil check
func NormalizeSkips(skipped []RequeueSkip) []RequeueSkip {
	if skipped == nil {
		return []RequeueSkip{}
	}

	return skipped
}

// IsValidationError reports that the error is a task validation rejection (the data is at fault),
// not an infrastructure failure
func IsValidationError(err error) bool {
	switch {
	case errors.Is(err, ErrUnrecognizedFormatJSON), errors.Is(err, ErrUnrecognizedFormatTask), errors.Is(err, ErrMissingFieldID), errors.Is(err, ErrMissingRequiredFields),
		errors.Is(err, ErrIDTooLong), errors.Is(err, ErrInvalidIDFormat), errors.Is(err, ErrUndefinedTypeTask), errors.Is(err, ErrDisableManualRunCronJob), errors.Is(err, ErrIDReused):
		return true
	}

	return false
}

// RetryClass is the machine-readable reason for retrying delivery **without spending an attempt**.
//
// Unlike DeadLetterReason this is not a terminal outcome: the message returns to the queue and
// is retried (the class appears in the log/span as `reason`). A separate value space keeps
// "why it was not executed now" apart from "why it was moved to the DLQ".
type RetryClass string

const (
	// RetryClassInfraTransient — the Kubernetes API or admission webhook is temporarily unavailable:
	// the task is not defective; the message returns to the queue and is retried after backoff.
	RetryClassInfraTransient RetryClass = "infra_transient"

	// RetryClassPausedOrShutdown — workers are paused or the process is stopping: the taken message
	// returns to the queue so that it never stays unowned.
	RetryClassPausedOrShutdown RetryClass = "paused_or_shutdown"
)
