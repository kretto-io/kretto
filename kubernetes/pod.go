package k8s

import (
	corev1 "k8s.io/api/core/v1"

	"github.com/kretto-io/kretto/internal/contracts"
)

const (
	// PodInitContainerWithError indicates the pod's init container has terminated with an error.
	PodInitContainerWithError contracts.PodStatus = "InitContainerError"

	// PodInitContainerRunning indicates the pod's init container is currently running.
	PodInitContainerRunning contracts.PodStatus = "InitContainerRunning"

	// PodPending indicates the pod is in pending state.
	PodPending contracts.PodStatus = "Pending"

	// PodPendingWithError indicates the pod is pending with errors.
	PodPendingWithError contracts.PodStatus = "PendingWithError"

	// PodRunning indicates the pod is running.
	PodRunning contracts.PodStatus = "Running"

	// PodCreating indicates the pod is being created.
	PodCreating contracts.PodStatus = "Creating"
)

// Container waiting reasons — ContainerStateWaiting.Reason
const (
	// Containers are still being created, no error
	WaitingReasonContainerCreating       = "ContainerCreating"
	WaitingReasonPodInitializing         = "PodInitializing"
	WaitingReasonRestartingAllContainers = "RestartingAllContainers"

	// Image
	WaitingReasonErrImagePull      = "ErrImagePull"
	WaitingReasonImagePullBackOff  = "ImagePullBackOff"
	WaitingReasonImageInspectError = "ImageInspectError"
	WaitingReasonErrImageNeverPull = "ErrImageNeverPull"
	WaitingReasonInvalidImageName  = "InvalidImageName"

	// Container creation and its configuration
	WaitingReasonCreateContainerConfigError = "CreateContainerConfigError"
	WaitingReasonCreateContainerError       = "CreateContainerError"

	// Sandbox and the container runtime
	WaitingReasonCreatePodSandboxError = "CreatePodSandboxError"
	WaitingReasonConfigPodSandboxError = "ConfigPodSandboxError"
	WaitingReasonKillPodSandboxError   = "KillPodSandboxError"
	WaitingReasonRunContainerError     = "RunContainerError"
	WaitingReasonKillContainerError    = "KillContainerError"
	WaitingReasonRemoveContainerError  = "RemoveContainerError"
	WaitingReasonResizePodInPlaceError = "ResizePodInPlaceError"

	// Restart after a crash: kubelet applies a backoff
	WaitingReasonCrashLoopBackOff = "CrashLoopBackOff"

	// kubelet sees no container state (after a node restart, for example)
	WaitingReasonContainerStatusUnknown = "ContainerStatusUnknown"
)

type SidecarEvent struct {
	Name             string
	RestartCount     int32
	ExitCode         int32
	TerminatedReason string
	Crashed          bool
}

var (
	// podWaitingReasonsProgress is the wait of a normal pod creation: the container has not
	// started yet and there is no error
	podWaitingReasonProgress = map[string]struct{}{
		WaitingReasonContainerCreating:       {},
		WaitingReasonPodInitializing:         {},
		WaitingReasonRestartingAllContainers: {},
	}

	// podWaitingReasonsProblem is a wait caused by a kubelet or runtime error (such pods count
	// as PendingWithError)
	podWaitingReasonProblem = map[string]struct{}{
		WaitingReasonErrImagePull:               {},
		WaitingReasonImagePullBackOff:           {},
		WaitingReasonImageInspectError:          {},
		WaitingReasonErrImageNeverPull:          {},
		WaitingReasonInvalidImageName:           {},
		WaitingReasonCreateContainerConfigError: {},
		WaitingReasonCreateContainerError:       {},
		WaitingReasonCreatePodSandboxError:      {},
		WaitingReasonConfigPodSandboxError:      {},
		WaitingReasonKillPodSandboxError:        {},
		WaitingReasonRunContainerError:          {},
		WaitingReasonKillContainerError:         {},
		WaitingReasonRemoveContainerError:       {},
		WaitingReasonResizePodInPlaceError:      {},
		WaitingReasonCrashLoopBackOff:           {},
		WaitingReasonContainerStatusUnknown:     {},
	}
)

