package k8s

import (
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/kretto-io/kretto/internal/contracts"
)

// TestGetPodStatus_SkipsNativeSidecar checks that a native sidecar
// (an init container with restartPolicy Always) does not lead to a false RunningInit status.
func TestGetPodStatus_SkipsNativeSidecar(t *testing.T) {
	pod := &corev1.Pod{
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{
				{
					Name:          "watcher",
					Image:         "example/watcher:latest",
					RestartPolicy: ptr.To(corev1.ContainerRestartPolicyAlways),
				},
			},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			InitContainerStatuses: []corev1.ContainerStatus{
				{
					Name:    "watcher",
					State:   corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Now()}},
					Started: ptr.To(true),
				},
			},
		},
	}

	status, _, _ := GetPodStatus(pod)

	assert.Equal(t, PodCreating, status)
}

// TestGetPodStatus_RegularInitErrorNotMaskedBySidecar checks that a regular init container
// error is detected even if a native sidecar is present next to it.
func TestGetPodStatus_RegularInitErrorNotMaskedBySidecar(t *testing.T) {
	pod := &corev1.Pod{
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{
				{
					Name:          "watcher",
					Image:         "example/watcher:latest",
					RestartPolicy: ptr.To(corev1.ContainerRestartPolicyAlways),
				},
				{
					Name:  "init",
					Image: "example/init:latest",
				},
			},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			InitContainerStatuses: []corev1.ContainerStatus{
				{
					Name:    "watcher",
					State:   corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Now()}},
					Started: ptr.To(true),
				},
				{
					Name:    "init",
					State:   corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}},
					Started: ptr.To(false),
				},
			},
		},
	}

	status, reason, _ := GetPodStatus(pod)

	assert.Equal(t, PodInitContainerWithError, status)
	assert.Equal(t, "Error", reason)
}

// TestGetSidecarEvents_CrashedSidecar checks that a native sidecar crash
// (state.terminated with exitCode != 0) is detected as Crashed with exitCode and reason.
func TestGetSidecarEvents_CrashedSidecar(t *testing.T) {
	pod := &corev1.Pod{
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{
				{Name: "crasher", RestartPolicy: ptr.To(corev1.ContainerRestartPolicyAlways)},
			},
		},
		Status: corev1.PodStatus{
			InitContainerStatuses: []corev1.ContainerStatus{
				{
					Name:         "crasher",
					RestartCount: 1,
					State: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"},
					},
				},
			},
		},
	}

	events := GetSidecarEvents(pod)

	require.Len(t, events, 1)
	assert.Equal(t, "crasher", events[0].Name)
	assert.Equal(t, int32(1), events[0].RestartCount)
	assert.True(t, events[0].Crashed)
	assert.Equal(t, int32(1), events[0].ExitCode)
	assert.Equal(t, "Error", events[0].TerminatedReason)
}

// TestGetSidecarEvents_RunningSidecar checks that a running sidecar is not considered crashed.
func TestGetSidecarEvents_RunningSidecar(t *testing.T) {
	pod := &corev1.Pod{
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{
				{Name: "crasher", RestartPolicy: ptr.To(corev1.ContainerRestartPolicyAlways)},
			},
		},
		Status: corev1.PodStatus{
			InitContainerStatuses: []corev1.ContainerStatus{
				{
					Name:         "crasher",
					RestartCount: 0,
					State:        corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Now()}},
				},
			},
		},
	}

	events := GetSidecarEvents(pod)

	require.Len(t, events, 1)
	assert.False(t, events[0].Crashed)
	assert.Equal(t, int32(0), events[0].ExitCode)
}

// TestGetSidecarEvents_ExcludesRegularInitContainers checks that regular init containers
// (without restartPolicy Always) do not get into sidecar events.
func TestGetSidecarEvents_ExcludesRegularInitContainers(t *testing.T) {
	pod := &corev1.Pod{
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{
				{Name: "init", RestartPolicy: ptr.To(corev1.ContainerRestartPolicyNever)},
			},
		},
		Status: corev1.PodStatus{
			InitContainerStatuses: []corev1.ContainerStatus{
				{
					Name:  "init",
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}},
				},
			},
		},
	}

	assert.Empty(t, GetSidecarEvents(pod))
}

// TestGetPodStatus_AllProblemWaitingReasons checks that every reason from the finite list
// of kubelet "problem" waiting reasons gives PendingWithError preserving reason and message.
func TestGetPodStatus_AllProblemWaitingReasons(t *testing.T) {
	for _, reason := range expectedProblemWaitingReasons {
		t.Run(reason, func(t *testing.T) {
			pod := &corev1.Pod{
				Status: corev1.PodStatus{
					Phase: corev1.PodPending,
					ContainerStatuses: []corev1.ContainerStatus{
						{
							Name:  "app",
							State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason, Message: "detail"}},
						},
					},
				},
			}

			status, gotReason, message := GetPodStatus(pod)

			assert.Equal(t, PodPendingWithError, status)
			assert.Equal(t, reason, gotReason)
			assert.Equal(t, "detail", message)
		})
	}
}

