package actionexecution

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	aestatus "github.com/kretto-io/kretto/internal/actionexecutionstatus"
	"github.com/kretto-io/kretto/internal/contracts"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/observability"
	"github.com/kretto-io/kretto/system/ttlmap"
)

const (
	jobEventComponentName = "k8s_controller_job_event"

	// jobEventQueueSize is how many events may wait for handling without blocking the hub goroutine
	jobEventQueueSize = 4096

	// jobEventDrainLimit caps how many events are delivered on shutdown
	jobEventDrainLimit = 256

	// jobEventBatchLimit caps how many events are merged into one batch:
	jobEventBatchLimit = 512

	// actionExecutionExistsTTL is how long we remember that the record already exists
	actionExecutionExistsTTL = 10 * time.Minute

	// actionExecutionExistsLimit caps the hint size (pod memory)
	actionExecutionExistsLimit = 10000
)

// JobEventHandler handles Job status change events
type JobEventHandler struct {
	client    client.Client
	apiReader client.Reader
	logger    log.Logger
	metrics   *observability.MetricsManager

	queue chan *contracts.JobStatusChange

	storeOnce sync.Once
	existing  *ttlmap.Map[string, struct{}]

	stopped   atomic.Bool
	startOnce sync.Once
}

// NewJobEventHandler creates a new Job event handler
func NewJobEventHandler(cli client.Client, apiReader client.Reader, logger log.Logger, metrics *observability.MetricsManager) *JobEventHandler {
	return &JobEventHandler{
		client:    cli,
		apiReader: apiReader,
		logger:    logger.WithComponent(jobEventComponentName),
		metrics:   metrics,
		queue:     make(chan *contracts.JobStatusChange, jobEventQueueSize),
	}
}

// existsStore is the record existence hint, created lazily
func (h *JobEventHandler) existsStore() *ttlmap.Map[string, struct{}] {
	h.storeOnce.Do(func() {
		if h.existing == nil {
			h.existing = ttlmap.New[string, struct{}](ttlmap.Options[string, struct{}]{
				TTL:      actionExecutionExistsTTL,
				Capacity: actionExecutionExistsLimit,
			})
		}
	})

	return h.existing
}

// Start launches the event queue processing
func (h *JobEventHandler) Start(ctx context.Context) {
	h.startOnce.Do(func() {
		go h.run(ctx)
	})
}

// run is the only consumer of the queue
func (h *JobEventHandler) run(ctx context.Context) {
	defer h.stopped.Store(true)

	for {
		select {
		case event := <-h.queue:
			batch, _ := h.collectBatch(event, jobEventBatchLimit)
			h.handleBatch(batch)

		case <-ctx.Done():
			h.drain()

			return
		}
	}
}

// drain delivers the queue remainder on shutdown (within the budget)
func (h *JobEventHandler) drain() {
	for budget := jobEventDrainLimit; budget > 0; budget-- {
		select {
		case event := <-h.queue:
			batch, taken := h.collectBatch(event, budget)
			h.handleBatch(batch)

			budget -= taken

		default:
			return
		}
	}
}

// collectBatch gathers a batch of events: the first is already received, the rest are taken
// from the queue without waiting (at most limit of them)
func (h *JobEventHandler) collectBatch(first *contracts.JobStatusChange, limit int) (map[types.NamespacedName]*contracts.JobStatusChange, int) {
	batch := map[types.NamespacedName]*contracts.JobStatusChange{eventKey(first): first}
	taken := 1

	for taken < limit {
		select {
		case event := <-h.queue:
			taken++

			key := eventKey(event)
			existing, ok := batch[key]
			if !ok {
				batch[key] = event

				continue
			}

			batch[key] = coalesceEvent(existing, event)

		default:
			return batch, taken
		}
	}

	return batch, taken
}

// handleBatch applies a batch
func (h *JobEventHandler) handleBatch(batch map[types.NamespacedName]*contracts.JobStatusChange) {
	for _, event := range batch {
		h.handleEvent(event)
	}
}

// HandleJobEvent queues the event. When the queue is full or the worker is stopped, the
// event is handled synchronously
func (h *JobEventHandler) HandleJobEvent(event *contracts.JobStatusChange) {
	if event == nil {
		return
	}

	if !h.stopped.Load() {
		select {
		case h.queue <- event:
			return

		default:
		}
	}

	h.handleEvent(event)
}

