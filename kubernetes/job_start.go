package k8s

import (
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
)

// Watchdog for Jobs that never start: when the Job pods still do not start, the k8s Job
// controller keeps the Job active until `activeDeadlineSeconds` (30 minutes by default in
// kretto). All that time a limiter slot is held, `backoffLimit` is not spent (a Pending pod is
// not a failure), `ttlSecondsAfterFinished` does not apply (the Job is not finished) and the
// target system learns nothing
const (
	// JobStartWatchdogReasonAnnotation is the reason category for which the watchdog ended the Job
	JobStartWatchdogReasonAnnotation = "github.com/kretto-io/kretto/start-watchdog-reason"

	// JobStartWatchdogMessageAnnotation holds the reason details from kubelet or the scheduler
	// (for example "0/3 nodes are available: 3 Insufficient cpu.")
	JobStartWatchdogMessageAnnotation = "github.com/kretto-io/kretto/start-watchdog-message"

	// JobStartWatchdogStateAnnotation is the phase of the verdict
	JobStartWatchdogStateAnnotation = "github.com/kretto-io/kretto/start-watchdog-state"

	// JobStartNoPodReason: the Job pods are not created yet (admission rejects the pod, for example)
	JobStartNoPodReason = "NoPodCreated"

	// JobStartUnknownReason: the pods wait but the concrete reason could not be classified.
	JobStartUnknownReason = "StartTimeout"

	// JobStartWatchdogStateVerdict: the verdict is made, the event is not delivered yet
	JobStartStateVerdict = "Verdict"

	// JobStartWatchdogStatePublished: the verdict event reached the Hub
	JobStartStatePublished = "Published"
)

// JobStartState is the verdict on whether the Job started
type JobStartState struct {
	Started bool

	// TimedOut: the pods never started and the wait exceeded the allowed budget
	TimedOut bool

	// Reason is the wait reason category: a kubelet or scheduler value
	Reason string

	// Message holds the details from kubelet or the scheduler (may be empty)
	Message string

	// Since is how long the Job has been waiting for its pods
	Since time.Duration

	// Timeout is the timeout the decision was made on
	Timeout time.Duration
}

// podSchedulingProblemReasons are the `PodScheduled=False` reasons the scheduler sets
var podSchedulingProblemReasons = map[string]struct{}{
	corev1.PodReasonUnschedulable:  {},
	corev1.PodReasonSchedulerError: {},
}

// CheckJobStart decides whether the Job pods started and whether the Job should be ended
func CheckJobStart(job *batchv1.Job, pods []corev1.Pod, now time.Time, startTimeout, problemTimeout time.Duration) JobStartState {
	state := JobStartState{Timeout: startTimeout}

	if job == nil {
		return state
	}

	state.Since = now.Sub(JobStartTime(job))
	if state.Since < 0 {
		state.Since = 0
	}

	problemReason, problemMessage := "", ""
	progressReason, progressMessage := "", ""
	jobPods := 0

	for i := range pods {
		pod := &pods[i]
		if podIsDone(pod) {
			continue
		}

		jobPods++

		status, reason, message := GetPodStatus(pod)
		switch status {
		case PodRunning, PodInitContainerRunning:
			state.Started = true

		case PodInitContainerWithError:
			// The init container failed: the pod is not waiting to start, k8s decides the outcome

		default:
			if isPodStartProblemReason(reason) {
				if problemReason == "" {
					problemReason, problemMessage = reason, message
				}

				continue
			}

			if progressReason == "" {
				progressReason, progressMessage = reason, message
			}
		}
	}

	if state.Started {
		return state
	}

	switch {
	case problemReason != "":
		state.Reason, state.Message = problemReason, problemMessage

	case progressReason != "":
		state.Reason, state.Message = progressReason, progressMessage

	case jobPods == 0:
		state.Reason = JobStartNoPodReason

	default:
		state.Reason = JobStartUnknownReason
	}

	if problemReason != "" && problemTimeout > 0 {
		state.Timeout = problemTimeout
	}

	state.TimedOut = state.Since >= state.Timeout

	return state
}

// JobStartTime is the wait base: `status.startTime` (k8s sets it on the first Job
// synchronization) or `creationTimestamp` when it is not there yet
func JobStartTime(job *batchv1.Job) time.Time {
	if job == nil {
		return time.Time{}
	}

	if job.Status.StartTime != nil && !job.Status.StartTime.IsZero() {
		return job.Status.StartTime.Time
	}

	return job.CreationTimestamp.Time
}

// podIsDone: the pod is already finished or being deleted
func podIsDone(pod *corev1.Pod) bool {
	if pod.DeletionTimestamp != nil {
		return true
	}

	return pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
}

// isPodStartProblemReason: a known wait problem, a kubelet reason (`kubernetes/pod.go`) or a
// scheduler reason (`PodScheduled=False`)
func isPodStartProblemReason(reason string) bool {
	if IsPodWaitingReasonProblem(reason) {
		return true
	}

	_, ok := podSchedulingProblemReasons[reason]

	return ok
}