// TestGetPodStatus_AllProgressWaitingReasons checks that "progress" waiting reasons
// (the container is still being created) give Pending, not PendingWithError.
func TestGetPodStatus_AllProgressWaitingReasons(t *testing.T) {
	for _, reason := range expectedProgressWaitingReasons {
		t.Run(reason, func(t *testing.T) {
			pod := &corev1.Pod{
				Status: corev1.PodStatus{
					Phase: corev1.PodPending,
					ContainerStatuses: []corev1.ContainerStatus{
						{
							Name:  "app",
							State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}},
						},
					},
				},
			}

			status, gotReason, _ := GetPodStatus(pod)

			assert.Equal(t, PodPending, status)
			assert.Equal(t, reason, gotReason)
		})
	}
}

// TestGetPodStatus_UnknownWaitingReasonIsNeutral checks that an empty or unknown waiting reason
// does not turn into a problem: the status stays neutral (the Job status does not change).
func TestGetPodStatus_UnknownWaitingReasonIsNeutral(t *testing.T) {
	for _, reason := range []string{"", "SomeFutureKubeletReason"} {
		t.Run("reason="+reason, func(t *testing.T) {
			pod := &corev1.Pod{
				Status: corev1.PodStatus{
					Phase: corev1.PodPending,
					ContainerStatuses: []corev1.ContainerStatus{
						{Name: "app", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}}},
					},
				},
			}

			status, gotReason, _ := GetPodStatus(pod)

			assert.Equal(t, PodCreating, status)
			assert.Empty(t, gotReason)
		})
	}
}

// TestIsPodWaitingReasonProblem checks the predicate against the finite list of reasons:
// external consumers need it as the single source of truth.
func TestIsPodWaitingReasonProblem(t *testing.T) {
	cases := map[string]bool{
		WaitingReasonImagePullBackOff:           true,
		WaitingReasonInvalidImageName:           true,
		WaitingReasonCreateContainerConfigError: true,
		WaitingReasonCrashLoopBackOff:           true,
		WaitingReasonContainerStatusUnknown:     true,
		WaitingReasonContainerCreating:          false,
		WaitingReasonPodInitializing:            false,
		"":                                      false,
	}

	for reason, want := range cases {
		t.Run("reason="+reason, func(t *testing.T) {
			assert.Equal(t, want, IsPodWaitingReasonProblem(reason))
		})
	}
}

// TestGetPodStatus_SchedulingProblem checks that a pod that has not reached kubelet yet
// (containerStatuses empty) is recognized by PodScheduled=False with the scheduler reason.
func TestGetPodStatus_SchedulingProblem(t *testing.T) {
	cases := []struct {
		name        string
		conditions  []corev1.PodCondition
		wantStatus  contracts.PodStatus
		wantReason  string
		wantMessage string
	}{
		{
			name:        "Unschedulable",
			conditions:  []corev1.PodCondition{scheduledCondition(corev1.PodReasonUnschedulable, "0/3 nodes are available: 3 Insufficient cpu.")},
			wantStatus:  PodPendingWithError,
			wantReason:  corev1.PodReasonUnschedulable,
			wantMessage: "0/3 nodes are available: 3 Insufficient cpu.",
		},
		{
			name:        "SchedulingGated",
			conditions:  []corev1.PodCondition{scheduledCondition(corev1.PodReasonSchedulingGated, "waiting for scheduling gate")},
			wantStatus:  PodPending,
			wantReason:  corev1.PodReasonSchedulingGated,
			wantMessage: "waiting for scheduling gate",
		},
		{
			name:        "SchedulerError",
			conditions:  []corev1.PodCondition{scheduledCondition(corev1.PodReasonSchedulerError, "internal scheduler error")},
			wantStatus:  PodPendingWithError,
			wantReason:  corev1.PodReasonSchedulerError,
			wantMessage: "internal scheduler error",
		},
		{
			name:       "scheduled, kubelet has not reported anything yet",
			conditions: []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionTrue}},
			wantStatus: PodCreating,
		},
		{
			name:       "no conditions",
			conditions: nil,
			wantStatus: PodCreating,
		},
		{
			name:       "PodScheduled=False with an unknown reason",
			conditions: []corev1.PodCondition{scheduledCondition("SomeOtherReason", "whatever")},
			wantStatus: PodCreating,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pod := &corev1.Pod{
				Status: corev1.PodStatus{
					Phase:      corev1.PodPending,
					Conditions: tc.conditions,
				},
			}

			status, reason, message := GetPodStatus(pod)

			assert.Equal(t, tc.wantStatus, status)
			assert.Equal(t, tc.wantReason, reason)
			assert.Equal(t, tc.wantMessage, message)
		})
	}
}

// TestGetPodStatus_DeletingPodIsNeutral checks that a deleting pod (the Job is being replaced
// or deleted) is not considered failed-to-start even if it was not scheduled.
func TestGetPodStatus_DeletingPodIsNeutral(t *testing.T) {
	now := metav1.Now()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &now},
		Status: corev1.PodStatus{
			Phase:      corev1.PodPending,
			Conditions: []corev1.PodCondition{scheduledCondition(corev1.PodReasonUnschedulable, "0/3 nodes are available")},
		},
	}

	status, reason, message := GetPodStatus(pod)

	assert.Equal(t, PodCreating, status)
	assert.Empty(t, reason)
	assert.Empty(t, message)
}

