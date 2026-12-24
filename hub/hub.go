package hub

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	actiondiff "github.com/kretto-io/kretto/internal/actiondiff"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system"
	"github.com/kretto-io/kretto/system/health"
	"github.com/kretto-io/kretto/system/observability"
)

const (
	hubComponentName string = health.ComponentHub

	// jobEventsBuffer is the capacity of the Job event channel. While the subscribers keep up,
	// events flow directly; on overflow an event is parked and coalesced by Job name
	jobEventsBuffer = 100

	// actionEventsBuffer is the capacity of the Action event channel
	actionEventsBuffer = 100

	// stopGoEventsBuffer buffers the control commands
	stopGoEventsBuffer = 1

	// defaultParkedJobsLimit caps the Jobs with parked events
	defaultParkedJobsLimit = 10000

	// defaultParkedFlushBatch is how many parked events are delivered per pass
	defaultParkedFlushBatch = 16

	// parkedDrainLimit caps how many events are delivered on shutdown
	parkedDrainLimit = 256

	jobEventKindTerminal     = "terminal"
	jobEventKindIntermediate = "intermediate"
)

// parkedJobEvents holds the events of one Job that did not fit the channel.
//
// add is the first add event; it never coalesces, otherwise the limiter would miss a taken
// slot; last is the latest non-add event (intermediate states coalesce); final means last is
// already a final result and is never overwritten, or the outcome would be lost
type parkedJobEvents struct {
	add   *contracts.JobStatusChange
	last  *contracts.JobStatusChange
	final bool
}

type Hub struct {
	jobSubscribers    []contracts.JobEventHandler
	actionSubscribers []contracts.ActionEventHandler
	stopGoSubscribers []contracts.StonGoEventHandler

	JobEvents      chan *contracts.JobStatusChange
	ActionEvents   chan *actiondiff.ActionCRDDiff
	StopAndGoEvent chan bool

	// parkedSignal wakes the consumer when events appear in parked
	parkedSignal chan struct{}

	mu          sync.Mutex
	parked      map[string]*parkedJobEvents
	parkedOrder []string

	parkedJobsLimit  int
	parkedFlushBatch int

	metrics *observability.MetricsManager

	ready  atomic.Bool
	logger log.Logger
}

func NewHub(logger log.Logger, metrics *observability.MetricsManager) *Hub {
	return &Hub{
		jobSubscribers:    make([]contracts.JobEventHandler, 0),
		actionSubscribers: make([]contracts.ActionEventHandler, 0),
		stopGoSubscribers: make([]contracts.StonGoEventHandler, 0),
		JobEvents:         make(chan *contracts.JobStatusChange, jobEventsBuffer),
		ActionEvents:      make(chan *actiondiff.ActionCRDDiff, actionEventsBuffer),
		StopAndGoEvent:    make(chan bool, stopGoEventsBuffer),
		parkedSignal:      make(chan struct{}, 1),
		parked:            make(map[string]*parkedJobEvents),
		parkedJobsLimit:   defaultParkedJobsLimit,
		parkedFlushBatch:  defaultParkedFlushBatch,
		metrics:           metrics,
		logger:            logger.WithComponent(hubComponentName),
	}
}

func (h *Hub) SubscribeToJobEvents(subscriber contracts.JobEventHandler) {
	h.jobSubscribers = append(h.jobSubscribers, subscriber)
}

func (h *Hub) SubscribeToActionEvents(subscriber contracts.ActionEventHandler) {
	h.actionSubscribers = append(h.actionSubscribers, subscriber)
}

func (h *Hub) SubscribeToStopGoEvents(subscriber contracts.StonGoEventHandler) {
	h.stopGoSubscribers = append(h.stopGoSubscribers, subscriber)
}

func (h *Hub) Run(ctx context.Context) {
	system.GetWaitGroup().Add(1)

	healthManager := health.GetHealthManager()
	healthManager.RegisterComponent(h)

	defer func() {
		system.GetWaitGroup().Done()
		h.ready.Store(false)
		healthManager.SetUnhealthy(h.Name())
		h.logger.InfowCtx(ctx, "", "Hub stopped")
	}()

	h.ready.Store(true)
	healthManager.SetReady(h.Name())
	h.logger.InfowCtx(ctx, "", "Hub started")

	h.consume(ctx)
}

