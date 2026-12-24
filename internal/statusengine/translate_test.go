package statusengine

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/kretto-io/kretto/internal/contracts"
)

// TestJobProposal checks translation of a Job object into the proposed status.
func TestJobProposal(t *testing.T) {
	now := time.Now()

	tests := []struct {
		name string
		job  *batchv1.Job
		want contracts.JobStatus
	}{
		{
			name: "created-no-start-time",
			job:  &batchv1.Job{},
			want: contracts.JobCreated,
		},
		{
			name: "running",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{
					StartTime: &metav1.Time{Time: now},
					Active:    1,
					Ready:     ptr.To(int32(1)),
				},
			},
			want: contracts.JobRunning,
		},
		{
			name: "succeeded",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{
					StartTime:      &metav1.Time{Time: now},
					CompletionTime: &metav1.Time{Time: now},
					Conditions: []batchv1.JobCondition{
						{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
					},
				},
			},
			want: contracts.JobSucceeded,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, jobProposal(tt.job))
		})
	}
}

// TestPodProposal checks translation of a pod status into the proposed Job status.
func TestPodProposal(t *testing.T) {
	tests := []struct {
		name       string
		pod        *corev1.Pod
		wantStatus contracts.JobStatus
		wantReason string
		wantOK     bool
	}{
		{
			name: "init-container-running",
			pod: &corev1.Pod{
				Status: corev1.PodStatus{
					Phase: corev1.PodPending,
					InitContainerStatuses: []corev1.ContainerStatus{
						{Name: "init", Started: ptr.To(true)},
					},
				},
			},
			wantStatus: contracts.JobRunningInit,
			wantOK:     true,
		},
		{
			name: "init-container-error",
			pod: &corev1.Pod{
				Status: corev1.PodStatus{
					Phase: corev1.PodPending,
					InitContainerStatuses: []corev1.ContainerStatus{
						{
							Name:  "init",
							State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", Message: "boom"}},
						},
					},
				},
			},
			wantStatus: contracts.JobFailedInit,
			wantReason: "Error",
			wantOK:     true,
		},
		{
			name: "pending-container-creating",
			pod: &corev1.Pod{
				Status: corev1.PodStatus{
					Phase: corev1.PodPending,
					ContainerStatuses: []corev1.ContainerStatus{
						{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}},
					},
				},
			},
			wantStatus: contracts.JobPending,
			wantReason: "ContainerCreating",
			wantOK:     true,
		},
		{
			name: "pending-image-pull-backoff",
			pod: &corev1.Pod{
				Status: corev1.PodStatus{
					Phase: corev1.PodPending,
					ContainerStatuses: []corev1.ContainerStatus{
						{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}},
					},
				},
			},
			wantStatus: contracts.JobPendingError,
			wantReason: "ImagePullBackOff",
			wantOK:     true,
		},
		{
			name: "running",
			pod: &corev1.Pod{
				Status: corev1.PodStatus{Phase: corev1.PodRunning},
			},
			wantStatus: contracts.JobRunning,
			wantOK:     true,
		},
		{
			name: "creating-not-a-proposal",
			pod: &corev1.Pod{
				Status: corev1.PodStatus{Phase: corev1.PodSucceeded},
			},
			wantOK: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, reason, ok := podProposal(tt.pod)

			assert.Equal(t, tt.wantStatus, status)
			assert.Equal(t, tt.wantReason, reason)
			assert.Equal(t, tt.wantOK, ok)
		})
	}
}

// TestEventProposal checks translation of a FailedCreate event into a Job status.
func TestEventProposal(t *testing.T) {
	tests := []struct {
		name       string
		event      *corev1.Event
		wantStatus contracts.JobStatus
		wantReason string
		wantOK     bool
	}{
		{
			name: "failed-create-job",
			event: &corev1.Event{
				Reason:         "FailedCreate",
				InvolvedObject: corev1.ObjectReference{Kind: "Job"},
				Message:        "service account not found",
			},
			wantStatus: contracts.JobFailedCreate,
			wantReason: "ServiceAccountNotFound",
			wantOK:     true,
		},
		{
			name:   "nil-event",
			event:  nil,
			wantOK: false,
		},
		{
			name: "wrong-reason",
			event: &corev1.Event{
				Reason:         "Killing",
				InvolvedObject: corev1.ObjectReference{Kind: "Job"},
			},
			wantOK: false,
		},
		{
			name: "wrong-kind",
			event: &corev1.Event{
				Reason:         "FailedCreate",
				InvolvedObject: corev1.ObjectReference{Kind: "Pod"},
			},
			wantOK: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, reason, ok := eventProposal(tt.event)

			assert.Equal(t, tt.wantStatus, status)
			assert.Equal(t, tt.wantReason, reason)
			assert.Equal(t, tt.wantOK, ok)
		})
	}
}

// TestClassifyFailedCreateReason checks extraction of a stable reason
// category from the FailedCreate message (including case-insensitivity).
func TestClassifyFailedCreateReason(t *testing.T) {
	tests := []struct {
		message string
		want    string
	}{
		{"service account not found", "ServiceAccountNotFound"},
		{"SERVICE ACCOUNT missing", "ServiceAccountNotFound"},
		{"quota exceeded", "QuotaExceeded"},
		{"denied by admission webhook", "DeniedByAdmission"},
		{"some other error", "FailedCreate"},
	}

	for _, tt := range tests {
		assert.Equal(t, tt.want, classifyFailedCreateReason(tt.message), "message=%q", tt.message)
	}
}
