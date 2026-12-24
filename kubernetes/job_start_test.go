package k8s

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	wdStartTimeout   = 5 * time.Minute
	wdProblemTimeout = time.Minute
)

// wdJob — a Job waiting for pods to start for the given time.
func wdJob(waiting time.Duration) *batchv1.Job {
	startedAt := metav1.NewTime(time.Now().Add(-waiting))

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "job-1", Namespace: "test-namespace"},
		Status:     batchv1.JobStatus{StartTime: &startedAt, Active: 1},
	}
}

// wdPendingPod — a pod whose containers are waiting with a kubelet reason.
func wdPendingPod(reason, message string) corev1.Pod {
	return corev1.Pod{
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			ContainerStatuses: []corev1.ContainerStatus{
				{Name: "app", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason, Message: message}}},
			},
		},
	}
}

// wdSchedulingPod — a pod that has not reached kubelet yet (PodScheduled=False).
func wdSchedulingPod(reason, message string) corev1.Pod {
	return corev1.Pod{
		Status: corev1.PodStatus{
			Phase:      corev1.PodPending,
			Conditions: []corev1.PodCondition{scheduledCondition(reason, message)},
		},
	}
}

// wdRunningPod — a pod that has started running.
func wdRunningPod() corev1.Pod {
	return corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning}}
}

// wdFailedInitPod — a pod with a failed init container (k8s decides the outcome, not the watchdog).
func wdFailedInitPod() corev1.Pod {
	return corev1.Pod{
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			InitContainerStatuses: []corev1.ContainerStatus{
				{Name: "init", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}}},
			},
		},
	}
}

// TestCheckJobStart_WaitingReasons checks the choice of reason and timeout by pod state.
func TestCheckJobStart_WaitingReasons(t *testing.T) {
	tests := []struct {
		name        string
		job         *batchv1.Job
		pods        []corev1.Pod
		wantTimed   bool
		wantReason  string
		wantMessage string
		wantTimeout time.Duration
	}{
		{
			name: "no pods, the overall timeout has not expired",
			job:  wdJob(time.Minute),

			wantReason: JobStartNoPodReason, wantTimeout: wdStartTimeout,
		},
		{
			name: "no pods, the overall timeout has expired",
			job:  wdJob(6 * time.Minute),

			wantTimed: true, wantReason: JobStartNoPodReason, wantTimeout: wdStartTimeout,
		},
		{
			name: "pod not scheduled — fast-fail timeout expired",
			job:  wdJob(2 * time.Minute),
			pods: []corev1.Pod{wdSchedulingPod(corev1.PodReasonUnschedulable, "0/3 nodes are available: 3 Insufficient cpu.")},

			wantTimed: true, wantReason: corev1.PodReasonUnschedulable,
			wantMessage: "0/3 nodes are available: 3 Insufficient cpu.", wantTimeout: wdProblemTimeout,
		},
		{
			name: "pod not scheduled — fast-fail not expired yet",
			job:  wdJob(30 * time.Second),
			pods: []corev1.Pod{wdSchedulingPod(corev1.PodReasonUnschedulable, "0/3 nodes are available")},

			wantReason:  corev1.PodReasonUnschedulable,
			wantMessage: "0/3 nodes are available", wantTimeout: wdProblemTimeout,
		},
		{
			name: "scheduling gate — external controller pause, overall timeout",
			job:  wdJob(90 * time.Second),
			pods: []corev1.Pod{wdSchedulingPod(corev1.PodReasonSchedulingGated, "waiting for gate")},

			wantReason:  corev1.PodReasonSchedulingGated,
			wantMessage: "waiting for gate", wantTimeout: wdStartTimeout,
		},
		{
			name: "scheduling gate — overall timeout expired",
			job:  wdJob(6 * time.Minute),
			pods: []corev1.Pod{wdSchedulingPod(corev1.PodReasonSchedulingGated, "waiting for gate")},

			wantTimed: true, wantReason: corev1.PodReasonSchedulingGated,
			wantMessage: "waiting for gate", wantTimeout: wdStartTimeout,
		},
		{
			name: "image is not pulled",
			job:  wdJob(90 * time.Second),
			pods: []corev1.Pod{wdPendingPod(WaitingReasonImagePullBackOff, "Back-off pulling image")},

			wantTimed: true, wantReason: WaitingReasonImagePullBackOff,
			wantMessage: "Back-off pulling image", wantTimeout: wdProblemTimeout,
		},
		{
			name: "container is being created — progress, overall timeout",
			job:  wdJob(2 * time.Minute),
			pods: []corev1.Pod{wdPendingPod(WaitingReasonContainerCreating, "")},

			wantReason: WaitingReasonContainerCreating, wantTimeout: wdStartTimeout,
		},
		{
			name: "container creation takes longer than the overall timeout",
			job:  wdJob(6 * time.Minute),
			pods: []corev1.Pod{wdPendingPod(WaitingReasonContainerCreating, "")},

			wantTimed: true, wantReason: WaitingReasonContainerCreating, wantTimeout: wdStartTimeout,
		},
		{
			name: "unknown reason — StartTimeout",
			job:  wdJob(6 * time.Minute),
			pods: []corev1.Pod{{Status: corev1.PodStatus{Phase: corev1.PodPending}}},

			wantTimed: true, wantReason: JobStartUnknownReason, wantTimeout: wdStartTimeout,
		},
		{
			name: "a failed init container is not a start problem",
			job:  wdJob(6 * time.Minute),
			pods: []corev1.Pod{wdFailedInitPod()},

			wantTimed: true, wantReason: JobStartUnknownReason, wantTimeout: wdStartTimeout,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := CheckJobStart(tc.job, tc.pods, time.Now(), wdStartTimeout, wdProblemTimeout)

			assert.False(t, got.Started, "the verdict must not count as started")
			assert.Equal(t, tc.wantTimed, got.TimedOut, "TimedOut")
			assert.Equal(t, tc.wantReason, got.Reason, "Reason")
			assert.Equal(t, tc.wantMessage, got.Message, "Message")
			assert.Equal(t, tc.wantTimeout, got.Timeout, "Timeout")
		})
	}
}