// consume is the only consumer of the bus
func (h *Hub) consume(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			h.logger.DebugwCtx(ctx, "", "Shutting down Event Hub")
			// Deliver the parked remainder to the subscribers
			h.drainParked(context.WithoutCancel(ctx))

			return

		case jobEvent := <-h.JobEvents:
			h.dispatchJobEvent(ctx, jobEvent)

		case diffResult := <-h.ActionEvents:
			h.dispatchActionEvent(diffResult)

		case pause := <-h.StopAndGoEvent:
			for _, stopGoSubscriber := range h.stopGoSubscribers {
				stopGoSubscriber.HandleStopGoEvents(pause)
			}

		case <-h.parkedSignal:
			// parked events are delivered below, in flushParked
		}

		h.flushParked(ctx, h.parkedFlushBatch)
	}
}

func (h *Hub) dispatchJobEvent(ctx context.Context, jobEvent *contracts.JobStatusChange) {
	h.logger.DebugwCtx(ctx, "", "Processing job", "event", jobEvent)

	for _, jobSubscriber := range h.jobSubscribers {
		started := time.Now()

		jobSubscriber.HandleJobEvent(jobEvent)

		h.observeDispatch(jobSubscriber, time.Since(started))
	}
}

// observeDispatch measures the event delivery cost to a subscriber (I/O and bus processing)
func (h *Hub) observeDispatch(subscriber contracts.JobEventHandler, spent time.Duration) {
	if h.metrics == nil || h.metrics.JobEventDispatchSeconds == nil {
		return
	}

	h.metrics.JobEventDispatchSeconds.WithLabelValues(subscriberName(subscriber)).Observe(spent.Seconds())
}

// ParkedSnapshot is how many Jobs have parked events
func (h *Hub) ParkedSnapshot() int {
	h.mu.Lock()
	defer h.mu.Unlock()

	return len(h.parked)
}

func (h *Hub) dispatchActionEvent(diffResult *actiondiff.ActionCRDDiff) {
	for _, actionSubscriber := range h.actionSubscribers {
		actionSubscriber.HandleActionEvent(diffResult)
	}
}

// drainParked delivers the parked remainder on shutdown
func (h *Hub) drainParked(ctx context.Context) {
	budget := parkedDrainLimit

	for budget > 0 {
		delivered := h.flushParked(ctx, budget)
		if delivered == 0 {
			return
		}

		budget -= delivered
	}
}

// flushParked delivers up to budget parked events to the subscribers
func (h *Hub) flushParked(ctx context.Context, budget int) int {
	delivered := 0

	for delivered < budget {
		event, ok := h.popParked()
		if !ok {
			return delivered
		}

		h.dispatchJobEvent(ctx, event)

		delivered++
	}

	h.signalParked()

	return delivered
}

// popParked returns the next parked event: the add first, then the latest state of the same Job
func (h *Hub) popParked() (*contracts.JobStatusChange, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()

	for len(h.parkedOrder) > 0 {
		name := h.parkedOrder[0]
		h.parkedOrder = h.parkedOrder[1:]

		entry, ok := h.parked[name]
		if !ok {
			continue
		}

		if entry.add != nil {
			event := entry.add
			entry.add = nil
			h.parkedOrder = append(h.parkedOrder, name)

			return event, true
		}

		delete(h.parked, name)

		if entry.last != nil {
			return entry.last, true
		}
	}

	return nil, false
}

func (h *Hub) signalParked() {
	select {
	case h.parkedSignal <- struct{}{}:
	default:
	}
}

func (h *Hub) Name() string {
	return hubComponentName
}

func (h *Hub) CheckHealth(ctx context.Context) health.Status {
	if !h.ready.Load() {
		return health.StatusUnhealthy
	}

	return health.StatusHealthy
}

// PublishJobEvent publishes a Job status change event
func (h *Hub) PublishJobEvent(event *contracts.JobStatusChange) {
	if event == nil {
		return
	}

	select {
	case h.JobEvents <- event:
		return
	default:
	}

	h.park(event)
}

