package hub

import (
	"context"
	"sync"
	"testing"
	"time"

	promtestutil "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	"github.com/kretto-io/kretto/system/observability"
)

// recordingJobHandler — a subscriber that collects delivered events.
type recordingJobHandler struct {
	mu     sync.Mutex
	events []*contracts.JobStatusChange
}

func newRecordingJobHandler() *recordingJobHandler { return &recordingJobHandler{} }

func (r *recordingJobHandler) HandleJobEvent(event *contracts.JobStatusChange) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.events = append(r.events, event)
}

func (r *recordingJobHandler) snapshot() []*contracts.JobStatusChange {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]*contracts.JobStatusChange(nil), r.events...)
}

func newRecordingHub(t *testing.T) (*Hub, *observability.MetricsManager, *recordingJobHandler) {
	t.Helper()

	metrics := observability.NewMetricsManager()
	hub := NewHub(testutil.NewTestLogger(t), metrics)
	handler := newRecordingJobHandler()
	hub.SubscribeToJobEvents(handler)

	return hub, metrics, handler
}

// runHubEvents starts the single bus consumer directly: the tests check delivery
// semantics, not component registration in the Health Manager (covered by component tests).
func runHubEvents(t *testing.T, hub *Hub) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)

		hub.consume(ctx)
	}()

	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// fillJobEvents fills the channel to capacity: the next publish goes to the parking lot.
func fillJobEvents(hub *Hub) {
	for i := 0; i < cap(hub.JobEvents); i++ {
		hub.JobEvents <- &contracts.JobStatusChange{Name: "filler", JobType: "filler-action", EventType: "update", NewStatus: contracts.JobRunning}
	}
}

func successEvent(name string) *contracts.JobStatusChange {
	return &contracts.JobStatusChange{Name: name, JobType: "test-action", EventType: "update", NewStatus: contracts.JobSucceeded}
}

func runningEvent(name string) *contracts.JobStatusChange {
	return &contracts.JobStatusChange{Name: name, JobType: "test-action", EventType: "update", NewStatus: contracts.JobRunning}
}

func droppedTotal(metrics *observability.MetricsManager, kind string) float64 {
	return promtestutil.ToFloat64(metrics.JobEventsDropped.WithLabelValues(kind))
}

func jobEventsOf(handler *recordingJobHandler, name string) []*contracts.JobStatusChange {
	result := make([]*contracts.JobStatusChange, 0)

	for _, event := range handler.snapshot() {
		if event.Name == name {
			result = append(result, event)
		}
	}

	return result
}

func hasJobEvent(handler *recordingJobHandler, name string, status contracts.JobStatus) bool {
	for _, event := range jobEventsOf(handler, name) {
		if event.NewStatus == status {
			return true
		}
	}

	return false
}

// TestHub_PublishJobEvent_FullChannelKeepsTerminal — regression: with a full channel the completion
// event is not lost but delivered to the subscriber after the bus drains.
// Route: fill JobEvents to capacity → PublishJobEvent(Succeeded) → consume → the subscriber got the event.
func TestHub_PublishJobEvent_FullChannelKeepsTerminal(t *testing.T) {
	hub, metrics, handler := newRecordingHub(t)

	fillJobEvents(hub)

	hub.PublishJobEvent(successEvent("terminal-job"))

	runHubEvents(t, hub)

	require.Eventually(t, func() bool {
		return hasJobEvent(handler, "terminal-job", contracts.JobSucceeded)
	}, 5*time.Second, 10*time.Millisecond, "the terminal event is lost with a full channel")

	assert.Zero(t, droppedTotal(metrics, jobEventKindTerminal))
}

// TestHub_CoalescesIntermediatePerJob — on overflow, intermediate states of one Job
// coalesce (the last one is delivered), and the terminal result is not overwritten by a later
// event: otherwise the outcome would become Unknown instead of Succeeded.
// Route: fill channel → Created/Running/Completing → Succeeded → Deleted → consume.
func TestHub_CoalescesIntermediatePerJob(t *testing.T) {
	hub, metrics, handler := newRecordingHub(t)

	fillJobEvents(hub)

	for _, status := range []contracts.JobStatus{contracts.JobCreated, contracts.JobRunning, contracts.JobCompleting} {
		hub.PublishJobEvent(&contracts.JobStatusChange{Name: "coalesced-job", JobType: "test-action", EventType: "update", NewStatus: status})
	}

	hub.PublishJobEvent(successEvent("coalesced-job"))

	// An event after the recorded result (the Job was deleted by TTL) does not change the outcome.
	hub.PublishJobEvent(&contracts.JobStatusChange{Name: "coalesced-job", JobType: "test-action", EventType: "update", NewStatus: contracts.JobDeleted})

	runHubEvents(t, hub)

	require.Eventually(t, func() bool {
		return hasJobEvent(handler, "coalesced-job", contracts.JobSucceeded)
	}, 5*time.Second, 10*time.Millisecond)

	assert.False(t, hasJobEvent(handler, "coalesced-job", contracts.JobDeleted), "an event after the result must not overwrite Succeeded")
	assert.Len(t, jobEventsOf(handler, "coalesced-job"), 1, "intermediate states must coalesce into one event")

	assert.Zero(t, droppedTotal(metrics, jobEventKindTerminal))
	assert.Zero(t, droppedTotal(metrics, jobEventKindIntermediate))
}

