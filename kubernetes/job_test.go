package k8s

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/contracts"
)

// TestIsTransitionAllowed checks the allowed transition map.
func TestIsTransitionAllowed(t *testing.T) {
	tests := []struct {
		name     string
		old      contracts.JobStatus
		new      contracts.JobStatus
		expected bool
	}{
		{name: "'' -> Created", old: "", new: JobCreated, expected: true},
		{name: "Created -> Pending", old: JobCreated, new: JobPending, expected: true},
		{name: "Created -> Running", old: JobCreated, new: JobRunning, expected: true},
		{name: "Created -> Deleted", old: JobCreated, new: JobDeleted, expected: true},
		{name: "Pending -> Running", old: JobPending, new: JobRunning, expected: true},
		{name: "Pending -> RunningInit", old: JobPending, new: JobRunningInit, expected: true},
		{name: "Pending -> PendingError", old: JobPending, new: JobPendingError, expected: true},
		{name: "Pending -> FailedInit", old: JobPending, new: JobFailedInit, expected: true},
		{name: "Running -> Succeeded", old: JobRunning, new: JobSucceeded, expected: true},
		{name: "Running -> Failed", old: JobRunning, new: JobFailed, expected: true},
		{name: "Running -> Completing", old: JobRunning, new: JobCompleting, expected: true},
		{name: "Running -> Deleted", old: JobRunning, new: JobDeleted, expected: true},
		{name: "Completing -> Succeeded", old: JobCompleting, new: JobSucceeded, expected: true},
		{name: "Completing -> Failed", old: JobCompleting, new: JobFailed, expected: true},
		{name: "Succeeded -> Deleted", old: JobSucceeded, new: JobDeleted, expected: true},
		{name: "Succeeded -> DeletedTTL", old: JobSucceeded, new: JobDeletedTTL, expected: true},
		{name: "Failed -> Retrying", old: JobFailed, new: JobRetrying, expected: true},
		{name: "Failed -> Deleted", old: JobFailed, new: JobDeleted, expected: true},
		{name: "FailedDeadline -> Deleted", old: JobFailedDeadline, new: JobDeleted, expected: true},
		{name: "FailedInit -> Failed", old: JobFailedInit, new: JobFailed, expected: true},
		{name: "FailedInit -> Retrying", old: JobFailedInit, new: JobRetrying, expected: true},
		{name: "FailedInit -> RunningInit", old: JobFailedInit, new: JobRunningInit, expected: true},
		{name: "FailedInit -> Running", old: JobFailedInit, new: JobRunning, expected: true},
		{name: "FailedInit -> FailedDeadline", old: JobFailedInit, new: JobFailedDeadline, expected: true},
		{name: "Retrying -> Running", old: JobRetrying, new: JobRunning, expected: true},
		{name: "Retrying -> Pending", old: JobRetrying, new: JobPending, expected: true},
		{name: "Retrying -> Failed", old: JobRetrying, new: JobFailed, expected: true},
		{name: "Retrying -> RunningInit", old: JobRetrying, new: JobRunningInit, expected: true},
		{name: "Retrying -> FailedInit", old: JobRetrying, new: JobFailedInit, expected: true},
		{name: "Running -> Suspended", old: JobRunning, new: JobSuspended, expected: true},
		{name: "Created -> Suspended", old: JobCreated, new: JobSuspended, expected: true},
		{name: "Pending -> Suspended", old: JobPending, new: JobSuspended, expected: true},
		{name: "PendingError -> Suspended", old: JobPendingError, new: JobSuspended, expected: true},
		{name: "RunningInit -> Suspended", old: JobRunningInit, new: JobSuspended, expected: true},
		{name: "Suspended -> Running", old: JobSuspended, new: JobRunning, expected: true},
		{name: "Suspended -> Pending", old: JobSuspended, new: JobPending, expected: true},
		{name: "Suspended -> PendingError", old: JobSuspended, new: JobPendingError, expected: true},
		{name: "Suspended -> RunningInit", old: JobSuspended, new: JobRunningInit, expected: true},
		{name: "Suspended -> Failed", old: JobSuspended, new: JobFailed, expected: true},
		{name: "Suspended -> FailedDeadline", old: JobSuspended, new: JobFailedDeadline, expected: true},
		{name: "Suspended -> Deleted", old: JobSuspended, new: JobDeleted, expected: true},
		{name: "Suspended -> Succeeded", old: JobSuspended, new: JobSucceeded, expected: true},
		{name: "Suspended -> Created", old: JobSuspended, new: JobCreated, expected: true},
		{name: "DeletedTTL -> Deleted", old: JobDeletedTTL, new: JobDeleted, expected: true},
		{name: "Succeeded -> Running (forbidden)", old: JobSucceeded, new: JobRunning, expected: false},
		{name: "Failed -> Succeeded", old: JobFailed, new: JobSucceeded, expected: true},
		{name: "Deleted -> Running (forbidden)", old: JobDeleted, new: JobRunning, expected: false},
		{name: "Running -> Pending (forbidden)", old: JobRunning, new: JobPending, expected: false},
		{name: "Retrying -> Succeeded", old: JobRetrying, new: JobSucceeded, expected: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := IsTransitionAllowed(tt.old, tt.new)
			assert.Equal(t, tt.expected, result, "old=%q new=%q", tt.old, tt.new)
		})
	}
}

