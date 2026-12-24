package statusengine

import "github.com/kretto-io/kretto/internal/contracts"

// Source is the observation source that proposed the status change
type Source int

// Inputs are the data of the linear transition decision
type Inputs struct {
	Source Source

	// Current status in the cache
	Old contracts.JobStatus

	// Status proposed by the source
	Proposed contracts.JobStatus

	// Facts about the Job
	Failed int32
	Active int32
}

// Outcome is the result of the transition decision
type Outcome struct {
	// Final status after the rules are applied
	Status contracts.JobStatus

	// true when the status changed
	Changed bool

	// Reason of the change
	Reason string
}

const (
	// SourceJob is an observation of the Job controller itself (Job informer)
	SourceJob Source = iota

	// SourcePod is an observation of the Pod controller
	SourcePod

	// SourceEvent is an observation of the Event controller
	SourceEvent

	// SourceWatchdog is the verdict of the watchdog for Jobs that never started
	SourceWatchdog

	reasonNoop              = "noop"               // old == proposed
	reasonAbsorbing         = "absorbing"          // an external source does not move a finished Job
	reasonRetry             = "retry"              // Failed/FailedInit → Running while a retry is active
	reasonFailedCreateGuard = "failedcreate-guard" // FailedCreate does not degrade into a non-terminal status
	reasonRunningDowngrade  = "running-downgrade"  // Running → Pending/PendingError is forbidden
	reasonNotAllowed        = "not-allowed"        // the table forbids the transition
	reasonAccepted          = "accepted"           // the transition is allowed
	reasonObservedOutcome   = "observed-outcome"
)

// Transition is the single place where the old → proposed decision is made.
//
// The rules run strictly in order, each as a separate step. The source decides which
// steps apply: Job controller observations see retry/FailedCreate, while external sources
// (pod/event) are limited by the absorbing statuses and the ban on downgrading Running.
// Only UPDATE transitions are governed
func Transition(in Inputs) Outcome {
	old, proposed := in.Old, in.Proposed

	// 1. Unchanged status → no-op
	if old == proposed {
		return Outcome{
			Status: old,
			Reason: reasonNoop,
		}
	}

	// 2. Absorbing terminal statuses are not moved by late observations. The exception is the
	// Job controller deletion: an update with a deletionTimestamp must drive the Job to
	// Deleted/DeletedTTL, otherwise the kretto/job-cleanup finalizer never comes off. Late
	// updates of the Job itself (for example the watchdog annotation patch, where GetJobStatus
	// proposes Running) are dropped silently, without a "Rejected job status transition" WARN
	if isAbsorbing(old) {
		deleting := in.Source == SourceJob && old != contracts.JobDeleted && (proposed == contracts.JobDeleted || proposed == contracts.JobDeletedTTL)

		if !deleting {
			return Outcome{
				Status: old,
				Reason: reasonAbsorbing,
			}
		}
	}

	// 3. Retry (Job controller only): the Job failed but k8s starts a new pod
	if in.Source == SourceJob && (old == contracts.JobFailed || old == contracts.JobFailedInit) && proposed == contracts.JobRunning && in.Failed > 0 && in.Active > 0 {
		return Outcome{
			Status:  contracts.JobRetrying,
			Changed: true,
			Reason:  reasonRetry,
		}
	}

	// 4. FailedCreate does not degrade into a non-terminal status (Job controller only):
	//    the Job fields (Active/Ready/StartTime) do not reflect the pod creation error
	if in.Source == SourceJob && old == contracts.JobFailedCreate && !contracts.IsTerminalJobStatus(proposed) {
		return Outcome{
			Status: old,
			Reason: reasonFailedCreateGuard,
		}
	}

	// 5. Never downgrade Running → Pending/PendingError (the retry race)
	if in.Source != SourceJob && old == contracts.JobRunning && (proposed == contracts.JobPending || proposed == contracts.JobPendingError) {
		return Outcome{
			Status: old,
			Reason: reasonRunningDowngrade,
		}
	}

	// 6. An observed outcome is a fact, not a request for a transition. A pod may live less
	// than a second and the pod object (like Job.status.active) goes Pending → Succeeded,
	// skipping Running: the intermediate phase never happened in the cluster. Such an outcome
	// comes from the Job conditions and the table must not cancel it, or the status would stay
	// intermediate forever. The table below navigates the derived statuses
	if in.Source == SourceJob && contracts.IsObservedOutcome(proposed) && !isAbsorbing(old) {
		return Outcome{
			Status:  proposed,
			Changed: true,
			Reason:  reasonObservedOutcome,
		}
	}

	// 7. The transition table is the last and most general filter
	if !contracts.IsTransitionAllowed(old, proposed) {
		return Outcome{
			Status: old,
			Reason: reasonNotAllowed,
		}
	}

	// 8. The transition is allowed
	return Outcome{
		Status:  proposed,
		Changed: true,
		Reason:  reasonAccepted,
	}
}

// isAbsorbing reports statuses an external source (pod/event) must not move: the Job is
// already finished or deleted
func isAbsorbing(s contracts.JobStatus) bool {
	switch s {
	case contracts.JobFailedDeadline, contracts.JobFailedInfra, contracts.JobSucceeded, contracts.JobDeleted, contracts.JobDeletedTTL:
		return true
	}

	return false
}

// String returns the observation source name used by the logs
func (s Source) String() string {
	switch s {
	case SourceJob:
		return "job"

	case SourcePod:
		return "pod"

	case SourceEvent:
		return "event"

	case SourceWatchdog:
		return "watchdog"
	}

	return "unknown"
}
