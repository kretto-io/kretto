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
)

// TestDurationJob checks Job duration calculation for different states and edge cases.
// It also pins that the duration does not lose units
// (time.Duration(x.Seconds()) would give nanoseconds instead of seconds).
//
// Route: Job fixture -> DurationJob(job, state) -> expected duration
func TestDurationJob(t *testing.T) {
	now := time.Now()
	startTime := now.Add(-30 * time.Second)
	// CreationTimestamp is always before the start
	creationTime := startTime.Add(-10 * time.Second)

	newJob := func() *batchv1.Job {
		return &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(creationTime)},
			Status:     batchv1.JobStatus{StartTime: &metav1.Time{Time: startTime}},
		}
	}

	t.Run("nil job returns zero", func(t *testing.T) {
		assert.Zero(t, DurationJob(nil, JobSucceeded))
	})

	t.Run("succeeded keeps units and fractions", func(t *testing.T) {
		job := newJob()
		job.Status.CompletionTime = &metav1.Time{Time: startTime.Add(72*time.Second + 500*time.Millisecond)}

		// 72.5s, not 72ns (regression on the units bug)
		assert.InDelta(t, 72.5, DurationJob(job, JobSucceeded).Seconds(), 0.001)
	})

	t.Run("succeeded without start returns zero", func(t *testing.T) {
		job := newJob()
		job.Status.StartTime = nil
		job.Status.CompletionTime = &metav1.Time{Time: now}

		assert.Zero(t, DurationJob(job, JobSucceeded))
	})

	t.Run("succeeded without completion returns zero", func(t *testing.T) {
		assert.Zero(t, DurationJob(newJob(), JobSucceeded))
	})

	t.Run("failed uses JobFailed condition lastProbeTime", func(t *testing.T) {
		job := newJob()
		job.Status.Conditions = []batchv1.JobCondition{
			{
				Type:          batchv1.JobFailed,
				Status:        corev1.ConditionTrue,
				LastProbeTime: metav1.NewTime(startTime.Add(20 * time.Second)),
			},
		}

		assert.InDelta(t, 20.0, DurationJob(job, JobFailed).Seconds(), 0.001)
	})

	t.Run("failed uses failureTarget lastProbeTime until failed is published", func(t *testing.T) {
		job := newJob()
		job.Status.Conditions = []batchv1.JobCondition{
			{
				Type:          batchv1.JobFailureTarget,
				Status:        corev1.ConditionTrue,
				Reason:        "BackoffLimitExceeded",
				LastProbeTime: metav1.NewTime(startTime.Add(20 * time.Second)),
			},
		}

		assert.InDelta(t, 20.0, DurationJob(job, JobFailed).Seconds(), 0.001)
	})

	t.Run("failed without condition counts from start", func(t *testing.T) {
		assert.InDelta(t, 30.0, DurationJob(newJob(), JobFailed).Seconds(), 1.0)
		assert.InDelta(t, 30.0, DurationJob(newJob(), JobFailedDeadline).Seconds(), 1.0)
	})

	t.Run("failed without start returns zero", func(t *testing.T) {
		job := newJob()
		job.Status.StartTime = nil

		assert.Zero(t, DurationJob(job, JobFailed))
	})

	t.Run("failed init counts from start not from creation", func(t *testing.T) {
		// start = now-30s, creation = now-40s → expect ~30s, not ~40s
		assert.InDelta(t, 30.0, DurationJob(newJob(), JobFailedInit).Seconds(), 1.0)
	})

	t.Run("failed create without start counts from creation", func(t *testing.T) {
		job := newJob()
		job.Status.StartTime = nil

		assert.InDelta(t, 40.0, DurationJob(job, JobFailedCreate).Seconds(), 1.0)
	})

	t.Run("running counts from start", func(t *testing.T) {
		assert.InDelta(t, 30.0, DurationJob(newJob(), JobRunning).Seconds(), 1.0)
	})

	t.Run("deleted statuses have no duration", func(t *testing.T) {
		assert.Zero(t, DurationJob(newJob(), JobDeleted))
		assert.Zero(t, DurationJob(newJob(), JobDeletedTTL))
	})
}