// TestCheckJobStart_PodStates checks which pods count as started and how the reason is chosen.
func TestCheckJobStart_PodStates(t *testing.T) {
	deleting := metav1.NewTime(time.Now())

	tests := []struct {
		name        string
		job         *batchv1.Job
		pods        []corev1.Pod
		wantStarted bool
		wantReason  string
	}{
		{
			name:        "pod is running",
			job:         wdJob(30 * time.Minute),
			pods:        []corev1.Pod{wdRunningPod()},
			wantStarted: true,
		},
		{
			name:        "a running pod wins over a problem pod",
			job:         wdJob(30 * time.Minute),
			pods:        []corev1.Pod{wdPendingPod(WaitingReasonImagePullBackOff, "x"), wdRunningPod()},
			wantStarted: true,
		},
		{
			name:       "a problem wins over progress",
			job:        wdJob(6 * time.Minute),
			pods:       []corev1.Pod{wdPendingPod(WaitingReasonContainerCreating, ""), wdPendingPod(WaitingReasonImagePullBackOff, "x")},
			wantReason: WaitingReasonImagePullBackOff,
		},
		{
			name:       "a finished pod is ignored",
			job:        wdJob(6 * time.Minute),
			pods:       []corev1.Pod{{Status: corev1.PodStatus{Phase: corev1.PodSucceeded}}},
			wantReason: JobStartNoPodReason,
		},
		{
			name: "a deleting pod is ignored",
			job:  wdJob(6 * time.Minute),
			pods: []corev1.Pod{{
				ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &deleting},
				Status:     corev1.PodStatus{Phase: corev1.PodPending},
			}},
			wantReason: JobStartNoPodReason,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := CheckJobStart(tc.job, tc.pods, time.Now(), wdStartTimeout, wdProblemTimeout)

			assert.Equal(t, tc.wantStarted, got.Started, "Started")
			if !tc.wantStarted {
				assert.Equal(t, tc.wantReason, got.Reason, "Reason")
			}
		})
	}
}

