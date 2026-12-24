package contracts

import (
	"slices"
	"time"

	v1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
)

const (
	// JobCreated indicates the job has been created.
	JobCreated JobStatus = "Created"

	// JobPending indicates the job is pending.
	JobPending JobStatus = "Pending"

	// JobPendingError indicates the job is pending with errors.
	JobPendingError JobStatus = "PendingError"

	// JobRunning indicates the job is currently running.
	JobRunning JobStatus = "Running"

	// JobRunningInit indicates the job is running init containers.
	JobRunningInit JobStatus = "RunningInit"

	// JobSuspended indicates the job is suspending.
	JobSuspended JobStatus = "Suspended"

	// JobSucceeded indicates the job has completed successfully.
	JobSucceeded JobStatus = "Succeeded"

	// JobFailed indicates the job has failed.
	JobFailed JobStatus = "Failed"

	// JobFailedDeadline indicates the job failed due to deadline exceeded.
	JobFailedDeadline JobStatus = "FailedDeadline"

	// JobFailedInit indicates the job failed during init containers.
	JobFailedInit JobStatus = "FailedInit"

	// JobFailedInfra indicates the job did not start because of an infrastructure problem
	// (Job could not be created, pod never started): not a business failure and not a deadline
	JobFailedInfra JobStatus = "FailedInfra"

	// JobFailedCreate indicates the job failed because its pod could not be created (for example - SA not found)
	JobFailedCreate JobStatus = "FailedCreate"

	// JobDeleted indicates the job has been deleted.
	JobDeleted JobStatus = "Deleted"

	// JobDeletedTTL indicates the job was deleted after TTL expiration.
	JobDeletedTTL JobStatus = "DeletedTTL"

	// JobCompleting indicates the job is completing.
	JobCompleting JobStatus = "Completing"

	// JobRetrying indicates the job is retrying after a failure (Failed > 0, Active > 0).
	JobRetrying JobStatus = "Retrying"

	reasonDeadlineExceeded = "DeadlineExceeded"
)

// AllowedJobTransitions defines the allowed transitions between custom Job statuses.
// An empty string "" means the initial state (the job has not been seen in the cache yet).
var AllowedJobTransitions = map[JobStatus][]JobStatus{
	"":                {JobCreated, JobFailedCreate},
	JobCreated:        {JobPending, JobPendingError, JobRunning, JobRunningInit, JobCompleting, JobSucceeded, JobFailed, JobSuspended, JobDeleted, JobFailedDeadline, JobFailedInfra, JobFailedCreate},
	JobPending:        {JobRunning, JobRunningInit, JobCompleting, JobSucceeded, JobSuspended, JobPendingError, JobFailed, JobFailedInit, JobDeleted, JobFailedDeadline, JobFailedInfra, JobFailedCreate},
	JobPendingError:   {JobRunning, JobRunningInit, JobCompleting, JobSucceeded, JobSuspended, JobFailed, JobFailedInit, JobDeleted, JobFailedDeadline, JobFailedInfra, JobFailedCreate},
	JobRunning:        {JobSuspended, JobCompleting, JobSucceeded, JobFailed, JobFailedDeadline, JobDeleted},
	JobRunningInit:    {JobRunning, JobCompleting, JobSucceeded, JobSuspended, JobFailed, JobFailedInit, JobFailedDeadline, JobDeleted},
	JobSuspended:      {JobCreated, JobRunning, JobPending, JobPendingError, JobRunningInit, JobSucceeded, JobFailed, JobFailedDeadline, JobDeleted},
	JobCompleting:     {JobSucceeded, JobFailed, JobFailedDeadline, JobDeleted},
	JobSucceeded:      {JobDeleted, JobDeletedTTL},
	JobFailed:         {JobRetrying, JobRunning, JobSucceeded, JobDeleted, JobDeletedTTL, JobFailedDeadline},
	JobFailedDeadline: {JobDeleted, JobDeletedTTL},
	JobFailedInit:     {JobRetrying, JobRunning, JobRunningInit, JobSucceeded, JobFailed, JobFailedDeadline, JobDeleted},
	JobFailedCreate:   {JobCreated, JobPending, JobPendingError, JobRunning, JobRunningInit, JobSucceeded, JobFailed, JobFailedDeadline, JobFailedInfra, JobDeleted, JobDeletedTTL},
	JobFailedInfra:    {JobDeleted, JobDeletedTTL},
	JobRetrying:       {JobPending, JobPendingError, JobRunning, JobRunningInit, JobCompleting, JobSucceeded, JobFailed, JobFailedInit, JobFailedDeadline, JobDeleted},
	JobDeleted:        {}, // terminal
	JobDeletedTTL:     {JobDeleted},
}

