package hub

import (
	"context"
	"sync"
	"testing"

	"github.com/kretto-io/kretto/internal/testutil"
)

// TestHub_CheckHealth_Concurrent — ready is read by the health handler in parallel with the bus work.
// The test requires atomic.Bool: with a plain bool it fails under -race (read/write race).
func TestHub_CheckHealth_Concurrent(t *testing.T) {
	hub := NewHub(testutil.NewTestLogger(t), nil)

	var wg sync.WaitGroup

	wg.Add(2)

	go func() {
		defer wg.Done()

		for i := 0; i < 1000; i++ {
			hub.ready.Store(i%2 == 0)
		}
	}()

	go func() {
		defer wg.Done()

		for i := 0; i < 1000; i++ {
			_ = hub.CheckHealth(context.Background())
		}
	}()

	wg.Wait()
}