// handleEvent applies the event to the ActionExecution
func (h *JobEventHandler) handleEvent(event *contracts.JobStatusChange) {
	ctx := observability.RestoreTracingContext(event.TraceState)

	newState, final := h.executionStateForEvent(ctx, event)

	namespacedName := types.NamespacedName{
		Name:      event.Name,
		Namespace: conf.Config.Kubernetes.Namespace,
	}

	action := &actionv1.Action{}
	err := h.client.Get(ctx, types.NamespacedName{
		Name:      event.JobType,
		Namespace: conf.Config.Kubernetes.Namespace,
	}, action)

	if err != nil {
		if k8s_errors.IsNotFound(err) {
			h.logger.WarnwCtx(ctx, "", "Parent Action not found, skipping job event", "action", event.JobType, "job", event.Name)

			return
		}
		h.logger.ErrorwCtx(ctx, "", "Failed to get Action before create ActionExecution", "action", event.JobType, "error", err)

		return
	}

	annotations := observability.InjectTraceStateToAnnotations(event.TraceState, nil)

	taskID := event.TaskID
	if taskID == "" {
		taskID = event.Name
	}

	// The CRD does not exist: create it and update the status
	actionExec := actionv1.ActionExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:        event.Name,
			Namespace:   conf.Config.Kubernetes.Namespace,
			Annotations: annotations,
		},
		Spec: actionv1.ActionExecutionSpec{
			ID:        taskID,
			JobName:   event.Name,
			StartTime: &metav1.Time{Time: event.StartTime},
			ParentRef: corev1.LocalObjectReference{
				Name: event.JobType,
			},
		},
	}

	exists := h.existsStore()

	applyExisting := func(key types.NamespacedName) bool {
		exec := &actionv1.ActionExecution{
			ObjectMeta: metav1.ObjectMeta{
				Name:      key.Name,
				Namespace: key.Namespace,
			},
		}

		becameUnknown, err := h.applyStatus(ctx, exec, false, event, newState, final)
		if err != nil {
			if k8s_errors.IsNotFound(err) {
				// The record was deleted (retention/manual): the hint is stale, Create is needed
				exists.Delete(event.Name)

				return false
			}

			h.logger.ErrorwCtx(ctx, "", "Failed to patch ActionExecution status", "name", event.Name, "error", err)

			return true
		}

		exists.Set(event.Name, struct{}{})
		h.observeUnknown(becameUnknown)

		return true
	}

	createAndPatch := func() (done, alreadyExists bool) {
		if err := h.client.Create(ctx, &actionExec); err != nil {
			if k8s_errors.IsAlreadyExists(err) {
				return false, true
			}

			h.logger.ErrorwCtx(ctx, "", "Failed to create ActionExecution", "error", err)

			return true, false
		}

		exists.Set(event.Name, struct{}{})

		becameUnknown, err := h.applyStatus(ctx, &actionExec, true, event, newState, final)
		if err != nil {
			h.logger.ErrorwCtx(ctx, "", "Failed to patch ActionExecution status", "name", event.Name, "error", err)

			return true, false
		}

		h.observeUnknown(becameUnknown)

		return true, false
	}

	// A single retry closes the rare race "the record was deleted between Create and update"
	for attempt := 0; attempt < 2; attempt++ {
		// The "record already exists" hint
		if _, known := exists.Get(event.Name); known && applyExisting(namespacedName) {
			return
		}

		done, alreadyExists := createAndPatch()
		if done {
			return
		}

		if !alreadyExists {
			return
		}

		exists.Set(event.Name, struct{}{})

		if applyExisting(namespacedName) {
			return
		}
	}

	h.logger.WarnwCtx(ctx, "", "ActionExecution is missing after repeated Create/Update races", "name", event.Name)
}

// resultStateForJobStatus maps a Job status to an execution outcome
func resultStateForJobStatus(jobStatus contracts.JobStatus) actionv1.ExecutionState {
	switch jobStatus {
	case kube.JobSucceeded:
		return actionv1.ExecutionSucceeded

	case kube.JobFailedDeadline:
		return actionv1.ExecutionFailedDeadline

	case kube.JobFailedInfra:
		return actionv1.ExecutionFailedInfra

	case kube.JobFailed:
		return actionv1.ExecutionFailed

	case kube.JobDeleted, kube.JobDeletedTTL:
		return actionv1.ExecutionUnknown
	}

	return actionv1.ExecutionInProgress
}

