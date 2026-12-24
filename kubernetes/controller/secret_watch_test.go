package controller

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/kretto-io/kretto/internal/testutil"
	testutil_k8s "github.com/kretto-io/kretto/internal/testutil/k8s"
)

// fakeWatchSource substitutes the API Watch call: counts attempts and returns controlled watches
// so the test itself decides when the event stream ends
type fakeWatchSource struct {
	mu       sync.Mutex
	attempts int
	watchers []*watch.FakeWatcher
	err      error
}

// reactor — the Watch substitute: on a configured error no stream is created (negative case)
func (s *fakeWatchSource) reactor(k8stesting.Action) (bool, watch.Interface, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.attempts++

	if s.err != nil {
		return true, nil, s.err
	}

	watcher := watch.NewFake()
	s.watchers = append(s.watchers, watcher)

	return true, watcher, nil
}

// count returns the number of attempts to create a watch
func (s *fakeWatchSource) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.attempts
}

// watcherAt returns the issued watch by index
func (s *fakeWatchSource) watcherAt(index int) *watch.FakeWatcher {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.watchers[index]
}

// newWatcherTestController creates the secret controller without running it: the tests drive
// the reconciliation (reconcileWatchers) and the event handler (processEvents) directly — this way the check
// does not depend on the ticker period or the background queue worker
func newWatcherTestController(t *testing.T, subscribers ...SecretSubscriber) (*controllerSecret, *k8sfake.Clientset) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	clientset := k8sfake.NewClientset()
	cs := newSecretEventHandler(clientset, testutil.NewTestLogger(t), subscribers...)

	return cs, clientset
}

// drainQueue empties the controller queue: in these tests the queue worker is not started,
// and the queue content is the observable result of the watch layer
func drainQueue(cs *controllerSecret) {
	for cs.queue.Len() > 0 {
		item, shutdown := cs.queue.Get()
		if shutdown {
			return
		}

		cs.queue.Done(item)
		cs.queue.Forget(item)
	}
}

// registerWatcher emulates an already running watch: puts it into the controller map together with cancel
func registerWatcher(cs *controllerSecret, name string, watcher watch.Interface, cancel context.CancelFunc) {
	cs.Lock()
	defer cs.Unlock()

	cs.watchers[name] = watcher
	cs.cancelFuncs[name] = cancel
}

// watcherRegistered reports whether the controller map has a watch entry
func watcherRegistered(cs *controllerSecret, name string) bool {
	cs.Lock()
	defer cs.Unlock()

	_, exists := cs.watchers[name]

	return exists
}

// TestControllerSecret_ProcessEvents_DetachOnChannelClose checks that the end of the event
// stream removes the watch entry: otherwise reconcileWatchers would consider the watch alive and not
// restart it — Secret events would be lost until the service restart.
//
// Route: watch channel closed -> processEvents -> detachWatcher -> entry removed + name in the queue
func TestControllerSecret_ProcessEvents_DetachOnChannelClose(t *testing.T) {
	const secretName = "watch-close-secret"

	mockSub := testutil_k8s.NewMockSecretSubscriber("subscriber", secretName)
	cs, _ := newWatcherTestController(t, mockSub)

	watcherCtx, cancel := context.WithCancel(context.Background())
	watcher := watch.NewFake()

	registerWatcher(cs, secretName, watcher, cancel)

	done := make(chan struct{})

	go func() {
		defer close(done)

		cs.processEvents(watcherCtx, secretName, watcher)
	}()

	// The stream is closed by the apiserver (watch timeout, resourceVersion compaction)
	watcher.Stop()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("processEvents must return after the watch channel is closed")
	}

	assert.False(t, watcherRegistered(cs, secretName), "the entry of a finished watch is removed — otherwise there will be no restart")
	assert.Equal(t, 1, cs.queue.Len(), "the name goes to the queue: the snapshot is re-read without waiting for a restart")
	assert.Error(t, watcherCtx.Err(), "the context of a finished watch is cancelled")

	cs.Lock()
	_, cancelExists := cs.cancelFuncs[secretName]
	cs.Unlock()

	assert.False(t, cancelExists, "the cancel of a finished watch does not stay in the map")
}

// TestControllerSecret_ProcessEvents_DetachOnWatchError checks that watch.Error is a terminal
// stream event: the handler exits and removes the entry (before, the event was just logged,
// and the "dead" watch stayed in the map as alive).
//
// Route: watch.Error -> processEvents -> detachWatcher -> entry removed + name in the queue
func TestControllerSecret_ProcessEvents_DetachOnWatchError(t *testing.T) {
	const secretName = "watch-error-secret"

	mockSub := testutil_k8s.NewMockSecretSubscriber("subscriber", secretName)
	cs, _ := newWatcherTestController(t, mockSub)

	watcherCtx, cancel := context.WithCancel(context.Background())
	watcher := watch.NewFake()

	registerWatcher(cs, secretName, watcher, cancel)

	done := make(chan struct{})

	go func() {
		defer close(done)

		cs.processEvents(watcherCtx, secretName, watcher)
	}()

	watcher.Error(&metav1.Status{
		Status:  metav1.StatusFailure,
		Reason:  metav1.StatusReasonExpired,
		Message: "too old resource version",
	})

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("processEvents must return after watch.Error")
	}

	assert.False(t, watcherRegistered(cs, secretName), "after watch.Error the entry is removed")
	assert.Equal(t, 1, cs.queue.Len(), "the name goes to the queue for re-reading")
	assert.True(t, watcher.IsStopped(), "the watch is stopped when the entry is removed")
}

