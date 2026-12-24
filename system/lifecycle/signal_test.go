package lifecycle

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestNotifyDoesNotBlockWithoutReceiver checks the main invariant: sending a
// lifecycle signal does not wait for a receiver. Otherwise the sender (the controller
// initialization goroutine) hangs forever if the receiver already left on context cancel, and
// the process shutdown waits for its waitgroup until the timeout.
//
// Route: Notify(unbuffered channel without a reader) -> returns without blocking
func TestNotifyDoesNotBlockWithoutReceiver(t *testing.T) {
	ch := make(chan bool) // neither buffer nor reader

	done := make(chan struct{})

	go func() {
		Notify(ch, true)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Notify blocked: a signal must be sent without waiting for a receiver")
	}
}

// TestNotifyDeliversWhenReceiverWaits checks that in the normal case the signal
// reaches the receiver (non-blocking send must not lose it).
//
// Route: Notify(buffered channel) -> value in the channel
func TestNotifyDeliversWhenReceiverWaits(t *testing.T) {
	ch := make(chan bool, 1)

	Notify(ch, true)

	require.True(t, <-ch)
}

// TestNotifyNilChannel checks nil safety: a disabled component requires no
// checks in the calling code.
//
// Route: Notify(nil, v) -> no panic
func TestNotifyNilChannel(t *testing.T) {
	var ch chan bool

	Notify(ch, true)
}
