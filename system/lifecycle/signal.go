package lifecycle

// Notify delivers a lifecycle signal without blocking: the receiver may be gone already
// (context cancelled during initialization), leaving nobody to deliver to
func Notify[T any](ch chan<- T, value T) {
	if ch == nil {
		return
	}

	select {
	case ch <- value:
	default:
	}
}
