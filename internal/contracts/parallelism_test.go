package contracts

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
)

// multipodJob builds a Job with the given number of pods and applies mutate
func multipodJob(parallelism, completions int32, mutate func(*batchv1.Job)) *batchv1.Job {
	job := &batchv1.Job{
		Spec: batchv1.JobSpec{
			Parallelism:  ptr.To(parallelism),
			Completions:  ptr.To(completions),
			BackoffLimit: ptr.To(int32(6)),
		},
		Status: batchv1.JobStatus{StartTime: &metav1.Time{Time: time.Now().Add(-time.Minute)}},
	}

	if mutate != nil {
		mutate(job)
	}

	return job
}

// TestIsMultipodJob — the "multi-pod execution" sign is read from the Job itself,
// without touching the Action: the engine and metrics see it on any observation
func TestIsMultipodJob(t *testing.T) {
	assert.False(t, IsMultipodJob(nil), "nil — not multi-pod")
	assert.False(t, IsMultipodJob(&batchv1.Job{}), "fields not set — k8s counts 1/1")
	assert.False(t, IsMultipodJob(multipodJob(1, 1, nil)))
	assert.True(t, IsMultipodJob(multipodJob(3, 3, nil)))
	assert.True(t, IsMultipodJob(multipodJob(1, 5, nil)), "work queue: 1 pod, 5 successes needed")

	assert.Equal(t, int32(1), JobParallelism(&batchv1.Job{}))
	assert.Equal(t, int32(1), JobCompletions(&batchv1.Job{}))
	assert.Equal(t, int32(4), JobParallelism(multipodJob(4, 4, nil)))
	assert.Equal(t, int32(4), JobCompletions(multipodJob(4, 4, nil)))
}

// TestGetJobStatus_CompletingOnlyForSinglePod — the main guard: the success of one pod
// means "the execution is completing" only for a single-pod Job.
//
// Regression (before the fix): with a Job of completions: 3 the first successful pod gave Completing,
// i.e. "success is inevitable", although two other pods were still running and could fail.
func TestGetJobStatus_CompletingOnlyForSinglePod(t *testing.T) {
	succeeded := &batchv1.UncountedTerminatedPods{Succeeded: []types.UID{"pod-1"}}

	t.Run("one pod — Completing as before", func(t *testing.T) {
		job := multipodJob(1, 1, func(j *batchv1.Job) {
			j.Status.Active = 1
			j.Status.UncountedTerminatedPods = succeeded
		})

		assert.Equal(t, JobCompleting, GetJobStatus(job, ""))
	})

	t.Run("three pods — no Completing, the execution continues", func(t *testing.T) {
		job := multipodJob(3, 3, func(j *batchv1.Job) {
			j.Status.Active = 2
			j.Status.Ready = ptr.To(int32(2))
			j.Status.UncountedTerminatedPods = succeeded
		})

		assert.Equal(t, JobRunning, GetJobStatus(job, ""))
	})
}

// TestGetJobStatus_MultipodFailedPod — a failed pod does not announce execution failure:
// k8s replaces it while the retry budget is not exhausted (failed > backoffLimit).
//
// Without this rule the first failed pod gave Failed, and consumers took it
// as the final result (the same class of defect as an attempt failure of a single-pod Job).
func TestGetJobStatus_MultipodFailedPod(t *testing.T) {
	tests := []struct {
		name         string
		failed       int32
		active       int32
		backoffLimit int32
		want         JobStatus
	}{
		{name: "one failed, two running", failed: 1, active: 2, backoffLimit: 6, want: JobRunning},
		{name: "one failed, replacements not created yet", failed: 1, active: 0, backoffLimit: 6, want: JobRunning},
		{name: "budget exhausted", failed: 7, active: 0, backoffLimit: 6, want: JobFailed},
		{name: "no retries — failure right away", failed: 1, active: 0, backoffLimit: 0, want: JobFailed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job := multipodJob(3, 3, func(j *batchv1.Job) {
				j.Status.Failed = tt.failed
				j.Status.Active = tt.active
				j.Spec.BackoffLimit = ptr.To(tt.backoffLimit)
			})

			assert.Equal(t, tt.want, GetJobStatus(job, ""))
		})
	}
}

// TestGetJobStatus_MultipodTerminalConditions — the outcome of a multi-pod Job is announced
// by k8s conditions: Complete → Succeeded, Failed → Failed
func TestGetJobStatus_MultipodTerminalConditions(t *testing.T) {
	t.Run("Complete", func(t *testing.T) {
		job := multipodJob(3, 3, func(j *batchv1.Job) {
			j.Status.Succeeded = 3
			j.Status.Conditions = []batchv1.JobCondition{
				{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
			}
		})

		assert.Equal(t, JobSucceeded, GetJobStatus(job, ""))
	})

	t.Run("Failed", func(t *testing.T) {
		job := multipodJob(3, 3, func(j *batchv1.Job) {
			j.Status.Failed = 7
			j.Status.Conditions = []batchv1.JobCondition{
				{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"},
			}
		})

		assert.Equal(t, JobFailed, GetJobStatus(job, ""))
	})
}

// TestAttemptsJob_Multipod — in fan-out k8s counters count pods, not attempts:
// the execution has one "attempt", it must not be reported as the pod count
func TestAttemptsJob_Multipod(t *testing.T) {
	job := multipodJob(3, 3, func(j *batchv1.Job) {
		j.Status.Failed = 2
		j.Status.Succeeded = 3
	})

	require.Equal(t, int32(1), AttemptsJob(job, JobSucceeded))
	require.Equal(t, int32(1), AttemptsJob(job, JobFailed))
}