// executionStateForEvent decides the ActionExecution state, whether the result is final and
// the attempt the Job finished in (final events only; 0 means the attempt is unknown).
func (h *JobEventHandler) executionStateForEvent(ctx context.Context, event *contracts.JobStatusChange) (actionv1.ExecutionState, bool) {
	switch event.NewStatus {
	case kube.JobSucceeded, kube.JobFailedDeadline, kube.JobFailedInfra:
		return resultStateForJobStatus(event.NewStatus), true

	case kube.JobFailed:
		// For Failed, finality depends on the Job retry budget being exhausted
		job, known := h.jobSnapshot(ctx, event)
		if known && isFinalFailedJob(backoffLimitOf(job), kube.JobFailedCount(job)) {
			return actionv1.ExecutionFailed, true
		}

		return actionv1.ExecutionInProgress, false

	case kube.JobDeleted, kube.JobDeletedTTL:
		return actionv1.ExecutionUnknown, false
	}

	return actionv1.ExecutionInProgress, false
}

// jobSnapshot reads the Job of the event: the retry budget and the finishing attempt come from it
func (h *JobEventHandler) jobSnapshot(ctx context.Context, event *contracts.JobStatusChange) (*batchv1.Job, bool) {
	job := &batchv1.Job{}

	if err := h.client.Get(ctx, types.NamespacedName{
		Name:      event.Name,
		Namespace: conf.Config.Kubernetes.Namespace,
	}, job); err != nil {
		h.logger.WarnwCtx(ctx, "", "Failed to get Job for event", "name", event.Name, "error", err)

		return nil, false
	}

	return job, true
}

// mergeStatus applies the event to the ActionExecution status
func (h *JobEventHandler) mergeStatus(exec *actionv1.ActionExecution, event *contracts.JobStatusChange, newState actionv1.ExecutionState, final bool) bool {
	// The result is recorded and immutable
	if exec.Status.Outcome != nil {
		return false
	}

	// Only an actual transition of the record to Unknown counts as an outcome loss
	becameUnknown := newState == actionv1.ExecutionUnknown && exec.Status.State != actionv1.ExecutionUnknown

	exec.Status.State = newState

	if newState == actionv1.ExecutionUnknown && exec.Status.DeletedAt == nil {
		now := metav1.Now()
		exec.Status.DeletedAt = &now
	}

	// Spec.StartTime is set once when the CRD is created. When it is missing (old CRDs), the
	// current event LastStartTime becomes the base for Duration.
	if exec.Spec.StartTime == nil && !event.StartTime.IsZero() {
		exec.Spec.StartTime = &metav1.Time{Time: event.StartTime}
	}

	if !event.StartTime.IsZero() && (exec.Status.LastStartTime == nil || event.StartTime.After(exec.Status.LastStartTime.Time)) {
		exec.Status.LastStartTime = &metav1.Time{Time: event.StartTime}
	}

	// The result passport: finish time, duration and reason, unrecoverable once the Job is gone
	if final {
		exec.Status.Outcome = newExecutionOutcome(event, exec.Spec.StartTime)
	}

	// For intermediate events the attempt is the current/next one (FailedCount+1); for a final
	// event it is the one the Job finished in (taken from the object, not the lagging counter).
	newAttempt := ptr.To(event.FailedCount + 1)
	if final && event.Attempts > 0 {
		newAttempt = ptr.To(event.Attempts)
	}

	if exec.Status.AttemptNumber == nil || *newAttempt >= *exec.Status.AttemptNumber {
		exec.Status.AttemptNumber = newAttempt
	}

	return becameUnknown
}

// observeUnknown — the record was actually moved to Unknown without an outcome (Deleted/DeletedTTL event)
func (h *JobEventHandler) observeUnknown(becameUnknown bool) {
	if !becameUnknown || h.metrics == nil || h.metrics.ActionExecutionUnknown == nil {
		return
	}

	h.metrics.ActionExecutionUnknown.WithLabelValues("event_deleted").Inc()
}