// TestGetPodStatus_InitContainerWaitingProblem checks that an init container waiting problem
// (for example, the image cannot be pulled) is visible and not masked by the app container waiting.
func TestGetPodStatus_InitContainerWaitingProblem(t *testing.T) {
	pod := &corev1.Pod{
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: "init", Image: "example/init:latest"}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			InitContainerStatuses: []corev1.ContainerStatus{
				{
					Name:  "init",
					State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: WaitingReasonErrImagePull, Message: "pull failed"}},
				},
			},
			ContainerStatuses: []corev1.ContainerStatus{
				{Name: "app", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: WaitingReasonPodInitializing}}},
			},
		},
	}

	status, reason, message := GetPodStatus(pod)

	assert.Equal(t, PodPendingWithError, status)
	assert.Equal(t, WaitingReasonErrImagePull, reason)
	assert.Equal(t, "pull failed", message)
}

// TestGetPodStatus_PodInitializing checks that waiting for init containers (PodInitializing)
// is now visible as Pending rather than "status did not change".
func TestGetPodStatus_PodInitializing(t *testing.T) {
	pod := &corev1.Pod{
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: "init"}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			ContainerStatuses: []corev1.ContainerStatus{
				{Name: "app", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: WaitingReasonPodInitializing}}},
			},
		},
	}

	status, reason, _ := GetPodStatus(pod)

	assert.Equal(t, PodPending, status)
	assert.Equal(t, WaitingReasonPodInitializing, reason)
}

// TestGetPodStatus_Running checks that a running pod still gives Running.
func TestGetPodStatus_Running(t *testing.T) {
	pod := &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning}}

	status, reason, message := GetPodStatus(pod)

	assert.Equal(t, PodRunning, status)
	assert.Empty(t, reason)
	assert.Empty(t, message)
}

// scheduledCondition builds a PodScheduled=False condition with the scheduler reason.
func scheduledCondition(reason, message string) corev1.PodCondition {
	return corev1.PodCondition{
		Type:    corev1.PodScheduled,
		Status:  corev1.ConditionFalse,
		Reason:  reason,
		Message: message,
	}
}

// expectedProblemWaitingReasons — the reference finite list of "problem" container waiting
// reasons (ContainerStateWaiting.Reason). The values come from the upstream kubelet sources
// (pkg/kubelet: kubelet_pods.go, images/types.go, kuberuntime/kuberuntime_container.go,
// container/sync_result.go, container/runtime.go).
// The list is duplicated in the test on purpose: it is the classifier contract, so changing it
// requires editing both code and test (order — as in sort.Strings).
var expectedProblemWaitingReasons = []string{
	WaitingReasonConfigPodSandboxError,
	WaitingReasonContainerStatusUnknown,
	WaitingReasonCrashLoopBackOff,
	WaitingReasonCreateContainerConfigError,
	WaitingReasonCreateContainerError,
	WaitingReasonCreatePodSandboxError,
	WaitingReasonErrImageNeverPull,
	WaitingReasonErrImagePull,
	WaitingReasonImageInspectError,
	WaitingReasonImagePullBackOff,
	WaitingReasonInvalidImageName,
	WaitingReasonKillContainerError,
	WaitingReasonKillPodSandboxError,
	WaitingReasonRemoveContainerError,
	WaitingReasonResizePodInPlaceError,
	WaitingReasonRunContainerError,
}

// expectedProgressWaitingReasons — the reference list of waiting reasons without an error
// (order — as in sort.Strings).
var expectedProgressWaitingReasons = []string{
	WaitingReasonContainerCreating,
	WaitingReasonPodInitializing,
	WaitingReasonRestartingAllContainers,
}

// TestWaitingReasonTaxonomy checks that the classifier maps match the reference reason lists
// (both ways) and that "progress" and "problem" reasons do not overlap.
// Iterating over the maps themselves would not catch such a divergence: a missing reason would simply disappear
// from the set of cases.
func TestWaitingReasonTaxonomy(t *testing.T) {
	assert.Equal(t, expectedProblemWaitingReasons, sortedKeys(podWaitingReasonProblem),
		"the problem waiting reason list changed: update kubernetes/pod.go and expectedProblemWaitingReasons")

	assert.Equal(t, expectedProgressWaitingReasons, sortedKeys(podWaitingReasonProgress),
		"the progress waiting reason list changed: update kubernetes/pod.go and expectedProgressWaitingReasons")

	for _, reason := range expectedProgressWaitingReasons {
		assert.False(t, IsPodWaitingReasonProblem(reason), "reason %q cannot be both progress and problem", reason)
	}
}

// sortedKeys returns the sorted keys of a waiting reason map.
func sortedKeys(reasons map[string]struct{}) []string {
	keys := make([]string, 0, len(reasons))

	for reason := range reasons {
		keys = append(keys, reason)
	}

	sort.Strings(keys)

	return keys
}
