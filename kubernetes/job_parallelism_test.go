package k8s

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/contracts"
)

// parallelismActionSpec builds an Action with the given number of pods
func parallelismActionSpec(parallelism, completions *int32) actionv1.ActionSpec {
	return actionv1.ActionSpec{
		Params: &actionv1.ParamsConfig{},
		Spec: &actionv1.SpecConfig{
			Container:               &actionv1.Container{Name: "main", Image: "example/main:latest"},
			TTLSecondsAfterFinished: 3600,
			BackoffLimit:            ptr.To(int32(6)),
			ActiveDeadlineSeconds:   1800,
			Parallelism:             parallelism,
			Completions:             completions,
		},
	}
}

// TestPrepareJob_Parallelism — the number of pods reaches the Job, and completions is derived
// from parallelism if not set explicitly (otherwise k8s would run exactly one pod)
func TestPrepareJob_Parallelism(t *testing.T) {
	tests := []struct {
		name            string
		parallelism     *int32
		completions     *int32
		wantParallelism int32
		wantCompletions int32
	}{
		{name: "not set — previous behavior", wantParallelism: 1, wantCompletions: 1},
		{name: "parallelism 3", parallelism: ptr.To(int32(3)), wantParallelism: 3, wantCompletions: 3},
		{
			name:            "work queue: 3 at a time, 10 successes",
			parallelism:     ptr.To(int32(3)),
			completions:     ptr.To(int32(10)),
			wantParallelism: 3,
			wantCompletions: 10,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			task := &contracts.JobTask{ID: "task-1", Type: "report"}

			job, err := PrepareJob(context.Background(), task, "", "report-task-1", parallelismActionSpec(tt.parallelism, tt.completions), nil)
			require.NoError(t, err)
			require.NotNil(t, job)

			require.NotNil(t, job.Spec.Parallelism)
			assert.Equal(t, tt.wantParallelism, *job.Spec.Parallelism)

			require.NotNil(t, job.Spec.Completions)
			assert.Equal(t, tt.wantCompletions, *job.Spec.Completions)
		})
	}
}

// TestPrepareCronJob_Parallelism — a cron Action must also raise N pods:
// otherwise parallelism is silently lost on the schedule (the Job is created from the CronJob template)
func TestPrepareCronJob_Parallelism(t *testing.T) {
	spec := parallelismActionSpec(ptr.To(int32(4)), nil)
	spec.Cron = &actionv1.CronConfig{
		Schedule:          "*/5 * * * *",
		ConcurrencyPolicy: actionv1.ConcurrencyPolicyAllow,
	}

	cronJob, err := PrepareCronJob(context.Background(), "report", spec, metav1.OwnerReference{})
	require.NoError(t, err)
	require.NotNil(t, cronJob)

	jobSpec := cronJob.Spec.JobTemplate.Spec

	require.NotNil(t, jobSpec.Parallelism)
	assert.Equal(t, int32(4), *jobSpec.Parallelism)

	require.NotNil(t, jobSpec.Completions)
	assert.Equal(t, int32(4), *jobSpec.Completions, "completions is derived from parallelism")
}