// TestCheckJobStart_Edges checks edge cases: fast-fail disabled, nil Job,
// start in the future (negative Since).
func TestCheckJobStart_Edges(t *testing.T) {
	t.Run("fast-fail disabled — the overall timeout applies", func(t *testing.T) {
		got := CheckJobStart(wdJob(2*time.Minute), []corev1.Pod{wdPendingPod(WaitingReasonImagePullBackOff, "x")}, time.Now(), wdStartTimeout, 0)

		assert.Equal(t, wdStartTimeout, got.Timeout)
		assert.False(t, got.TimedOut)
		assert.Equal(t, WaitingReasonImagePullBackOff, got.Reason)
	})

	t.Run("nil Job — an empty verdict with the overall timeout", func(t *testing.T) {
		got := CheckJobStart(nil, nil, time.Now(), wdStartTimeout, wdProblemTimeout)

		assert.Equal(t, JobStartState{Timeout: wdStartTimeout}, got)
	})

	t.Run("StartTime in the future — Since is not negative", func(t *testing.T) {
		job := wdJob(-time.Minute) // StartTime = now + 1 minute

		got := CheckJobStart(job, nil, time.Now(), wdStartTimeout, wdProblemTimeout)

		assert.Zero(t, got.Since)
		assert.False(t, got.TimedOut)
	})
}

// TestJobStartTime checks the reference start: status.startTime, otherwise creationTimestamp.
func TestJobStartTime(t *testing.T) {
	t.Run("nil-Job", func(t *testing.T) {
		assert.True(t, JobStartTime(nil).IsZero())
	})

	t.Run("status.startTime", func(t *testing.T) {
		job := wdJob(2 * time.Minute)

		assert.Equal(t, job.Status.StartTime.Time, JobStartTime(job))
	})

	t.Run("creationTimestamp as fallback", func(t *testing.T) {
		created := metav1.NewTime(time.Now().Add(-3 * time.Minute))
		job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{CreationTimestamp: created}}

		assert.Equal(t, created.Time, JobStartTime(job))
	})
}

// TestPodIsDone checks which pods are excluded from the verdict.
func TestPodIsDone(t *testing.T) {
	deleting := metav1.NewTime(time.Now())

	tests := []struct {
		name string
		pod  corev1.Pod
		want bool
	}{
		{name: "running", pod: wdRunningPod(), want: false},
		{name: "pending", pod: wdPendingPod(WaitingReasonContainerCreating, ""), want: false},
		{name: "succeeded", pod: corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodSucceeded}}, want: true},
		{name: "failed", pod: corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodFailed}}, want: true},
		{name: "deleting", pod: corev1.Pod{ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &deleting}}, want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pod := tc.pod

			assert.Equal(t, tc.want, podIsDone(&pod))
		})
	}
}

// TestIsPodStartProblemReason checks reason grouping: kubelet and scheduler are problems,
// "progress" and unknown ones are not.
func TestIsPodStartProblemReason(t *testing.T) {
	tests := map[string]bool{
		WaitingReasonImagePullBackOff:           true,
		WaitingReasonCreateContainerConfigError: true,
		WaitingReasonCrashLoopBackOff:           true,
		corev1.PodReasonUnschedulable:           true,
		corev1.PodReasonSchedulerError:          true,
		corev1.PodReasonSchedulingGated:         false, // external controller pause, not a problem
		WaitingReasonContainerCreating:          false,
		WaitingReasonPodInitializing:            false,
		"":                                      false,
		"SomeFutureKubeletReason":               false,
	}

	for reason, want := range tests {
		t.Run("reason="+reason, func(t *testing.T) {
			assert.Equal(t, want, isPodStartProblemReason(reason))
		})
	}
}