// TestPrepareLabels_TriggerBySource checks that the task source is converted into the trigger-by label.
func TestPrepareLabels_TriggerBySource(t *testing.T) {
	tests := []struct {
		name     string
		source   string
		expected string
	}{
		{name: "empty source -> redis", source: "", expected: contracts.TriggerRedis},
		{name: "api source -> api", source: contracts.TriggerAPI, expected: contracts.TriggerAPI},
		{name: "redis source -> redis", source: contracts.TriggerRedis, expected: contracts.TriggerRedis},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			task := &contracts.JobTask{
				ID:     "task-1",
				Type:   "test-action",
				Source: tt.source,
			}

			labels := prepareLabels("", task, nil)

			assert.Equal(t, tt.expected, labels["trigger-by"])
		})
	}
}

// TestPrepareJobFromCronJob_Trigger checks that the passed trigger goes into the trigger-by label
// and the Job name is taken from the task id.
func TestPrepareJobFromCronJob_Trigger(t *testing.T) {
	cronJob := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cronjob-test",
			Namespace: "test-namespace",
		},
		Spec: batchv1.CronJobSpec{
			Schedule: "*/5 * * * *",
			JobTemplate: batchv1.JobTemplateSpec{
				Spec: batchv1.JobSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							RestartPolicy: corev1.RestartPolicyNever,
							Containers: []corev1.Container{
								{Name: "main", Image: "alpine:latest"},
							},
						},
					},
				},
			},
		},
	}

	tests := []struct {
		name     string
		trigger  string
		expected string
	}{
		{name: "api trigger", trigger: contracts.TriggerAPI, expected: contracts.TriggerAPI},
		{name: "redis trigger", trigger: contracts.TriggerRedis, expected: contracts.TriggerRedis},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			task := &contracts.JobTask{ID: "task-id", Type: "test-action", Source: tt.trigger}

			job, err := PrepareJobFromCronJob(context.Background(), cronJob, task, tt.trigger, nil)
			require.NoError(t, err)
			assert.Equal(t, "task-id", job.Name, "Job name = task id")
			assert.Equal(t, tt.expected, job.Labels["trigger-by"])
			assert.Equal(t, "task-id", job.Labels["job_id"])
			assert.Equal(t, "test-action", job.Labels["job_type"])
		})
	}
}