// applyStatus is the single path that writes the status
func (h *JobEventHandler) applyStatus(ctx context.Context, exec *actionv1.ActionExecution, hasBase bool, event *contracts.JobStatusChange, newState actionv1.ExecutionState, final bool) (bool, error) {
	becameUnknown := false

	_, err := aestatus.Apply(ctx, h.apiReader, h.client, exec, aestatus.Intent{
		Writer:  aestatus.WriterEvent,
		HasBase: hasBase,
		Mutate: func(fresh *actionv1.ActionExecution) {
			becameUnknown = h.mergeStatus(fresh, event, newState, final)
		},
	})

	return becameUnknown, err
}

// newExecutionOutcome builds the result passport from a status event
func newExecutionOutcome(event *contracts.JobStatusChange, startTime *metav1.Time) *actionv1.ExecutionOutcome {
	outcome := &actionv1.ExecutionOutcome{Reason: event.NewReason}

	if !event.FinishedAt.IsZero() {
		outcome.FinishedAt = &metav1.Time{Time: event.FinishedAt}
	}

	switch {
	case event.Duration > 0:
		outcome.Duration = &actionv1.Duration{Duration: event.Duration}

	case outcome.FinishedAt != nil && startTime != nil && outcome.FinishedAt.After(startTime.Time):
		outcome.Duration = &actionv1.Duration{Duration: outcome.FinishedAt.Sub(startTime.Time)}
	}

	return outcome
}

// newExecutionOutcomeFromJob builds the result passport from the actual Job state
func newExecutionOutcomeFromJob(job *batchv1.Job, jobState contracts.JobStatus, startTime *metav1.Time) *actionv1.ExecutionOutcome {
	outcome := &actionv1.ExecutionOutcome{}

	if jobState == kube.JobFailed || jobState == kube.JobFailedDeadline {
		outcome.Reason = kube.GetJobFailureReason(job)
	}

	if finishedAt := kube.CompletionTimeJob(job); !finishedAt.IsZero() {
		outcome.FinishedAt = &metav1.Time{Time: finishedAt}
	}

	duration := kube.DurationJob(job, jobState)

	switch {
	case duration > 0:
		outcome.Duration = &actionv1.Duration{Duration: duration}

	case outcome.FinishedAt != nil && startTime != nil && outcome.FinishedAt.After(startTime.Time):
		outcome.Duration = &actionv1.Duration{Duration: outcome.FinishedAt.Sub(startTime.Time)}
	}

	return outcome
}

// backoffLimitOf returns the Job retry budget (nil means 0, as in batchv1.JobSpec)
func backoffLimitOf(job *batchv1.Job) int32 {
	if job == nil || job.Spec.BackoffLimit == nil {
		return 0
	}

	return *job.Spec.BackoffLimit
}

// eventKey is the coalescing key: one event belongs to one ActionExecution record
func eventKey(event *contracts.JobStatusChange) types.NamespacedName {
	return types.NamespacedName{
		Name:      event.Name,
		Namespace: conf.Config.Kubernetes.Namespace,
	}
}

// coalesceEvent decides what to apply from two events of one execution. The fresher state
// overrides the earlier one, but the final result is never lost: a status that already is an
// outcome, and Failed (which may turn out final once the retry budget is exhausted), are not
// displaced by later intermediate events or by the Job deletion on TTL
func coalesceEvent(existing, incoming *contracts.JobStatusChange) *contracts.JobStatusChange {
	switch {
	case isResultStatus(existing.NewStatus) && !isResultStatus(incoming.NewStatus):
		return existing

	case existing.NewStatus == kube.JobFailed && isDeletedStatus(incoming.NewStatus):
		return existing
	}

	return incoming
}

// isResultStatus marks a Job status that already carries an execution outcome
func isResultStatus(status contracts.JobStatus) bool {
	switch status {
	case kube.JobSucceeded, kube.JobFailedDeadline, kube.JobFailedInfra:
		return true
	}

	return false
}

// isDeletedStatus marks the Job deletion status (TTL included)
func isDeletedStatus(status contracts.JobStatus) bool {
	return status == kube.JobDeleted || status == kube.JobDeletedTTL
}
