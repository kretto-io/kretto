package dispatcher

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/kretto-io/kretto/internal/contracts"
)

// TestJobStartedAt checks parsing the Job start time.
//
// Regression: the converter used to do job.Status.StartTime.Time without a check, and GET /api/v1/jobs
// panicked (502) if the Job had no status.startTime yet (created but not started).
func TestJobStartedAt(t *testing.T) {
	t.Run("nil start time means the job has not started yet", func(t *testing.T) {
		assert.Nil(t, jobStartedAt(v1.Job{}))
	})

	t.Run("zero start time is treated as not started", func(t *testing.T) {
		assert.Nil(t, jobStartedAt(v1.Job{Status: v1.JobStatus{StartTime: &metav1.Time{}}}))
	})

	t.Run("returns the start time when it is set", func(t *testing.T) {
		want := time.Date(2026, 9, 17, 16, 42, 15, 0, time.UTC)

		got := jobStartedAt(v1.Job{Status: v1.JobStatus{StartTime: &metav1.Time{Time: want}}})

		require.NotNil(t, got)
		assert.True(t, got.Equal(want), "expected %s, got %s", want, got)
	})
}

// TestCronJobSuspended checks that a missing spec.suspend (nil) is read as "not suspended",
// instead of crashing: the converter used to dereference the pointer without a check.
func TestCronJobSuspended(t *testing.T) {
	assert.False(t, cronJobSuspended(v1.CronJob{}), "nil spec.suspend must not be suspended")
	assert.False(t, cronJobSuspended(v1.CronJob{Spec: v1.CronJobSpec{Suspend: ptr.To(false)}}))
	assert.True(t, cronJobSuspended(v1.CronJob{Spec: v1.CronJobSpec{Suspend: ptr.To(true)}}))
}

// TestCronJobLastScheduleTime: nil and zero → nil ("never ran yet"), a set time → pointer.
func TestCronJobLastScheduleTime(t *testing.T) {
	t.Run("nil last schedule time means the cronjob has never run", func(t *testing.T) {
		assert.Nil(t, cronJobLastScheduleTime(v1.CronJob{}))
	})

	t.Run("zero last schedule time is treated as never run", func(t *testing.T) {
		cronJob := v1.CronJob{Status: v1.CronJobStatus{LastScheduleTime: &metav1.Time{}}}

		assert.Nil(t, cronJobLastScheduleTime(cronJob))
	})

	t.Run("returns the last schedule time when it is set", func(t *testing.T) {
		want := time.Date(2026, 9, 17, 16, 0, 0, 0, time.UTC)
		cronJob := v1.CronJob{Status: v1.CronJobStatus{LastScheduleTime: &metav1.Time{Time: want}}}

		got := cronJobLastScheduleTime(cronJob)

		require.NotNil(t, got)
		assert.True(t, got.Equal(want), "expected %s, got %s", want, got)
	})
}

// TestJobTerminal — the guard for the `terminal` flag in the Job endpoints response: terminality by
// vocabulary ≠ the final outcome. A Job in the retry window (`Failed`, budget not exhausted) is served as
// terminal=false, a final failure — true.
func TestJobTerminal(t *testing.T) {
	jobWith := func(failed int32, backoffLimit *int32) *v1.Job {
		job := &v1.Job{}
		job.Status.Failed = failed

		if backoffLimit != nil {
			job.Spec.BackoffLimit = backoffLimit
		}

		return job
	}

	twoAttempts := ptr.To(int32(2))

	tests := []struct {
		name      string
		state     contracts.JobStatus
		stateKube contracts.JobStatus
		job       *v1.Job
		want      bool
	}{
		{name: "retry window: Failed with budget not exhausted", state: contracts.JobFailed, job: jobWith(1, twoAttempts), want: false},
		// The k8s threshold is `failed > backoffLimit`: with backoffLimit=2 the second failure is not final yet
		{name: "exactly at the budget boundary — not final", state: contracts.JobFailed, job: jobWith(2, twoAttempts), want: false},
		{name: "final failure", state: contracts.JobFailed, job: jobWith(3, twoAttempts), want: true},
		{name: "phase status", state: contracts.JobRunning, job: jobWith(0, twoAttempts), want: false},
		{name: "empty cache — computed from the object", state: "", stateKube: contracts.JobSucceeded, job: jobWith(0, twoAttempts), want: true},
		{name: "empty cache and retry window", state: "", stateKube: contracts.JobFailed, job: jobWith(1, twoAttempts), want: false},
		// FailedCreate — a deliberate divergence: the limiter slot is already free (slotFree),
		// but the result is not final — the outcome may still become FailedInfra/Failed after the watchdog
		{name: "FailedCreate — slot free, but the result is not final", state: contracts.JobFailedCreate, job: jobWith(0, twoAttempts), want: false},
		{name: "FailedInfra — the watchdog verdict", state: contracts.JobFailedInfra, job: jobWith(0, twoAttempts), want: true},
		{name: "Deleted — the execution is gone", state: contracts.JobDeleted, job: jobWith(0, twoAttempts), want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, jobTerminal(tt.state, tt.stateKube, tt.job))
		})
	}
}