// TestPrepareJobFromCronJob_ManualRun checks a manual CronJob run end to end: the task id becomes
// the Job name and the `job_id` label (on the Job AND the pod template — a pod event may come before the Job event),
// the template labels and annotations are preserved, and the CronJob object from the informer cache is not mutated.
func TestPrepareJobFromCronJob_ManualRun(t *testing.T) {
	const taskID = "9f1c7a3e5b2d4c08"

	templateLabels := map[string]string{
		"owner":      "kretto",
		"job_type":   "perf-test",
		"trigger-by": contracts.TriggerSchedule,
	}
	templateAnnotations := map[string]string{"github.com/kretto-io/kretto/parent": "cronJob"}

	cronJob := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: "cronjob-perf-test", Namespace: "test-namespace"},
		Spec: batchv1.CronJobSpec{
			JobTemplate: batchv1.JobTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      templateLabels,
					Annotations: templateAnnotations,
				},
				Spec: batchv1.JobSpec{
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{
							Labels:      templateLabels,
							Annotations: templateAnnotations,
						},
						Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever},
					},
				},
			},
		},
	}

	task := &contracts.JobTask{ID: taskID, Type: "perf-test", Source: contracts.TriggerManual}

	job, err := PrepareJobFromCronJob(context.Background(), cronJob, task, contracts.TriggerManual, nil)
	require.NoError(t, err)

	assert.Equal(t, taskID, job.Name, "Job name = task id: dedup and AE/poll addressing rely on it")

	// The run key and attribution are on the Job itself
	assert.Equal(t, taskID, job.Labels["job_id"])
	assert.Equal(t, "perf-test", job.Labels["job_type"])
	assert.Equal(t, contracts.TriggerManual, job.Labels["trigger-by"])
	assert.Equal(t, OwnerLabelValue, job.Labels[OwnerLabelKey], "new Jobs are labelled with the new value")

	// …and on the pod template: a pod event may come before the Job event
	assert.Equal(t, taskID, job.Spec.Template.Labels["job_id"])
	assert.Equal(t, contracts.TriggerManual, job.Spec.Template.Labels["trigger-by"])

	// The origin annotation is needed by the pod controller to distinguish cron pods
	assert.Equal(t, "cronJob", job.Annotations["github.com/kretto-io/kretto/parent"])
	assert.Equal(t, "cronJob", job.Spec.Template.Annotations["github.com/kretto-io/kretto/parent"])

	// The ownerReference to the CronJob is preserved
	require.Len(t, job.OwnerReferences, 1)
	assert.Equal(t, "CronJob", job.OwnerReferences[0].Kind)

	// The input object (from the informer cache) is not mutated
	assert.NotContains(t, cronJob.Spec.JobTemplate.Labels, "job_id")
	assert.NotContains(t, cronJob.Spec.JobTemplate.Spec.Template.Labels, "job_id")
}

// TestGetJobStatus_ReadyCheck checks that a job with active=1 but ready=0/nil returns JobCreated, not JobRunning.
func TestGetJobStatus_ReadyCheck(t *testing.T) {
	startTime := metav1.Now()

	tests := []struct {
		name     string
		job      *batchv1.Job
		expected contracts.JobStatus
	}{
		{
			name: "active=1, ready=nil → JobCreated",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{
					StartTime: &startTime,
					Active:    1,
					Ready:     nil,
				},
			},
			expected: JobCreated,
		},
		{
			name: "active=1, ready=0 → JobCreated",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{
					StartTime: &startTime,
					Active:    1,
					Ready:     ptr.To[int32](0),
				},
			},
			expected: JobCreated,
		},
		{
			name: "active=1, ready=1 → JobRunning",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{
					StartTime: &startTime,
					Active:    1,
					Ready:     ptr.To[int32](1),
				},
			},
			expected: JobRunning,
		},
		{
			name: "startTime=nil → JobCreated",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{
					Active: 1,
					Ready:  ptr.To[int32](1),
				},
			},
			expected: JobCreated,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := GetJobStatus(tt.job, "")
			assert.Equal(t, tt.expected, result)
		})
	}
}