// park stores an event that did not fit the channel
func (h *Hub) park(event *contracts.JobStatusChange) {
	var (
		droppedKinds []string
		evictedKinds []string
		afterFinal   *contracts.JobStatusChange
	)

	h.mu.Lock()

	entry, known := h.parked[event.Name]

	if !known && len(h.parked) >= h.parkedJobsLimit {
		// The parking lot is full. A terminal result outranks intermediate states: a Job without a
		// recorded result is evicted for it.
		if isFinalJobResult(event) {
			if victims, ok := h.evictLocked(); ok {
				for _, victim := range victims {
					evictedKinds = append(evictedKinds, jobEventKind(victim))
				}
			} else {
				droppedKinds = append(droppedKinds, jobEventKind(event))
			}
		} else {
			droppedKinds = append(droppedKinds, jobEventKind(event))
		}
	}

	if len(droppedKinds) == 0 {
		if !known {
			entry = &parkedJobEvents{}
			h.parked[event.Name] = entry
			h.parkedOrder = append(h.parkedOrder, event.Name)
		}

		switch {
		case event.EventType == contracts.EventTypeAdd && entry.add == nil:
			entry.add = event

		case entry.last == nil:
			entry.last = event
			entry.final = isFinalJobResult(event)

		case entry.final:
			// The result is recorded: a later event (Deleted after Succeeded, for example) does not
			// change the outcome. It is not a loss and is not counted as dropped
			afterFinal = event

		default:
			// An intermediate state coalesces into a newer one: the subscriber needs the latest
			entry.last = event
			entry.final = isFinalJobResult(event)
		}
	}

	h.mu.Unlock()

	for _, kind := range droppedKinds {
		h.observeDropped(kind)
	}

	for _, kind := range evictedKinds {
		h.observeDropped(kind)
	}

	if afterFinal != nil {
		h.logger.DebugwCtx(context.Background(), "", "Job event ignored after final result",
			"job", afterFinal.Name, "status", afterFinal.NewStatus)
	}

	if len(droppedKinds) > 0 || len(evictedKinds) > 0 {
		h.logger.WarnwCtx(context.Background(), "", "Parking limit reached, job events evicted or dropped",
			"job", event.Name, "status", event.NewStatus, "evicted", len(evictedKinds), "dropped", len(droppedKinds))
	}

	h.signalParked()
}

// evictLocked evicts one Job without a recorded result (with its parked events)
func (h *Hub) evictLocked() ([]*contracts.JobStatusChange, bool) {
	for i, name := range h.parkedOrder {
		entry, ok := h.parked[name]
		if !ok {
			continue
		}

		if entry.final {
			continue
		}

		evicted := make([]*contracts.JobStatusChange, 0, 2)
		if entry.add != nil {
			evicted = append(evicted, entry.add)
		}

		if entry.last != nil {
			evicted = append(evicted, entry.last)
		}

		delete(h.parked, name)
		h.parkedOrder = append(h.parkedOrder[:i], h.parkedOrder[i+1:]...)

		return evicted, true
	}

	return nil, false
}

// observeDropped counts real losses only
func (h *Hub) observeDropped(kind string) {
	if h.metrics == nil || h.metrics.JobEventsDropped == nil {
		return
	}

	h.metrics.JobEventsDropped.WithLabelValues(kind).Inc()
}

// PublishActionEvent publishes an Action change event
func (h *Hub) PublishActionEvent(diff *actiondiff.ActionCRDDiff) {
	select {
	case h.ActionEvents <- diff:
		return

	default:
	}

	h.logger.WarnwCtx(context.Background(), "", "Action events channel full, dropping event")
}

// jobEventKind is the metric class of an event: a final result or an intermediate state
func jobEventKind(event *contracts.JobStatusChange) string {
	if isFinalJobResult(event) {
		return jobEventKindTerminal
	}

	return jobEventKindIntermediate
}

// isFinalJobResult marks a final execution result (after it the slot is not held and the
// outcome will not change)
func isFinalJobResult(event *contracts.JobStatusChange) bool {
	return contracts.IsFinalJobResult(event.NewStatus, event.FailedPods, event.BackoffLimit)
}

// subscriberName is the subscriber name used by the label
func subscriberName(subscriber contracts.JobEventHandler) string {
	name := fmt.Sprintf("%T", subscriber)
	if name == "" {
		return "unknown"
	}

	return strings.TrimPrefix(name, "*")
}
