package statusengine

import (
	"context"
	"fmt"
	"sync"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/kretto-io/kretto/internal/contracts"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/durationfmt"
)

// Publisher publishes canonical events (implemented by hub.Hub)
type Publisher interface {
	PublishJobEvent(event *contracts.JobStatusChange)
}

// Observation is a raw observation from one of the informers
type Observation struct {
	Key       string // namespace/name Job
	Source    Source
	EventType string // contracts.EventTypeAdd/Update/Delete (SourceJob only)

	Name        string
	TaskID      string
	JobType     string
	CronJobName string
	Trigger     string
	StartTime   time.Time
	Replaced    bool
	TraceState  map[string]string

	// Used by the [JOB RETRY]/[JOB FAILED] attempt logs of SourceJob
	BackoffLimit int32

	// ProposedStatus/ProposedReason is the ready proposal of the source
	ProposedStatus contracts.JobStatus
	ProposedReason string

	// Raw object of the source (one of the fields is filled)
	Job   *batchv1.Job
	Pod   *corev1.Pod
	Event *corev1.Event
}

// stateEntry is the cached status of one Job key
type stateEntry struct {
	status contracts.JobStatus
	reason string

	// replaced marks a Job the worker flagged as replaceable
	replaced bool

	// failures counts the transitions of the Job into Failed
	failures int32

	// multipod means the Job runs more than one pod (parallelism/completions > 1)
	multipod bool
}

// Engine is the status engine: the only owner of the status cache and the only place
// where a transition is decided and the canonical event is published
type Engine struct {
	mu     sync.RWMutex
	state  map[string]stateEntry
	pub    Publisher
	logger log.Logger
}

// NewEngine creates the status engine
func NewEngine(pub Publisher, logger log.Logger) *Engine {
	return &Engine{
		state:  make(map[string]stateEntry),
		pub:    pub,
		logger: logger,
	}
}

// Observe is the single entry point for every controller. It returns the canonical change
// (or nil) so the controller can act on the finalizer; publishing to the Hub is done by the
// engine itself
func (e *Engine) Observe(obs Observation) *contracts.JobStatusChange {
	e.mu.Lock()
	defer e.mu.Unlock()

	if obs.Source == SourceJob {
		return e.observeJob(obs)
	}

	return e.observeExternal(obs)
}

// Len returns the number of Jobs in the cache
func (e *Engine) Len() int {
	e.mu.RLock()
	defer e.mu.RUnlock()

	return len(e.state)
}

// Get returns the current status of the Job key
func (e *Engine) Get(key string) (contracts.JobStatus, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()

	entry, ok := e.state[key]

	return entry.status, ok
}

// Reason returns the reason of the current Job status (for example the FailedCreate category:
// ServiceAccountNotFound / QuotaExceeded / DeniedByAdmission)
func (e *Engine) Reason(key string) (string, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()

	entry, ok := e.state[key]

	return entry.reason, ok
}

// jobStatusReason is the reason k8s reports for a Job status
func jobStatusReason(status contracts.JobStatus, job *batchv1.Job) string {
	if status == contracts.JobFailed || status == contracts.JobFailedDeadline {
		return kube.GetJobFailureReason(job)
	}

	return ""
}

// observeJob handles an observation of the Job controller (add/update/delete)
func (e *Engine) observeJob(obs Observation) *contracts.JobStatusChange {
	entry, known := e.state[obs.Key]
	proposed := jobProposal(obs.Job)

	switch obs.EventType {
	case contracts.EventTypeDelete:
		delete(e.state, obs.Key)

		// Drop DeletedTTL → Deleted (the object is already being removed by TTL)
		if entry.status == contracts.JobDeletedTTL && proposed == contracts.JobDeleted {
			return nil
		}

		return e.emit(obs, entry.status, proposed, entry.reason, "", 0)

	case contracts.EventTypeAdd:
		e.state[obs.Key] = stateEntry{
			status:   proposed,
			reason:   jobStatusReason(proposed, obs.Job),
			replaced: obs.Replaced,
			multipod: kube.IsMultipodJob(obs.Job),
		}

		// An add always publishes "" → proposed (terminal statuses included)
		return e.emit(obs, "", proposed, "", "", obs.Job.Status.Failed)

	default: //update
		// Deduplication: the status did not change
		if known && entry.status == proposed {
			multipod := kube.IsMultipodJob(obs.Job)

			if entry.replaced != obs.Replaced || entry.multipod != multipod {
				entry.replaced = obs.Replaced
				entry.multipod = multipod
				e.state[obs.Key] = entry
			}

			return nil
		}

		out := Transition(Inputs{
			Source:   SourceJob,
			Old:      entry.status,
			Proposed: proposed,
			Failed:   obs.Job.Status.Failed,
			Active:   obs.Job.Status.Active,
		})

		if !out.Changed {
			e.logRejected(obs, out, proposed)

			return nil
		}

		// Failure counter: ++ on every transition into Failed
		failures := entry.failures
		if out.Status == contracts.JobFailed {
			failures++
		}

		e.state[obs.Key] = stateEntry{
			status:   out.Status,
			reason:   jobStatusReason(out.Status, obs.Job),
			replaced: obs.Replaced,
			failures: failures,
			multipod: kube.IsMultipodJob(obs.Job),
		}

		change := e.emit(obs, entry.status, out.Status, entry.reason, "", obs.Job.Status.Failed)

		e.logAttempts(obs, out.Status, failures)

		return change
	}
}