// TestGetJobStatus_FailedInitOverride checks that the final Failed condition
// overrides the intermediate FailedInit (otherwise the job would get stuck in FailedInit).
func TestGetJobStatus_FailedInitOverride(t *testing.T) {
	startTime := metav1.Now()

	tests := []struct {
		name     string
		job      *batchv1.Job
		old      contracts.JobStatus
		expected contracts.JobStatus
	}{
		{
			name: "FailedInit + Failed condition → Failed",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{
					StartTime: &startTime,
					Conditions: []batchv1.JobCondition{
						{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"},
					},
				},
			},
			old:      JobFailedInit,
			expected: JobFailed,
		},
		{
			name: "FailedInit + Failed condition DeadlineExceeded → FailedDeadline",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{
					StartTime: &startTime,
					Conditions: []batchv1.JobCondition{
						{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "DeadlineExceeded"},
					},
				},
			},
			old:      JobFailedInit,
			expected: JobFailedDeadline,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := GetJobStatus(tt.job, tt.old)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// TestGetJobStatus_FailureTarget checks that the first phase of the terminal condition
// (FailureTarget, k8s ≥ 1.31) gives the Failed/FailedDeadline status, not "Failed by counter".
// Without this the Job between FailureTarget and Failed counts as failed without a reason and completion time.
func TestGetJobStatus_FailureTarget(t *testing.T) {
	startTime := metav1.Now()

	tests := []struct {
		name     string
		job      *batchv1.Job
		expected contracts.JobStatus
	}{
		{
			name: "FailureTarget BackoffLimitExceeded → Failed",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{
					StartTime: &startTime,
					Failed:    2,
					Conditions: []batchv1.JobCondition{
						{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"},
					},
				},
			},
			expected: JobFailed,
		},
		{
			name: "FailureTarget DeadlineExceeded → FailedDeadline",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{
					StartTime: &startTime,
					Conditions: []batchv1.JobCondition{
						{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, Reason: "DeadlineExceeded"},
					},
				},
			},
			expected: JobFailedDeadline,
		},
		{
			name: "FailureTarget and Failed together still Failed",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{
					StartTime: &startTime,
					Failed:    3,
					Conditions: []batchv1.JobCondition{
						{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"},
						{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"},
					},
				},
			},
			expected: JobFailed,
		},
		{
			// Reason is taken from Failed, not from FailureTarget: with different reasons this is visible
			// in the status (DeadlineExceeded in FailureTarget must not "win").
			name: "reason is taken from Failed, priority does not depend on order (FailureTarget first)",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{
					StartTime: &startTime,
					Failed:    3,
					Conditions: []batchv1.JobCondition{
						{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, Reason: "DeadlineExceeded"},
						{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"},
					},
				},
			},
			expected: JobFailed,
		},
		{
			name: "reason is taken from Failed, priority does not depend on order (Failed first)",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{
					StartTime: &startTime,
					Failed:    3,
					Conditions: []batchv1.JobCondition{
						{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"},
						{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, Reason: "DeadlineExceeded"},
					},
				},
			},
			expected: JobFailed,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, GetJobStatus(tt.job, ""))
		})
	}
}

// TestGetJobStatus_DeletionTTL checks the deletion branch: TTL is counted from the completion time
// (completionTime or the terminal condition), and a missing TTL does not panic.
func TestGetJobStatus_DeletionTTL(t *testing.T) {
	t.Run("a job without TTL does not panic on deletion and is not counted as TTL", func(t *testing.T) {
		completed := metav1.NewTime(time.Now().Add(-time.Hour))
		deleted := metav1.Now()
		job := &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &deleted},
			Status: batchv1.JobStatus{
				StartTime:      &completed,
				CompletionTime: &completed,
				Conditions: []batchv1.JobCondition{
					{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded", LastProbeTime: completed},
				},
			},
		}

		assert.NotPanics(t, func() {
			assert.Equal(t, JobDeleted, GetJobStatus(job, ""))
		})
	})

	t.Run("deletedTTL by completionTime", func(t *testing.T) {
		completed := metav1.NewTime(time.Now().Add(-2 * time.Hour))
		deleted := metav1.NewTime(completed.Add(90 * time.Minute))
		job := &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &deleted},
			Spec:       batchv1.JobSpec{TTLSecondsAfterFinished: ptr.To[int32](3600)},
			Status: batchv1.JobStatus{
				StartTime:      &completed,
				CompletionTime: &completed,
			},
		}

		assert.Equal(t, JobDeletedTTL, GetJobStatus(job, ""))
	})

	t.Run("deletedTTL by failureTarget when failed is not published yet", func(t *testing.T) {
		failedAt := metav1.NewTime(time.Now().Add(-2 * time.Hour))
		deleted := metav1.NewTime(failedAt.Add(90 * time.Minute))
		job := &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &deleted},
			Spec:       batchv1.JobSpec{TTLSecondsAfterFinished: ptr.To[int32](3600)},
			Status: batchv1.JobStatus{
				StartTime: &failedAt,
				Failed:    3,
				Conditions: []batchv1.JobCondition{
					{
						Type:          batchv1.JobFailureTarget,
						Status:        corev1.ConditionTrue,
						Reason:        "BackoffLimitExceeded",
						LastProbeTime: failedAt,
					},
				},
			},
		}

		assert.Equal(t, JobDeletedTTL, GetJobStatus(job, ""))
	})

	t.Run("deletion before the TTL deadline — plain Deleted", func(t *testing.T) {
		completed := metav1.NewTime(time.Now().Add(-time.Minute))
		deleted := metav1.NewTime(completed.Add(10 * time.Minute))
		job := &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &deleted},
			Spec:       batchv1.JobSpec{TTLSecondsAfterFinished: ptr.To[int32](3600)},
			Status: batchv1.JobStatus{
				StartTime:      &completed,
				CompletionTime: &completed,
			},
		}

		assert.Equal(t, JobDeleted, GetJobStatus(job, ""))
	})
}

