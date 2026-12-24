package dispatcher

import (
	"testing"

	"github.com/stretchr/testify/assert"
	batchv1 "k8s.io/api/batch/v1"
	"k8s.io/utils/ptr"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// TestDetectJobSpecDrift checks detection of drift in mutable Job spec fields
// (backoffLimit / activeDeadlineSeconds / ttlSecondsAfterFinished) relative to the Action.
func TestDetectJobSpecDrift(t *testing.T) {
	action := &actionv1.Action{
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				BackoffLimit:            ptr.To(int32(6)),
				ActiveDeadlineSeconds:   1800,
				TTLSecondsAfterFinished: 3600,
			},
		},
	}

	t.Run("no drift when values match", func(t *testing.T) {
		job := &batchv1.Job{
			Spec: batchv1.JobSpec{
				BackoffLimit:            ptr.To(int32(6)),
				ActiveDeadlineSeconds:   ptr.To(int64(1800)),
				TTLSecondsAfterFinished: ptr.To(int32(3600)),
			},
		}

		assert.Empty(t, detectJobSpecDrift(job, action))
	})

	t.Run("detects drift in all mutable fields", func(t *testing.T) {
		job := &batchv1.Job{
			Spec: batchv1.JobSpec{
				BackoffLimit:            ptr.To(int32(10)),
				ActiveDeadlineSeconds:   ptr.To(int64(999)),
				TTLSecondsAfterFinished: ptr.To(int32(1)),
			},
		}

		drifts := detectJobSpecDrift(job, action)
		assert.Len(t, drifts, 3)

		fields := make(map[string]bool)
		for _, d := range drifts {
			fields[d.Field] = true
		}

		assert.True(t, fields["backoffLimit"])
		assert.True(t, fields["activeDeadlineSeconds"])
		assert.True(t, fields["ttlSecondsAfterFinished"])
	})

	t.Run("no drift when job fields are nil", func(t *testing.T) {
		job := &batchv1.Job{Spec: batchv1.JobSpec{}}

		assert.Empty(t, detectJobSpecDrift(job, action))
	})

	t.Run("no drift when action spec is nil", func(t *testing.T) {
		job := &batchv1.Job{}

		assert.Empty(t, detectJobSpecDrift(job, &actionv1.Action{}))
	})
}
