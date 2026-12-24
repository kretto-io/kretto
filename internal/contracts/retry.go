package contracts

// RetryableError is an error not counted as a job defect: the message goes back to the queue
// without spending an attempt (RequeueFunc) and is retried after a backoff.
//
// Class comes from the contract (`RetryClass*`) and lands in the log/span as the `reason` field.
// The type lives next to the classes so that any layer (worker, k8s client) can return it, not
// just the worker package: the delivery loop decides "retry without penalty", not the error source.
type RetryableError struct {
	Class RetryClass
	Err   error
}

func (e *RetryableError) Error() string {
	if e.Err == nil {
		return string(e.Class)
	}

	return string(e.Class) + ": " + e.Err.Error()
}

// Unwrap lets the caller see the root cause (`errors.Is`/`errors.As`, k8s predicates).
func (e *RetryableError) Unwrap() error { return e.Err }
