package delivery

import (
	"fmt"

	"github.com/kretto-io/kretto/internal/contracts"
)

// DeadLetter is a ready dead-letter record and the machine reason it appeared
type DeadLetter struct {
	// Data is the DLQ record JSON (JobDeadLetterTask)
	Data []byte

	// Reason is the machine reason
	Reason contracts.DeadLetterReason
}

// Exhausted reports whether the attempt budget is spent
func Exhausted(attempts, max int) bool {
	return attempts >= max
}

// AttemptsExhaustedError is the reason of the contracts.ErrAttemptExhausted class
func AttemptsExhaustedError(attempts, max int) error {
	return fmt.Errorf("%w: %d/%d", contracts.ErrAttemptExhausted, attempts, max)
}

// StaleAttemptsExhaustedError is the contracts.ErrAttemptExhausted reason for a message reclaimed by the stale mechanism
func StaleAttemptsExhaustedError(attempts, max int) error {
	return fmt.Errorf("%w: stale message: %d/%d", contracts.ErrAttemptExhausted, attempts, max)
}

// ParseAttempts reads the attempt count from the `_attempts` field of a stream entry
func ParseAttempts(raw interface{}) int {
	switch v := raw.(type) {
	case int:
		return v

	case int64:
		return int(v)

	case float64:
		return int(v)

	case string:
		var attempts int

		_, _ = fmt.Sscanf(v, "%d", &attempts)

		return attempts
	}

	return 0
}

// BuildDeadLetter assembles a dead-letter record from the task data and the cause error
func BuildDeadLetter(taskData []byte, cause error) (DeadLetter, error) {
	reason := contracts.DeadLetterReasonFromError(cause, contracts.DeadLetterReasonPayloadError)

	data, err := contracts.DataToDeadLetterTask(string(taskData), reason, cause)
	if err != nil {
		return DeadLetter{}, err
	}

	return DeadLetter{
		Data:   data,
		Reason: reason,
	}, nil
}
