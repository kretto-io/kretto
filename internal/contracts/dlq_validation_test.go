package contracts

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestIsValidationError — 4xx/5xx on Edit differ by error type: data validation refusal
// (user error) vs infrastructure failure (k8s/network). dispatcher/ middleware wrappers
// must not break the classification — we check errors.Is through the chain.
func TestIsValidationError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"undefined action", ErrUndefinedTypeTask, true},
		{"manual run disabled", ErrDisableManualRunCronJob, true},
		{"unrecognized json", ErrUnrecognizedFormatJSON, true},
		{"unrecognized task", ErrUnrecognizedFormatTask, true},
		{"missing id", ErrMissingFieldID, true},
		{"missing required fields", ErrMissingRequiredFields, true},
		{"id too long", ErrIDTooLong, true},
		{"invalid id (wrapped)", fmt.Errorf("%w: a..b", ErrInvalidIDFormat), true},
		{"wrapped by dispatcher", fmt.Errorf("updated task validation failed: %w", ErrUndefinedTypeTask), true},
		{"infra error", errors.New("k8s api timeout"), false},
		{"infra wrapped", fmt.Errorf("updated task validation failed: %w", errors.New("k8s api timeout")), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, IsValidationError(tt.err))
		})
	}
}
