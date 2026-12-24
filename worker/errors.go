package worker

import (
	"github.com/kretto-io/kretto/internal/contracts"
	k8s "github.com/kretto-io/kretto/kubernetes"
)

// asRetryable marks a transient infrastructure error as retryable without spending an attempt.
// Non-transient errors are returned as is: the regular logic (Nack/DLQ) decides their fate.
//
// The error type itself is `contracts.RetryableError`: the delivery loop decides "retry without
// penalty", so the error lives in the contract rather than in the worker package.
func asRetryable(err error) error {
	if err == nil || !k8s.IsTransientAPIError(err) {
		return err
	}

	return &contracts.RetryableError{Class: contracts.RetryClassInfraTransient, Err: err}
}
