package ratelimit

import (
	"sync"
	"time"

	"github.com/kretto-io/kretto/system/ttlmap"
)

// windowStore counts failures inside a sliding window
type windowStore struct {
	mu      sync.Mutex
	entries *ttlmap.Map[string, windowEntry]

	attempts int
	window   time.Duration
	now      func() time.Time
}

type windowEntry struct {
	// failures holds the failure times in ascending order
	failures []time.Time
}

func newWindowStore(attempts int, window, idleTTL time.Duration) *windowStore {
	if attempts < 1 {
		attempts = DefaultAttempts
	}

	if window <= 0 {
		window = DefaultWindow
	}

	if idleTTL <= 0 {
		idleTTL = defaultIdleTTL
	}

	w := &windowStore{
		attempts: attempts,
		window:   window,
		now:      time.Now,
	}

	w.entries = ttlmap.New[string, windowEntry](ttlmap.Options[string, windowEntry]{
		TTL:      idleTTL,
		Capacity: storeCapacity,
		Now: func() time.Time {
			return w.now()
		},
	})

	return w
}

// failed records a failure and reports whether the window is exhausted
func (w *windowStore) failed(key string) (bool, time.Duration) {
	if w == nil {
		return false, 0
	}

	now := w.now()

	w.mu.Lock()
	defer w.mu.Unlock()

	entry := w.load(key)
	w.trim(&entry, now)

	// The window is exhausted already: the attempt is not stored, or noise could extend it
	if len(entry.failures) < w.attempts {
		entry.failures = append(entry.failures, now)
	}

	w.entries.Set(key, entry)

	if len(entry.failures) >= w.attempts {
		return true, w.wait(entry, now)
	}

	return false, 0
}

// blocked reports whether the window is exhausted now and how long to wait
func (w *windowStore) blocked(key string) (bool, time.Duration) {
	if w == nil {
		return false, 0
	}

	now := w.now()

	w.mu.Lock()
	defer w.mu.Unlock()

	entry, ok := w.entries.Get(key)
	if !ok {
		return false, 0
	}

	w.trim(&entry, now)

	w.entries.Set(key, entry)

	if len(entry.failures) < w.attempts {
		return false, 0
	}

	return true, w.wait(entry, now)
}

// reset drops every attempt of the key (on a successful login, username level only)
func (w *windowStore) reset(key string) {
	if w == nil {
		return
	}

	w.entries.Delete(key)
}

// size is the number of tracked keys
func (w *windowStore) size() int {
	if w == nil {
		return 0
	}

	return w.entries.Len()
}

// load returns the entry of a key
func (w *windowStore) load(key string) windowEntry {
	entry, _ := w.entries.Get(key)

	return entry
}

// trim drops the attempts that left the window
func (w *windowStore) trim(entry *windowEntry, now time.Time) {
	threshold := now.Add(-w.window)

	kept := entry.failures[:0]

	for _, at := range entry.failures {
		if at.After(threshold) {
			kept = append(kept, at)
		}
	}

	entry.failures = kept
}

// wait is how long until the attempt holding the refusal leaves the window
func (w *windowStore) wait(entry windowEntry, now time.Time) time.Duration {
	oldest := entry.failures[len(entry.failures)-w.attempts]

	return retryAfterCell(oldest.Add(w.window).Sub(now))
}