// IsTransitionAllowed reports whether the transition from oldStatus to newStatus is allowed
func IsTransitionAllowed(oldStatus, newStatus JobStatus) bool {
	allowed, ok := AllowedJobTransitions[oldStatus]
	if !ok {
		// Unknown previous status: allow the transition
		return true
	}

	return slices.Contains(allowed, newStatus)
}

// IsTerminalJobStatus reports whether the given status is terminal
func IsTerminalJobStatus(s JobStatus) bool {
	switch s {
	case JobSucceeded, JobFailed, JobFailedDeadline, JobFailedInit, JobFailedCreate, JobFailedInfra, JobDeleted, JobDeletedTTL:
		return true
	}

	return false
}

// IsFinalJobResult reports that the status is the final execution result, not the current phase:
// after it the Job never returns to work and the result no longer changes
func IsFinalJobResult(state JobStatus, failedCount, backoffLimit int32) bool {
	switch state {
	case JobSucceeded, JobFailedDeadline, JobFailedInfra, JobDeleted, JobDeletedTTL:
		return true

	case JobFailed:
		return failedCount > backoffLimit
	}

	return false
}

// BackoffLimitOf returns the Job retry budget (nil means 0, as in batchv1.JobSpec)
func BackoffLimitOf(job *v1.Job) int32 {
	if job == nil || job.Spec.BackoffLimit == nil {
		return 0
	}

	return *job.Spec.BackoffLimit
}

// JobFailedCount returns the number of failed attempts so far: status.failed plus
// pods k8s has not counted yet (uncountedTerminatedPods.failed — the completion condition
// is published before the counter)
func JobFailedCount(job *v1.Job) int32 {
	if job == nil {
		return 0
	}

	failed := job.Status.Failed
	if uncounted := job.Status.UncountedTerminatedPods; uncounted != nil {
		failed += int32(len(uncounted.Failed))
	}

	return failed
}

// JobCompletions returns how many pods must succeed for the Job to be considered
// successful
func JobCompletions(job *v1.Job) int32 {
	if job == nil || job.Spec.Completions == nil || *job.Spec.Completions < 1 {
		return 1
	}

	return *job.Spec.Completions
}

// JobParallelism returns the maximum number of pods the Job runs at once
func JobParallelism(job *v1.Job) int32 {
	if job == nil || job.Spec.Parallelism == nil || *job.Spec.Parallelism < 1 {
		return 1
	}

	return *job.Spec.Parallelism
}

// IsMultipodJob reports that the execution spans several pods: the Job runs them
// in parallel or requires more than one successful pod. For such a Job a single pod does
// not define the outcome: the status is derived from the Job counters and conditions
func IsMultipodJob(job *v1.Job) bool {
	return JobCompletions(job) > 1 || JobParallelism(job) > 1
}

// GetJobStatus determines the current status of a Kubernetes Job based on its state and conditions
func GetJobStatus(job *v1.Job, oldStatus JobStatus) JobStatus {
	if job == nil {
		return JobDeleted
	}

	if job.DeletionTimestamp != nil {
		ttlExpired := func(since time.Time) bool {
			if job.Spec.TTLSecondsAfterFinished == nil {
				return false
			}

			expiration := since.Add(time.Duration(*job.Spec.TTLSecondsAfterFinished) * time.Second)

			return !job.DeletionTimestamp.Time.Before(expiration)
		}

		if job.Status.CompletionTime != nil && ttlExpired(job.Status.CompletionTime.Time) {
			return JobDeletedTTL
		}

		if job.Status.CompletionTime == nil {
			if condition := JobFailureCondition(job); condition != nil && ttlExpired(condition.LastProbeTime.Time) {
				return JobDeletedTTL
			}
		}

		return JobDeleted
	}

	// Complete/Failed take priority over Suspended, but only if the job actually started (StartTime != nil)
	if job.Status.StartTime != nil {
		for _, condition := range job.Status.Conditions {
			if condition.Type == v1.JobComplete && condition.Status == corev1.ConditionTrue {
				return JobSucceeded
			}
		}

		if condition := JobFailureCondition(job); condition != nil {
			return failedStatusForReason(condition.Reason)
		}
	}

	// Suspended is checked before StartTime to cover suspended-at-creation
	for _, condition := range job.Status.Conditions {
		if condition.Type == v1.JobSuspended && condition.Status == corev1.ConditionTrue {
			return JobSuspended
		}
	}

	if job.Status.StartTime == nil {
		return JobCreated
	}

	// On retry (Failed > 0) k8s starts a new pod (Active > 0) while the Failed condition is gone.
	// In that case Active wins over Failed: the job is Running again
	if job.Status.Failed > 0 && job.Status.Active > 0 {
		return JobRunning
	}

	if job.Status.Failed > 0 {
		// Multipod Job: a failed pod is not an execution failure; k8s replaces it until
		// the retry budget runs out (failed > backoffLimit)
		if IsMultipodJob(job) {
			limit := job.Spec.BackoffLimit
			if limit == nil || job.Status.Failed <= *limit {
				return JobRunning
			}
		}

		return JobFailed
	}

	uncounted := job.Status.UncountedTerminatedPods
	if uncounted != nil {
		// A single successful pod means "the execution is completing" only for a single-pod Job.
		// With completions > 1 the remaining pods still run and may fail, so a multipod Job
		// has no intermediate Completing state
		if len(uncounted.Succeeded) > 0 && JobCompletions(job) <= 1 {
			return JobCompleting
		}
	}

	/*if oldStatus == JobSuspended && job.Status.Active > 0 {
		return JobRunning
	}*/

	// The Job is active but no condition is set: treat it as Running.
	// There used to be a fallback to oldStatus here, which masked unknown k8s API states.
	if job.Status.Active > 0 && (job.Status.Ready == nil || *job.Status.Ready == 0) {
		return JobCreated
	}

	return JobRunning

}