// observeExternal handles a pod/event observation (always update semantics)
func (e *Engine) observeExternal(obs Observation) *contracts.JobStatusChange {
	entry, _ := e.state[obs.Key]

	var proposed contracts.JobStatus
	var reason string
	var ok bool

	switch obs.Source {
	case SourcePod:
		proposed, reason, ok = podProposal(obs.Pod)

	case SourceEvent:
		proposed, reason, ok = eventProposal(obs.Event)

	case SourceWatchdog:
		// The watchdog of Jobs that never started
		proposed, reason, ok = obs.ProposedStatus, obs.ProposedReason, obs.ProposedStatus != ""

	default:
		return nil
	}

	if !ok {
		return nil
	}

	if obs.Source != SourceJob && entry.multipod && isPodLevelFailure(proposed) {
		return nil
	}

	out := Transition(Inputs{
		Source:   obs.Source,
		Old:      entry.status,
		Proposed: proposed,
	})

	if !out.Changed {
		e.logRejected(obs, out, proposed)

		return nil
	}

	obs.Replaced = obs.Replaced || entry.replaced

	e.state[obs.Key] = stateEntry{
		status:   out.Status,
		reason:   reason,
		replaced: obs.Replaced,
		failures: entry.failures,
		multipod: entry.multipod,
	}

	return e.emit(obs, entry.status, out.Status, entry.reason, reason, 0)
}

// emit builds the canonical JobStatusChange and publishes it
func (e *Engine) emit(obs Observation, old, newStatus contracts.JobStatus, oldReason, newReason string, failedCount int32) *contracts.JobStatusChange {
	// For the Job controller the failure reason comes from the JobFailed condition
	if obs.Source == SourceJob && (newStatus == contracts.JobFailed || newStatus == contracts.JobFailedDeadline) {
		newReason = kube.GetJobFailureReason(obs.Job)
	}

	change := &contracts.JobStatusChange{
		TaskID:       obs.TaskID,
		Name:         obs.Name,
		JobType:      obs.JobType,
		EventType:    obs.EventType,
		CronjobName:  obs.CronJobName,
		Trigger:      obs.Trigger,
		OldStatus:    old,
		NewStatus:    newStatus,
		StartTime:    eventStartTime(obs),
		FailedCount:  failedCount,
		OldReason:    oldReason,
		NewReason:    newReason,
		TraceState:   obs.TraceState,
		Replaced:     obs.Replaced,
		BackoffLimit: obs.BackoffLimit,
		FailedPods:   kube.JobFailedCount(obs.Job),
		Parallelism:  observedParallelism(obs.Job),
	}

	// Duration is computed for every terminal status (not only Succeeded):
	// contracts.DurationJob returns 0 when there is nothing to compute it from
	if contracts.IsTerminalJobStatus(newStatus) {
		change.Duration = kube.DurationJob(obs.Job, newStatus)
		change.FinishedAt = kube.CompletionTimeJob(obs.Job)

		change.Attempts = kube.AttemptsJob(obs.Job, newStatus)

		// A terminal status may arrive without the k8s completion condition: an infra failure
		// (the object verdict) or a Failed derived from the counters before FailureTarget is
		// published. The result passport in ActionExecution is written once, so an empty finish
		// time cannot be recovered later: the verdict moment is used (fractions of a second off).
		if change.FinishedAt.IsZero() && (newStatus == contracts.JobFailedInfra || contracts.IsObservedOutcome(newStatus)) {
			change.FinishedAt = time.Now()
		}
	}

	e.logChange(change)

	if e.pub != nil && newStatus != contracts.JobDeletedTTL {
		e.pub.PublishJobEvent(change)
	}

	return change
}

