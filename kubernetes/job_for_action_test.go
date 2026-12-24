package k8s

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/contracts"
)

// plainJobActionSpec — a valid non-cron Action: container, TTL, budget.
func plainJobActionSpec() actionv1.ActionSpec {
	return actionv1.ActionSpec{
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
}

// TestPrepareJobForAction_Branches — manifest assembly is the same for admission and the worker: a regular Action
// is taken from spec, a cron Action from the CronJob template `cronjob-<type>`, and a missing template must
// return NotFound (callers classify it separately) rather than "invalid manifest".
func TestPrepareJobForAction_Branches(t *testing.T) {
	ctx := context.Background()
	task := &contracts.JobTask{ID: "task-1", Type: "report"}

	t.Run("a regular Action is built from spec", func(t *testing.T) {
		client := k8sfake.NewSimpleClientset()

		job, err := PrepareJobForAction(ctx, client, "ns", task, "", plainJobActionSpec(), nil, nil)
		require.NoError(t, err)
		require.NotNil(t, job)
		assert.Equal(t, "task-1", job.Name)
	})

	t.Run("a cron Action takes the CronJob template cronjob-<type>", func(t *testing.T) {
		base, err := PrepareJob(ctx, task, "", task.ID, plainJobActionSpec(), nil)
		require.NoError(t, err)

		cronJob := &batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Name: "cronjob-report", Namespace: "ns"},
			Spec:       batchv1.CronJobSpec{JobTemplate: batchv1.JobTemplateSpec{Spec: base.Spec}},
		}

		client := k8sfake.NewSimpleClientset(cronJob)

		spec := plainJobActionSpec()
		spec.Cron = &actionv1.CronConfig{Schedule: "*/5 * * * *"}

		job, err := PrepareJobForAction(ctx, client, "ns", task, "", spec, nil, nil)
		require.NoError(t, err)
		require.NotNil(t, job)
		assert.Equal(t, "task-1", job.Name)
	})

	t.Run("no CronJob template — NotFound, not an invalid manifest", func(t *testing.T) {
		client := k8sfake.NewSimpleClientset()

		spec := plainJobActionSpec()
		spec.Cron = &actionv1.CronConfig{Schedule: "*/5 * * * *"}

		_, err := PrepareJobForAction(ctx, client, "ns", task, "", spec, nil, nil)
		require.Error(t, err)
		assert.True(t, IsNotFound(err), "callers distinguish a missing template from a manifest defect")
		assert.NotErrorIs(t, err, contracts.ErrJobManifestInvalid)
	})
}