// DurationJob calculates the duration of a Kubernetes Job based on its current state.
func DurationJob(job *v1.Job, state JobStatus) time.Duration {
	if job == nil {
		return 0
	}

	var startTime time.Time
	hasStart := job.Status.StartTime != nil && !job.Status.StartTime.IsZero()
	if hasStart {
		startTime = job.Status.StartTime.Time
	}

	switch state {
	case JobSucceeded:
		if !hasStart || job.Status.CompletionTime == nil {
			return 0
		}

		return job.Status.CompletionTime.Sub(startTime)

	case JobFailed, JobFailedDeadline:
		if !hasStart {
			return 0
		}

		if condition := JobFailureCondition(job); condition != nil && !condition.LastProbeTime.IsZero() {
			return condition.LastProbeTime.Sub(startTime)
		}

		return time.Since(startTime)

	case JobFailedInit, JobFailedCreate, JobFailedInfra, JobRunning, JobRunningInit, JobPending, JobPendingError, JobCompleting:
		if hasStart {
			return time.Since(startTime)
		}

		return time.Since(job.CreationTimestamp.Time)
	}

	return 0
}

// CompletionTimeJob returns when the Job actually completed
func CompletionTimeJob(job *v1.Job) time.Time {
	if job == nil {
		return time.Time{}
	}

	if job.Status.CompletionTime != nil && !job.Status.CompletionTime.IsZero() {
		return job.Status.CompletionTime.Time
	}

	if condition := JobFailureCondition(job); condition != nil {
		if !condition.LastProbeTime.IsZero() {
			return condition.LastProbeTime.Time
		}

		return condition.LastTransitionTime.Time
	}

	return time.Time{}
}

// IsObservedOutcome reports that the status is an observed Job outcome (the JobComplete/JobFailed
// condition), not a derived engine state. Such an outcome applies from any unfinished status:
// k8s may never publish intermediate phases (a short Job lives less than a second)
func IsObservedOutcome(s JobStatus) bool {
	switch s {
	case JobSucceeded, JobFailed, JobFailedDeadline:
		return true
	}

	return false
}

// failedStatusForReason maps a terminal condition reason to a Job status
func failedStatusForReason(reason string) JobStatus {
	if reason == reasonDeadlineExceeded {
		return JobFailedDeadline
	}

	return JobFailed
}

// JobFailureCondition returns the condition with which k8s declared the Job failed.
//
// Failure is published in two steps: first FailureTarget (the Job is considered failed, pods
// are stopped), then Failed. Both conditions carry the same reason and time, so for the result
// passport they are equivalent
func JobFailureCondition(job *v1.Job) *v1.JobCondition {
	if job == nil {
		return nil
	}

	for _, conditionType := range []v1.JobConditionType{v1.JobFailed, v1.JobFailureTarget} {
		for i := range job.Status.Conditions {
			if job.Status.Conditions[i].Type == conditionType && job.Status.Conditions[i].Status == corev1.ConditionTrue {
				return &job.Status.Conditions[i]
			}
		}
	}

	return nil
}

// AttemptsJob returns the attempt in which the Job finished (1-based): for Failed the last
// failed one, for Succeeded the successful one
func AttemptsJob(job *v1.Job, state JobStatus) int32 {
	if job == nil {
		return 1
	}

	// Multipod Job: k8s counters count pods, not execution attempts
	if IsMultipodJob(job) {
		return 1
	}

	attempts := job.Status.Failed
	if uncounted := job.Status.UncountedTerminatedPods; uncounted != nil {
		attempts += int32(len(uncounted.Failed))
	}

	if state == JobSucceeded {
		attempts += job.Status.Succeeded

		if uncounted := job.Status.UncountedTerminatedPods; uncounted != nil {
			attempts += int32(len(uncounted.Succeeded))
		}
	}

	if attempts < 1 {
		return 1
	}

	return attempts
}