// logChange logs the status change
func (e *Engine) logChange(change *contracts.JobStatusChange) {
	if e.logger == nil {
		return
	}

	ctx := context.Background()

	if (change.NewStatus == contracts.JobFailed || change.NewStatus == contracts.JobFailedDeadline) && change.NewReason == "" {
		e.logger.WarnwCtx(ctx, "", "[JOB FAILED] outcome reason is unknown", "name", change.Name, "failedCount", change.FailedCount)
	}

	switch change.NewStatus {
	case contracts.JobSucceeded:
		e.logger.InfowCtx(ctx, "", "[JOB SUCCESS] completed successfully", "name", change.Name, "duration", durationfmt.Format(change.Duration))

	case contracts.JobFailedInit:
		e.logger.WarnwCtx(ctx, "", "[JOB FAILED INIT] was failed", "name", change.Name)

	case contracts.JobFailedInfra:
		e.logger.WarnwCtx(ctx, "", "[JOB FAILED INFRA] execution did not start", "name", change.Name, "reason", change.NewReason)

	case contracts.JobFailedCreate:
		e.logger.WarnwCtx(ctx, "", "[JOB FAILED CREATE] pod creation failed", "name", change.Name, "reason", change.NewReason)

	case contracts.JobCreated:
		if change.OldStatus != contracts.JobSuspended {
			e.logger.InfowCtx(ctx, "", "[JOB CREATED] was created", "name", change.Name)
		}

	case contracts.JobDeleted:
		e.logger.InfowCtx(ctx, "", "[JOB DELETED] was deleted", "name", change.Name)

	case contracts.JobDeletedTTL:
		e.logger.InfowCtx(ctx, "", "[JOB DELETED] was deleted by TTL", "name", change.Name)

	case contracts.JobRetrying:
		e.logger.InfowCtx(ctx, "", "[JOB RETRYING] Job controller retry in progress", "name", change.Name)

	case contracts.JobCompleting:
		e.logger.InfowCtx(ctx, "", "[JOB COMPLETING] Job completing", "name", change.Name)

	case contracts.JobSuspended:
		e.logger.InfowCtx(ctx, "", "[JOB SUSPENDED] job suspended", "name", change.Name)
	}

	if change.OldStatus != change.NewStatus && change.OldStatus != "" {
		e.logger.InfowCtx(ctx, "", "[JOB STATUS CHANGE]", "name", change.Name, "old_status", change.OldStatus, "new_status", change.NewStatus)
	}
}

// logAttempts logs the attempt progress of the Job controller
func (e *Engine) logAttempts(obs Observation, status contracts.JobStatus, failures int32) {
	if e.logger == nil || obs.Source != SourceJob {
		return
	}

	ctx := context.Background()
	totalAttempts := obs.BackoffLimit + 1

	switch status {
	case contracts.JobRetrying:
		e.logger.InfowCtx(ctx, "", "[JOB RETRY]", "name", obs.Name, "attempt", fmt.Sprintf("%d/%d", failures+1, totalAttempts))

	case contracts.JobFailed:
		if obs.BackoffLimit > 0 && failures <= totalAttempts {
			e.logger.WarnwCtx(ctx, "", "[JOB FAILED] was failed", "name", obs.Name, "failures", failures, "backoffLimit", obs.BackoffLimit)
		}
	}
}

// logRejected logs a dropped transition: the source saw a valid update, the engine did not
func (e *Engine) logRejected(obs Observation, out Outcome, proposed contracts.JobStatus) {
	if e.logger == nil {
		return
	}

	switch out.Reason {
	case reasonNoop, reasonAbsorbing, reasonAccepted:
		// Expected cases: the event is stale or changes nothing
		return

	case reasonNotAllowed:
		ctx := context.Background()

		// The Job is not ready yet (job.Status.Ready is briefly 0): an expected case
		if obs.Source == SourceJob && proposed == contracts.JobCreated {
			e.logger.DebugwCtx(ctx, "", "Keeping old status for transient not-ready job", "key", obs.Key, "old_status", out.Status, "new_status", proposed)
			return
		}

		e.logger.WarnwCtx(ctx, "", "Rejected job status transition - keeping old status", "source", obs.Source.String(), "key", obs.Key, "old_status", out.Status, "new_status", proposed, "reason", out.Reason)

	case reasonRunningDowngrade, reasonFailedCreateGuard:
		// Expected: the retry race (Running → Pending) and the FailedCreate degradation guard
		e.logger.DebugwCtx(context.Background(), "", "Keeping old status for expected race/guard", "source", obs.Source.String(), "key", obs.Key, "old_status", out.Status, "new_status", proposed, "reason", out.Reason)

	default:
		e.logger.DebugwCtx(context.Background(), "", "Keeping old status", "source", obs.Source.String(), "key", obs.Key, "old_status", out.Status, "new_status", proposed, "reason", out.Reason)
	}
}

// isPodLevelFailure marks a Job status reported by a single pod that does not decide the
// execution outcome: the pod could not be created (FailedCreate), could not start
// (PendingError) or crashed in an init container (FailedInit)
func isPodLevelFailure(s contracts.JobStatus) bool {
	return s == contracts.JobFailedInit || s == contracts.JobPendingError || s == contracts.JobFailedCreate
}

// observedParallelism is how many pods the observed Job holds
func observedParallelism(job *batchv1.Job) int32 {
	if job == nil {
		return 0
	}

	return kube.JobParallelism(job)
}

// eventStartTime is the start time used for the event
func eventStartTime(obs Observation) time.Time {
	if !obs.StartTime.IsZero() {
		return obs.StartTime
	}

	if obs.Pod != nil && !obs.Pod.CreationTimestamp.IsZero() {
		return obs.Pod.CreationTimestamp.Time
	}

	if obs.Job != nil && !obs.Job.CreationTimestamp.IsZero() {
		return obs.Job.CreationTimestamp.Time
	}

	if obs.Event != nil && !obs.Event.CreationTimestamp.IsZero() {
		return obs.Event.CreationTimestamp.Time
	}

	return time.Now()
}
