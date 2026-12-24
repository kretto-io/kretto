package statusengine

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/kretto-io/kretto/internal/contracts"
)

// TestTransition_ObservedOutcomeFromIntermediate — a short Job may go
// Pending → Complete without hitting Running (the pod lives less than a second, there was no
// intermediate phase in the cluster). The observed outcome must apply from any non-terminal
// status — via the "fact, not transition" rule (reason=observed-outcome), not via the table.
func TestTransition_ObservedOutcomeFromIntermediate(t *testing.T) {
	intermediates := []contracts.JobStatus{
		contracts.JobCreated,
		contracts.JobPending,
		contracts.JobPendingError,
		contracts.JobRunningInit,
		contracts.JobRetrying,
		contracts.JobFailed,
		contracts.JobFailedInit,
		contracts.JobFailedCreate,
		contracts.JobSuspended,
	}

	outcomes := []contracts.JobStatus{
		contracts.JobSucceeded,
		contracts.JobFailed,
		contracts.JobFailedDeadline,
	}

	for _, old := range intermediates {
		for _, proposed := range outcomes {
			if old == proposed {
				continue
			}

			t.Run(string(old)+"-to-"+string(proposed), func(t *testing.T) {
				out := Transition(Inputs{Source: SourceJob, Old: old, Proposed: proposed})

				assert.Equal(t, proposed, out.Status, "old=%v", old)
				assert.True(t, out.Changed, "the observed outcome %v → %v must apply", old, proposed)
				assert.Equal(t, reasonObservedOutcome, out.Reason)
			})
		}
	}
}

// TestTransition_CompletingGoesThroughTable checks the rule boundary: Completing is
// a derived engine status, not an observed outcome, so it goes through the regular table
// filter. Thus we do not extend the rule to everything that "looks like a final".
func TestTransition_CompletingGoesThroughTable(t *testing.T) {
	for _, old := range []contracts.JobStatus{
		contracts.JobCreated,
		contracts.JobPending,
		contracts.JobPendingError,
		contracts.JobRunningInit,
		contracts.JobRetrying,
	} {
		out := Transition(Inputs{Source: SourceJob, Old: old, Proposed: contracts.JobCompleting})

		assert.Equal(t, contracts.JobCompleting, out.Status, "old=%v", old)
		assert.True(t, out.Changed, "old=%v", old)
		assert.Equal(t, reasonAccepted, out.Reason, "Completing must go through the table, old=%v", old)
	}
}

// TestTransition_ObservedOutcomeDoesNotReviveAbsorbing checks that the rule
// does not "revive" absorbing statuses: a late observation does not move
// FailedInfra/Deleted/FailedDeadline to another outcome.
func TestTransition_ObservedOutcomeDoesNotReviveAbsorbing(t *testing.T) {
	tests := []struct {
		name     string
		old      contracts.JobStatus
		proposed contracts.JobStatus
		reason   string
	}{
		{name: "failed-infra-to-succeeded", old: contracts.JobFailedInfra, proposed: contracts.JobSucceeded, reason: reasonAbsorbing},
		{name: "failed-deadline-to-succeeded", old: contracts.JobFailedDeadline, proposed: contracts.JobSucceeded, reason: reasonAbsorbing},
		{name: "deleted-to-succeeded", old: contracts.JobDeleted, proposed: contracts.JobSucceeded, reason: reasonAbsorbing},
		{name: "succeeded-to-succeeded", old: contracts.JobSucceeded, proposed: contracts.JobSucceeded, reason: reasonNoop},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := Transition(Inputs{Source: SourceJob, Old: tt.old, Proposed: tt.proposed})

			assert.Equal(t, tt.old, out.Status)
			assert.False(t, out.Changed)
			assert.Equal(t, tt.reason, out.Reason)
		})
	}
}

// TestEngine_FastJobCompletesWithoutRunning — regression on the symptom: the Job finished
// between observations, and Pending stayed in the cache. We expect Succeeded and a cleared reason
// (ContainerCreating must not survive the transition).
func TestEngine_FastJobCompletesWithoutRunning(t *testing.T) {
	e := NewEngine(&mockPublisher{}, nil)

	key := "dispatcher/fast"

	// 1. The Job appeared: the pod is not ready yet → Created (Active>0, Ready=0)
	require.NotNil(t, e.Observe(jobObs(key, "add", testJob("fast", func(j *batchv1.Job) {
		j.Status.StartTime = &metav1.Time{Time: time.Now()}
		j.Status.Active = 1
		j.Status.Ready = ptr.To(int32(0))
	}))))

	status, ok := e.Get(key)
	require.True(t, ok)
	require.Equal(t, contracts.JobCreated, status)

	// 2. The pod has not started yet → cache Pending (in production the pod source does this)
	require.NotNil(t, e.Observe(podObs(key, podWaiting("ContainerCreating"))))

	status, ok = e.Get(key)
	require.True(t, ok)
	require.Equal(t, contracts.JobPending, status)

	// 3. Observation of an already finished Job: Complete without an intermediate Running
	change := e.Observe(jobObs(key, "update", testJob("fast", func(j *batchv1.Job) {
		j.Status.StartTime = &metav1.Time{Time: time.Now()}
		j.Status.Succeeded = 1
		j.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
	})))

	require.NotNil(t, change, "the Pending → Succeeded transition must not be rejected")
	assert.Equal(t, contracts.JobSucceeded, change.NewStatus)

	status, ok = e.Get(key)
	require.True(t, ok)
	assert.Equal(t, contracts.JobSucceeded, status)

	reason, _ := e.Reason(key)
	assert.Empty(t, reason, "the previous state reason must not survive the transition")
}