// TestHub_ParkKeepsAddForLimiter — the add event does not coalesce with a subsequent state:
// the limiter takes a slot from it for Jobs created not by the worker (CronJob, kubectl), and
// the AE handler creates a record. Losing add gives an unbalanced Decrease.
// Route: fill channel → add(Created) → update(Running) → update(Succeeded) → consume.
func TestHub_ParkKeepsAddForLimiter(t *testing.T) {
	hub, _, handler := newRecordingHub(t)

	fillJobEvents(hub)

	hub.PublishJobEvent(&contracts.JobStatusChange{Name: "scheduled-job", JobType: "test-action", EventType: contracts.EventTypeAdd, NewStatus: contracts.JobCreated})
	hub.PublishJobEvent(runningEvent("scheduled-job"))
	hub.PublishJobEvent(successEvent("scheduled-job"))

	runHubEvents(t, hub)

	require.Eventually(t, func() bool {
		return hasJobEvent(handler, "scheduled-job", contracts.JobSucceeded)
	}, 5*time.Second, 10*time.Millisecond)

	events := jobEventsOf(handler, "scheduled-job")
	require.NotEmpty(t, events)

	assert.Equal(t, contracts.EventTypeAdd, events[0].EventType, "the add event must be delivered first: the limiter takes a slot from it")
	assert.Equal(t, contracts.JobSucceeded, events[len(events)-1].NewStatus)
}

// TestHub_ParkingLimitPrefersTerminal — with a full parking lot the terminal result
// evicts an intermediate state of another Job instead of being lost itself.
// Route: limit=1 → park(Running A) → park(Succeeded B) → consume → B delivered, A evicted.
func TestHub_ParkingLimitPrefersTerminal(t *testing.T) {
	hub, metrics, handler := newRecordingHub(t)
	hub.parkedJobsLimit = 1

	fillJobEvents(hub)

	hub.PublishJobEvent(runningEvent("evicted-job"))
	hub.PublishJobEvent(successEvent("terminal-job"))

	runHubEvents(t, hub)

	require.Eventually(t, func() bool {
		return hasJobEvent(handler, "terminal-job", contracts.JobSucceeded)
	}, 5*time.Second, 10*time.Millisecond, "the terminal result must evict the intermediate state")

	assert.False(t, hasJobEvent(handler, "evicted-job", contracts.JobRunning), "the intermediate state must be evicted")
	assert.Equal(t, 1.0, droppedTotal(metrics, jobEventKindIntermediate))
	assert.Zero(t, droppedTotal(metrics, jobEventKindTerminal))
}

// TestHub_ParkingLimitDropsExtraTerminal — if there is nothing to evict (the parking lot holds only
// recorded results), the extra terminal event is lost and counted by a metric.
// Route: limit=1 → park(Succeeded A) → park(Succeeded B) → consume → B lost, A delivered.
func TestHub_ParkingLimitDropsExtraTerminal(t *testing.T) {
	hub, metrics, handler := newRecordingHub(t)
	hub.parkedJobsLimit = 1

	fillJobEvents(hub)

	hub.PublishJobEvent(successEvent("kept-job"))
	hub.PublishJobEvent(successEvent("dropped-job"))

	runHubEvents(t, hub)

	require.Eventually(t, func() bool {
		return hasJobEvent(handler, "kept-job", contracts.JobSucceeded)
	}, 5*time.Second, 10*time.Millisecond)

	assert.False(t, hasJobEvent(handler, "dropped-job", contracts.JobSucceeded))
	assert.Equal(t, 1.0, droppedTotal(metrics, jobEventKindTerminal))
}

// TestHub_ShutdownDrainsParked — on shutdown the parking lot remainder is handed to subscribers
// instead of being lost with the process.
// Route: fill channel → park(Succeeded) → drainParked → the subscriber got the event.
func TestHub_ShutdownDrainsParked(t *testing.T) {
	hub, _, handler := newRecordingHub(t)

	fillJobEvents(hub)
	hub.PublishJobEvent(successEvent("drain-job"))

	hub.drainParked(context.Background())

	assert.True(t, hasJobEvent(handler, "drain-job", contracts.JobSucceeded))
}