// TestControllerSecret_ReconcileRestartsWatcher — regression guard: after the event stream
// ends, reconciliation must raise the watch again (before, the entry stayed in the map and new
// Secret events did not come until the service restart). The restart is accompanied by a Secret re-read, so
// changes that happened in the downtime window are not lost.
//
// Route: watch created -> channel closed -> reconcileWatchers -> second Watch + name in the queue
func TestControllerSecret_ReconcileRestartsWatcher(t *testing.T) {
	const secretName = "watch-restart-secret"

	mockSub := testutil_k8s.NewMockSecretSubscriber("subscriber", secretName)
	cs, clientset := newWatcherTestController(t, mockSub)

	source := &fakeWatchSource{}
	clientset.PrependWatchReactor("secrets", source.reactor)

	ctx := context.Background()

	cs.reconcileWatchers(ctx)

	require.Equal(t, 1, source.count(), "the first watch is created")
	require.True(t, watcherRegistered(cs, secretName))
	assert.Equal(t, 1, cs.queue.Len(), "after the watch starts the Secret is re-read — the snapshot matches the cluster")

	drainQueue(cs)

	// the apiserver closes the stream
	source.watcherAt(0).Stop()

	require.Eventually(t, func() bool {
		return !watcherRegistered(cs, secretName)
	}, 2*time.Second, 10*time.Millisecond, "a finished watch is unregistered")

	drainQueue(cs)

	// Reconciliation raises the watch again
	cs.reconcileWatchers(ctx)

	assert.Equal(t, 2, source.count(), "the watch is restarted without a service restart")
	assert.True(t, watcherRegistered(cs, secretName), "the new watch is registered")
	assert.Equal(t, 1, cs.queue.Len(), "after the restart the Secret is re-read: watch downtime does not swallow changes")

	drainQueue(cs)

	// A live watch is not recreated
	cs.reconcileWatchers(ctx)

	assert.Equal(t, 2, source.count(), "reconciliation does not create a duplicate of a running watch")
}

// TestControllerSecret_ReconcileRetriesAfterWatchFailure checks the negative path: a failed
// Watch is not registered and does not lead to a re-read, and the retry happens on the next reconciliation —
// its period works as a rate-limit for recreating watches.
//
// Route: Watch -> API error -> no entry created -> the next reconciliation retries
func TestControllerSecret_ReconcileRetriesAfterWatchFailure(t *testing.T) {
	const secretName = "watch-failure-secret"

	mockSub := testutil_k8s.NewMockSecretSubscriber("subscriber", secretName)
	cs, clientset := newWatcherTestController(t, mockSub)

	source := &fakeWatchSource{err: errors.New("secrets is forbidden")}
	clientset.PrependWatchReactor("secrets", source.reactor)

	ctx := context.Background()

	cs.reconcileWatchers(ctx)

	assert.Equal(t, 1, source.count())
	assert.False(t, watcherRegistered(cs, secretName), "a failed Watch is not registered")
	assert.Equal(t, 0, cs.queue.Len(), "there is nothing to re-read: the watch is not created")

	cs.reconcileWatchers(ctx)

	assert.Equal(t, 2, source.count(), "the retry happens on the next reconciliation")
	assert.False(t, watcherRegistered(cs, secretName))
}

// TestControllerSecret_DetachWatcherKeepsNewerWatcher checks the race protection: while the old
// handler is finishing its exit, reconciliation may have already started a new watch — only its own
// entry must be removed, otherwise a live watch would be left without an event handler.
//
// Route: a new watch is in the map -> detachWatcher(old) -> the new entry is untouched
func TestControllerSecret_DetachWatcherKeepsNewerWatcher(t *testing.T) {
	const secretName = "watch-race-secret"

	mockSub := testutil_k8s.NewMockSecretSubscriber("subscriber", secretName)
	cs, _ := newWatcherTestController(t, mockSub)

	staleWatcher := watch.NewFake()
	liveCtx, liveCancel := context.WithCancel(context.Background())
	liveWatcher := watch.NewFake()

	registerWatcher(cs, secretName, liveWatcher, liveCancel)

	cs.detachWatcher(secretName, staleWatcher)

	assert.True(t, watcherRegistered(cs, secretName), "the live watch entry is not removed when the old one finishes")
	assert.False(t, liveWatcher.IsStopped(), "the live watch is not stopped")
	assert.NoError(t, liveCtx.Err(), "the live watch context is not cancelled")
	assert.Equal(t, 0, cs.queue.Len(), "removing someone else's entry does not enqueue the name")

	// There is no entry at all (already removed): the handler must not break anything either
	cs.Lock()
	delete(cs.watchers, secretName)
	delete(cs.cancelFuncs, secretName)
	cs.Unlock()

	assert.NotPanics(t, func() { cs.detachWatcher(secretName, staleWatcher) })

	liveCancel()
}