// TestGetJobFailureReason checks the source of the failure reason: the terminal Failed condition,
// and before it is published — FailureTarget with the same reason.
func TestGetJobFailureReason(t *testing.T) {
	t.Run("nil job", func(t *testing.T) {
		assert.Empty(t, GetJobFailureReason(nil))
	})

	t.Run("failed condition", func(t *testing.T) {
		job := &batchv1.Job{Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{
			{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"},
		}}}

		assert.Equal(t, "BackoffLimitExceeded", GetJobFailureReason(job))
	})

	t.Run("failureTarget before failed is published", func(t *testing.T) {
		job := &batchv1.Job{Status: batchv1.JobStatus{
			Failed: 2,
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"},
			},
		}}

		assert.Equal(t, "BackoffLimitExceeded", GetJobFailureReason(job))
	})

	t.Run("no terminal condition", func(t *testing.T) {
		job := &batchv1.Job{Status: batchv1.JobStatus{
			Failed: 1,
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobComplete, Status: corev1.ConditionTrue, Reason: "CompletionsReached"},
			},
		}}

		assert.Empty(t, GetJobFailureReason(job))
	})
}

// TestGetJobStatus_Suspended checks suspend/resume detection and condition priority.
func TestGetJobStatus_Suspended(t *testing.T) {
	startTime := metav1.Now()

	tests := []struct {
		name     string
		job      *batchv1.Job
		old      contracts.JobStatus
		expected contracts.JobStatus
	}{
		{
			name: "Suspended=True → Suspended",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{
					StartTime: &startTime,
					Conditions: []batchv1.JobCondition{
						{Type: batchv1.JobSuspended, Status: corev1.ConditionTrue, Reason: "JobSuspended"},
					},
				},
			},
			old:      JobRunning,
			expected: JobSuspended,
		},
		{
			name: "Suspended=True with StartTime=nil → Suspended",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{
					Conditions: []batchv1.JobCondition{
						{Type: batchv1.JobSuspended, Status: corev1.ConditionTrue, Reason: "JobSuspended"},
					},
				},
			},
			old:      JobCreated,
			expected: JobSuspended,
		},
		{
			name: "Resume: Suspended=False + Active>0 (Ready=0) → Created",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{
					StartTime: &startTime,
					Active:    1,
					Conditions: []batchv1.JobCondition{
						{Type: batchv1.JobSuspended, Status: corev1.ConditionFalse, Reason: "JobResumed"},
					},
				},
			},
			old:      JobSuspended,
			expected: JobCreated,
		},
		{
			name: "Resume: Suspended=False + Active>0 + Ready=1 → Running",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{
					StartTime: &startTime,
					Active:    1,
					Ready:     ptr.To[int32](1),
					Conditions: []batchv1.JobCondition{
						{Type: batchv1.JobSuspended, Status: corev1.ConditionFalse, Reason: "JobResumed"},
					},
				},
			},
			old:      JobSuspended,
			expected: JobRunning,
		},
		{
			name: "Complete takes precedence over Suspended → Succeeded",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{
					StartTime: &startTime,
					Conditions: []batchv1.JobCondition{
						{Type: batchv1.JobSuspended, Status: corev1.ConditionTrue, Reason: "JobSuspended"},
						{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
					},
				},
			},
			old:      JobSuspended,
			expected: JobSucceeded,
		},
		{
			name: "Failed(DeadlineExceeded) takes precedence over Suspended → FailedDeadline",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{
					StartTime: &startTime,
					Conditions: []batchv1.JobCondition{
						{Type: batchv1.JobSuspended, Status: corev1.ConditionTrue, Reason: "JobSuspended"},
						{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "DeadlineExceeded"},
					},
				},
			},
			old:      JobSuspended,
			expected: JobFailedDeadline,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := GetJobStatus(tt.job, tt.old)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// newSidecarJobActionSpec returns an ActionSpec with an init container, a sidecar, and a volume