// GetPodStatus determines the current status of a Kubernetes Pod and returns the status along with reason and message.
func GetPodStatus(pod *corev1.Pod) (contracts.PodStatus, string, string) {
	if pod.Status.Phase == corev1.PodPending {
		if pod.DeletionTimestamp != nil {
			return PodCreating, "", ""
		}

		if status, reason, message, ok := initContainerStatus(pod); ok {
			return status, reason, message
		}

		if status, reason, message, ok := containerWaitingStatus(pod.Status.ContainerStatuses); ok {
			return status, reason, message
		}

		if status, reason, message, ok := schedulingProblem(pod); ok {
			return status, reason, message
		}
	}

	if pod.Status.Phase == corev1.PodRunning {
		return PodRunning, "", ""
	}

	return PodCreating, "", ""
}

// GetSidecarEvents returns a summary of the pod native sidecars (does not affect the Job status)
func GetSidecarEvents(pod *corev1.Pod) []SidecarEvent {
	var events []SidecarEvent

	for i := range pod.Status.InitContainerStatuses {
		cs := pod.Status.InitContainerStatuses[i]
		if !isSidecarContainer(pod, cs.Name) {
			continue
		}

		ev := SidecarEvent{
			Name:         cs.Name,
			RestartCount: cs.RestartCount,
		}

		if cs.State.Terminated != nil {
			ev.ExitCode = cs.State.Terminated.ExitCode
			ev.TerminatedReason = cs.State.Terminated.Reason
			ev.Crashed = cs.State.Terminated.ExitCode != 0
		}

		events = append(events, ev)
	}

	return events
}

// IsPodWaitingReasonProblem reports whether a container wait is caused by a kubelet/runtime error
func IsPodWaitingReasonProblem(reason string) bool {
	_, ok := podWaitingReasonProblem[reason]

	return ok
}

// initContainerStatus inspects the pod init container statuses, skipping native sidecars
func initContainerStatus(pod *corev1.Pod) (contracts.PodStatus, string, string, bool) {
	for i := range pod.Status.InitContainerStatuses {
		is := pod.Status.InitContainerStatuses[i]

		// Skip the native sidecars (restartPolicy: Always)
		if isSidecarContainer(pod, is.Name) {
			continue
		}

		if is.State.Terminated != nil && is.State.Terminated.Reason == "Error" {
			return PodInitContainerWithError, is.State.Terminated.Reason, is.State.Terminated.Message, true
		}

		// The init container cannot start: image, configuration, sandbox, etc.
		if is.State.Waiting != nil {
			if _, problem := podWaitingReasonProblem[is.State.Waiting.Reason]; problem {
				return PodPendingWithError, is.State.Waiting.Reason, is.State.Waiting.Message, true
			}
		}

		if is.Started != nil && *is.Started {
			return PodInitContainerRunning, "", "", true
		}
	}

	return "", "", "", false
}

// containerWaitingStatus inspects the waiting state of the app containers against the finite
// list of kubelet reasons. An empty or unknown reason is not an error: that state stays
// neutral (PodCreating)
func containerWaitingStatus(statuses []corev1.ContainerStatus) (contracts.PodStatus, string, string, bool) {
	for i := range statuses {
		waiting := statuses[i].State.Waiting
		if waiting == nil {
			continue
		}

		if _, problem := podWaitingReasonProblem[waiting.Reason]; problem {
			return PodPendingWithError, waiting.Reason, waiting.Message, true
		}

		if _, progress := podWaitingReasonProgress[waiting.Reason]; progress {
			return PodPending, waiting.Reason, "", true
		}
	}

	return "", "", "", false
}

// schedulingProblem returns why a pod has not reached kubelet yet: PodScheduled=False with a
// scheduler reason (Unschedulable, SchedulingGated, SchedulerError). Such pods have no
// containerStatuses
func schedulingProblem(pod *corev1.Pod) (contracts.PodStatus, string, string, bool) {
	for i := range pod.Status.Conditions {
		condition := pod.Status.Conditions[i]

		if condition.Type != corev1.PodScheduled || condition.Status != corev1.ConditionFalse {
			continue
		}

		switch condition.Reason {
		case corev1.PodReasonUnschedulable, corev1.PodReasonSchedulerError:
			return PodPendingWithError, condition.Reason, condition.Message, true

		case corev1.PodReasonSchedulingGated:
			return PodPending, condition.Reason, condition.Message, true
		}
	}

	return "", "", "", false
}