// TestCompletionTimeJob checks the actual Job completion time calculation.
//
// Route: Job fixture -> CompletionTimeJob(job) -> expected time
func TestCompletionTimeJob(t *testing.T) {
	completed := time.Now()
	probe := completed.Add(-30 * time.Second)

	t.Run("nil job returns zero", func(t *testing.T) {
		assert.True(t, CompletionTimeJob(nil).IsZero())
	})

	t.Run("succeeded uses completionTime", func(t *testing.T) {
		job := &batchv1.Job{
			Status: batchv1.JobStatus{CompletionTime: &metav1.Time{Time: completed}},
		}

		assert.Equal(t, completed.Unix(), CompletionTimeJob(job).Unix())
	})

	t.Run("failed uses failed condition lastProbeTime", func(t *testing.T) {
		job := &batchv1.Job{
			Status: batchv1.JobStatus{
				Conditions: []batchv1.JobCondition{
					{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, LastProbeTime: metav1.Time{Time: probe}},
				},
			},
		}

		assert.Equal(t, probe.Unix(), CompletionTimeJob(job).Unix())
	})

	t.Run("failed uses failureTarget until failed is published", func(t *testing.T) {
		// k8s announces failure in two steps: FailureTarget (the Job is decided to be failed,
		// pods are stopped) and only then Failed with the same reason and time.
		job := &batchv1.Job{
			Status: batchv1.JobStatus{
				Conditions: []batchv1.JobCondition{
					{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded", LastProbeTime: metav1.Time{Time: probe}},
				},
			},
		}

		assert.Equal(t, probe.Unix(), CompletionTimeJob(job).Unix())
	})

	t.Run("failureTarget without probe time falls back to transition time", func(t *testing.T) {
		job := &batchv1.Job{
			Status: batchv1.JobStatus{
				Conditions: []batchv1.JobCondition{
					{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, LastTransitionTime: metav1.Time{Time: probe}},
				},
			},
		}

		assert.Equal(t, probe.Unix(), CompletionTimeJob(job).Unix())
	})

	t.Run("no data returns zero", func(t *testing.T) {
		assert.True(t, CompletionTimeJob(&batchv1.Job{}).IsZero())
	})
}

// TestJobFailureCondition checks terminal Job condition selection.
//
// Route: Job fixture -> JobFailureCondition(job) -> expected condition
func TestJobFailureCondition(t *testing.T) {
	condition := func(conditionType batchv1.JobConditionType, status corev1.ConditionStatus) batchv1.JobCondition {
		return batchv1.JobCondition{Type: conditionType, Status: status, Reason: "BackoffLimitExceeded"}
	}

	t.Run("nil job", func(t *testing.T) {
		assert.Nil(t, JobFailureCondition(nil))
	})

	t.Run("no conditions", func(t *testing.T) {
		assert.Nil(t, JobFailureCondition(&batchv1.Job{}))
	})

	t.Run("failureTarget only", func(t *testing.T) {
		job := &batchv1.Job{Status: batchv1.JobStatus{
			Conditions: []batchv1.JobCondition{condition(batchv1.JobFailureTarget, corev1.ConditionTrue)},
		}}

		require.NotNil(t, JobFailureCondition(job))
		assert.Equal(t, batchv1.JobFailureTarget, JobFailureCondition(job).Type)
	})

	t.Run("failed wins over failureTarget", func(t *testing.T) {
		job := &batchv1.Job{Status: batchv1.JobStatus{
			Conditions: []batchv1.JobCondition{
				condition(batchv1.JobFailureTarget, corev1.ConditionTrue),
				condition(batchv1.JobFailed, corev1.ConditionTrue),
			},
		}}

		require.NotNil(t, JobFailureCondition(job))
		assert.Equal(t, batchv1.JobFailed, JobFailureCondition(job).Type)
	})

	t.Run("condition with false status is ignored", func(t *testing.T) {
		job := &batchv1.Job{Status: batchv1.JobStatus{
			Conditions: []batchv1.JobCondition{condition(batchv1.JobFailed, corev1.ConditionFalse)},
		}}

		assert.Nil(t, JobFailureCondition(job))
	})
}

// TestAttemptsJob checks the attempt number from the Job state: counters of terminated pods plus those
// still in uncountedTerminatedPods (k8s publishes FailureTarget before counting them).
func TestAttemptsJob(t *testing.T) {
	t.Run("nil job", func(t *testing.T) {
		assert.Equal(t, int32(1), AttemptsJob(nil, JobFailed))
	})

	t.Run("failed: counter plus an uncounted pod", func(t *testing.T) {
		job := &batchv1.Job{Status: batchv1.JobStatus{
			Failed:                  2,
			UncountedTerminatedPods: &batchv1.UncountedTerminatedPods{Failed: []types.UID{"pod-3"}},
		}}

		assert.Equal(t, int32(3), AttemptsJob(job, JobFailed))
	})

	t.Run("failed without data is the first attempt", func(t *testing.T) {
		assert.Equal(t, int32(1), AttemptsJob(&batchv1.Job{}, JobFailed))
	})

	t.Run("succeeded: failures and the successful attempt", func(t *testing.T) {
		job := &batchv1.Job{Status: batchv1.JobStatus{Failed: 2, Succeeded: 1}}

		assert.Equal(t, int32(3), AttemptsJob(job, JobSucceeded))
	})

	t.Run("succeeded: the successful pod is not counted yet", func(t *testing.T) {
		job := &batchv1.Job{Status: batchv1.JobStatus{
			Failed:                  2,
			UncountedTerminatedPods: &batchv1.UncountedTerminatedPods{Succeeded: []types.UID{"pod-3"}},
		}}

		assert.Equal(t, int32(3), AttemptsJob(job, JobSucceeded))
	})
}
