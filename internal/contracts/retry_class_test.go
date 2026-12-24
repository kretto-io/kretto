package contracts

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRetryClass — retry class values are part of the observable contract (the `reason` field in logs and
// spans): the strings may only be changed together with the documentation.
func TestRetryClass(t *testing.T) {
	assert.Equal(t, "infra_transient", string(RetryClassInfraTransient))
	assert.Equal(t, "paused_or_shutdown", string(RetryClassPausedOrShutdown))
}

// TestRetryableError — a "retry without penalty" error keeps the contract class, the text and the original
// cause: Unwrap is needed so k8s predicates and errors.Is work through the wrapper.
func TestRetryableError(t *testing.T) {
	cause := errors.New("failed calling webhook")

	t.Run("Error contains the class and the cause", func(t *testing.T) {
		err := &RetryableError{Class: RetryClassInfraTransient, Err: cause}

		assert.Equal(t, "infra_transient: failed calling webhook", err.Error())
		require.ErrorIs(t, err, cause)
	})

	t.Run("without a cause only the class remains", func(t *testing.T) {
		err := &RetryableError{Class: RetryClassPausedOrShutdown}

		assert.Equal(t, "paused_or_shutdown", err.Error())
		assert.NoError(t, err.Unwrap())
	})
}