// for checking Job assembly with sidecars.
func newSidecarJobActionSpec() actionv1.ActionSpec {
	grace := int64(10)

	return actionv1.ActionSpec{
		Params: &actionv1.ParamsConfig{},
		Spec: &actionv1.SpecConfig{
			Container: &actionv1.Container{
				Name:  "main",
				Image: "example/main:latest",
				VolumeMounts: []corev1.VolumeMount{
					{Name: "shared", MountPath: "/data"},
				},
			},
			InitContainers: []actionv1.Container{
				{Name: "init", Image: "example/init:latest"},
			},
			Sidecars: []actionv1.Container{
				{Name: "watcher", Image: "example/watcher:latest"},
			},
			Volumes: []actionv1.Volume{
				{Name: "shared", VolumeSource: actionv1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
			},
			TerminationGracePeriodSeconds: &grace,
			TTLSecondsAfterFinished:       3600,
			BackoffLimit:                  ptr.To(int32(6)),
			ActiveDeadlineSeconds:         1800,
		},
	}
}

// TestPrepareJob_Sidecars checks that sidecars render into init containers with restartPolicy Always,
// the main container gets the name from spec.container.name and its volumeMounts,
// and terminationGracePeriodSeconds is passed into the pod spec.
func TestPrepareJob_Sidecars(t *testing.T) {
	setSidecarsEnabled(t, 29, nil)

	task := &contracts.JobTask{ID: "task-1", Type: "report"}

	job, err := PrepareJob(context.Background(), task, "", "report-task-1", newSidecarJobActionSpec(), nil)
	require.NoError(t, err)
	require.NotNil(t, job)

	podSpec := job.Spec.Template.Spec

	// A regular init container goes first, without restartPolicy.
	require.Len(t, podSpec.InitContainers, 2)
	assert.Equal(t, "init", podSpec.InitContainers[0].Name)
	assert.Nil(t, podSpec.InitContainers[0].RestartPolicy)

	// The sidecar goes after the init container and has restartPolicy Always.
	assert.Equal(t, "watcher", podSpec.InitContainers[1].Name)
	require.NotNil(t, podSpec.InitContainers[1].RestartPolicy)
	assert.Equal(t, corev1.ContainerRestartPolicyAlways, *podSpec.InitContainers[1].RestartPolicy)

	// The main container: the name from spec.container.name, volumeMounts passed through.
	require.Len(t, podSpec.Containers, 1)
	assert.Equal(t, "main", podSpec.Containers[0].Name)
	assert.Equal(t, []corev1.VolumeMount{{Name: "shared", MountPath: "/data"}}, podSpec.Containers[0].VolumeMounts)

	// terminationGracePeriodSeconds.
	require.NotNil(t, podSpec.TerminationGracePeriodSeconds)
	assert.Equal(t, int64(10), *podSpec.TerminationGracePeriodSeconds)
}

// TestPrepareJob_SidecarsDisabled checks that with sidecar support disabled
// PrepareJob returns an error if the spec has sidecars.
func TestPrepareJob_SidecarsDisabled(t *testing.T) {
	setSidecarsEnabled(t, 28, nil)

	task := &contracts.JobTask{ID: "task-1", Type: "report"}

	_, err := PrepareJob(context.Background(), task, "", "report-task-1", newSidecarJobActionSpec(), nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "sidecars are disabled")
}

// TestPrepareJob_ServiceAccountName checks that serviceAccountName
// is passed into the Job pod spec.
func TestPrepareJob_ServiceAccountName(t *testing.T) {
	spec := actionv1.ActionSpec{
		Params: &actionv1.ParamsConfig{},
		Spec: &actionv1.SpecConfig{
			Container: &actionv1.Container{
				Name:  "main",
				Image: "example/main:latest",
			},
			ServiceAccountName:      "report-sa",
			TTLSecondsAfterFinished: 3600,
			BackoffLimit:            ptr.To(int32(6)),
			ActiveDeadlineSeconds:   1800,
		},
	}

	task := &contracts.JobTask{ID: "task-1", Type: "report"}

	job, err := PrepareJob(context.Background(), task, "", "report-task-1", spec, nil)
	require.NoError(t, err)
	require.NotNil(t, job)

	assert.Equal(t, "report-sa", job.Spec.Template.Spec.ServiceAccountName)
}

// TestPrepareJob_KeepsExplicitZeroBackoffLimit — an Action with an explicit backoffLimit: 0
// ("no retries") must turn into a Job with zero rather than the default 6 — otherwise
// a Job failure is retried and the AE does not reach Failed within the scenario budget.
func TestPrepareJob_KeepsExplicitZeroBackoffLimit(t *testing.T) {
	spec := actionv1.ActionSpec{
		Params: &actionv1.ParamsConfig{},
		Spec: &actionv1.SpecConfig{
			Container: &actionv1.Container{
				Name:  "main",
				Image: "example/main:latest",
			},
			TTLSecondsAfterFinished: 3600,
			BackoffLimit:            ptr.To(int32(0)),
			ActiveDeadlineSeconds:   1800,
		},
	}

	task := &contracts.JobTask{ID: "task-1", Type: "report"}

	job, err := PrepareJob(context.Background(), task, "", "report-task-1", spec, nil)
	require.NoError(t, err)
	require.NotNil(t, job)

	require.NotNil(t, job.Spec.BackoffLimit)
	assert.Equal(t, int32(0), *job.Spec.BackoffLimit, "an explicit zero (no retries) must reach the Job")
}

// TestPrepareJob_DNSConfig checks that dnsConfig is passed
// into the Job pod spec.
func TestPrepareJob_DNSConfig(t *testing.T) {
	spec := actionv1.ActionSpec{
		Params: &actionv1.ParamsConfig{},
		Spec: &actionv1.SpecConfig{
			Container: &actionv1.Container{
				Name:  "main",
				Image: "example/main:latest",
			},
			DNSConfig: &corev1.PodDNSConfig{
				Nameservers: []string{"8.8.8.8", "1.1.1.1"},
				Searches:    []string{"svc.cluster.local"},
				Options: []corev1.PodDNSConfigOption{
					{Name: "ndots", Value: ptr.To("5")},
				},
			},
			TTLSecondsAfterFinished: 3600,
			BackoffLimit:            ptr.To(int32(6)),
			ActiveDeadlineSeconds:   1800,
		},
	}

	task := &contracts.JobTask{ID: "task-1", Type: "report"}

	job, err := PrepareJob(context.Background(), task, "", "report-task-1", spec, nil)
	require.NoError(t, err)
	require.NotNil(t, job)

	dns := job.Spec.Template.Spec.DNSConfig
	require.NotNil(t, dns)
	assert.Equal(t, []string{"8.8.8.8", "1.1.1.1"}, dns.Nameservers)
	assert.Equal(t, []string{"svc.cluster.local"}, dns.Searches)
	require.Len(t, dns.Options, 1)
	assert.Equal(t, "ndots", dns.Options[0].Name)
	require.NotNil(t, dns.Options[0].Value)
	assert.Equal(t, "5", *dns.Options[0].Value)
}
