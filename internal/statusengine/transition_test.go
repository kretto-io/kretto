package statusengine

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kretto-io/kretto/internal/contracts"
)

// allStatuses — all known custom Job statuses (for invariant tests).
var allStatuses = []contracts.JobStatus{
	contracts.JobCreated,
	contracts.JobPending,
	contracts.JobPendingError,
	contracts.JobRunning,
	contracts.JobRunningInit,
	contracts.JobSuspended,
	contracts.JobSucceeded,
	contracts.JobFailed,
	contracts.JobFailedDeadline,
	contracts.JobFailedInit,
	contracts.JobFailedCreate,
	contracts.JobDeleted,
	contracts.JobDeletedTTL,
	contracts.JobCompleting,
	contracts.JobRetrying,
}

// sourceNames — human-readable source names for subtest names.
var sourceNames = map[Source]string{
	SourceJob:   "job",
	SourcePod:   "pod",
	SourceEvent: "event",
}

// TestTransition_Noop checks that an unchanged status (old == proposed)
// does not produce a transition for any source.
func TestTransition_Noop(t *testing.T) {
	for _, source := range []Source{SourceJob, SourcePod, SourceEvent} {
		for _, status := range allStatuses {
			out := Transition(Inputs{Source: source, Old: status, Proposed: status})

			assert.Equal(t, status, out.Status, "source=%v status=%v", source, status)
			assert.False(t, out.Changed, "source=%v status=%v", source, status)
			assert.Equal(t, reasonNoop, out.Reason, "source=%v status=%v", source, status)
		}
	}
}

// TestTransition_AbsorbingExternal checks that absorbing terminal
// statuses are not moved by external sources (pod/event).
func TestTransition_AbsorbingExternal(t *testing.T) {
	absorbing := []contracts.JobStatus{
		contracts.JobFailedDeadline,
		contracts.JobFailedInfra,
		contracts.JobSucceeded,
		contracts.JobDeleted,
		contracts.JobDeletedTTL,
	}

	for _, source := range []Source{SourcePod, SourceEvent} {
		for _, old := range absorbing {
			out := Transition(Inputs{Source: source, Old: old, Proposed: contracts.JobRunning})

			assert.Equal(t, old, out.Status, "source=%v old=%v", source, old)
			assert.False(t, out.Changed, "source=%v old=%v", source, old)
			assert.Equal(t, reasonAbsorbing, out.Reason, "source=%v old=%v", source, old)
		}
	}
}

// TestTransition_JobSourceAllowsTerminalExits checks that the Job controller
// (unlike pod/event) can lead a finished Job to Deleted/DeletedTTL.
func TestTransition_JobSourceAllowsTerminalExits(t *testing.T) {
	tests := []struct {
		name     string
		old      contracts.JobStatus
		proposed contracts.JobStatus
	}{
		{name: "succeeded-to-deleted", old: contracts.JobSucceeded, proposed: contracts.JobDeleted},
		{name: "succeeded-to-deleted-ttl", old: contracts.JobSucceeded, proposed: contracts.JobDeletedTTL},
		{name: "failed-deadline-to-deleted", old: contracts.JobFailedDeadline, proposed: contracts.JobDeleted},
		{name: "failed-infra-to-deleted", old: contracts.JobFailedInfra, proposed: contracts.JobDeleted},
		{name: "deleted-ttl-to-deleted", old: contracts.JobDeletedTTL, proposed: contracts.JobDeleted},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := Transition(Inputs{Source: SourceJob, Old: tt.old, Proposed: tt.proposed})

			assert.Equal(t, tt.proposed, out.Status)
			assert.True(t, out.Changed)
			assert.Equal(t, reasonAccepted, out.Reason)
		})
	}
}

// TestTransition_JobSourceAbsorbsLateObservations checks a late Job update event
// does not move a terminal status. The watchdog annotation patch produces an update where
// GetJobStatus proposes Running (startTime is set, no pods) — before this it produced a WARN
// "Rejected job status transition".
func TestTransition_JobSourceAbsorbsLateObservations(t *testing.T) {
	for _, old := range []contracts.JobStatus{
		contracts.JobFailedInfra,
		contracts.JobFailedDeadline,
		contracts.JobSucceeded,
		contracts.JobDeleted,
		contracts.JobDeletedTTL,
	} {
		for _, proposed := range []contracts.JobStatus{
			contracts.JobRunning,
			contracts.JobCreated,
			contracts.JobFailedCreate,
		} {
			out := Transition(Inputs{Source: SourceJob, Old: old, Proposed: proposed})

			assert.Equal(t, old, out.Status, "old=%v proposed=%v", old, proposed)
			assert.False(t, out.Changed, "old=%v proposed=%v", old, proposed)
			assert.Equal(t, reasonAbsorbing, out.Reason, "old=%v proposed=%v", old, proposed)
		}
	}
}

// TestTransition_Retry checks retry detection: Failed/FailedInit → Running
// with Failed > 0 and Active > 0 turns into Retrying (only for the Job controller).
//
// Route: Failed → Running → Retrying.
func TestTransition_Retry(t *testing.T) {
	tests := []struct {
		name        string
		source      Source
		old         contracts.JobStatus
		failed      int32
		active      int32
		want        contracts.JobStatus
		wantChanged bool
		wantReason  string
	}{
		{
			name:        "failed-with-active-retry",
			source:      SourceJob,
			old:         contracts.JobFailed,
			failed:      1,
			active:      1,
			want:        contracts.JobRetrying,
			wantChanged: true,
			wantReason:  reasonRetry,
		},
		{
			name:        "failedinit-with-active-retry",
			source:      SourceJob,
			old:         contracts.JobFailedInit,
			failed:      1,
			active:      1,
			want:        contracts.JobRetrying,
			wantChanged: true,
			wantReason:  reasonRetry,
		},
		{
			name:        "failed-no-active-stays-running",
			source:      SourceJob,
			old:         contracts.JobFailed,
			failed:      1,
			active:      0,
			want:        contracts.JobRunning,
			wantChanged: true,
			wantReason:  reasonAccepted,
		},
		{
			name:        "failed-no-failed-stays-running",
			source:      SourceJob,
			old:         contracts.JobFailed,
			failed:      0,
			active:      1,
			want:        contracts.JobRunning,
			wantChanged: true,
			wantReason:  reasonAccepted,
		},
		{
			name:        "pod-does-not-retry",
			source:      SourcePod,
			old:         contracts.JobFailed,
			failed:      1,
			active:      1,
			want:        contracts.JobRunning,
			wantChanged: true,
			wantReason:  reasonAccepted,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := Transition(Inputs{
				Source:   tt.source,
				Old:      tt.old,
				Proposed: contracts.JobRunning,
				Failed:   tt.failed,
				Active:   tt.active,
			})

			assert.Equal(t, tt.want, out.Status)
			assert.Equal(t, tt.wantChanged, out.Changed)
			assert.Equal(t, tt.wantReason, out.Reason)
		})
	}
}

// TestTransition_FailedCreateGuard checks that FailedCreate (Job controller)
// does not degrade into a non-terminal status but can move to a terminal one.
func TestTransition_FailedCreateGuard(t *testing.T) {
	nonTerminal := []contracts.JobStatus{
		contracts.JobCreated,
		contracts.JobPending,
		contracts.JobPendingError,
		contracts.JobRunning,
		contracts.JobRunningInit,
		contracts.JobSuspended,
		contracts.JobCompleting,
		contracts.JobRetrying,
	}

	for _, proposed := range nonTerminal {
		out := Transition(Inputs{Source: SourceJob, Old: contracts.JobFailedCreate, Proposed: proposed})

		assert.Equal(t, contracts.JobFailedCreate, out.Status, "proposed=%v", proposed)
		assert.False(t, out.Changed, "proposed=%v", proposed)
		assert.Equal(t, reasonFailedCreateGuard, out.Reason, "proposed=%v", proposed)
	}

	// The observed outcome (Failed — the JobFailed condition) is accepted by rule 6 "fact, not transition"
	out := Transition(Inputs{Source: SourceJob, Old: contracts.JobFailedCreate, Proposed: contracts.JobFailed})
	assert.Equal(t, contracts.JobFailed, out.Status)
	assert.True(t, out.Changed)
	assert.Equal(t, reasonObservedOutcome, out.Reason)

	// A derived terminal status (FailedInfra) is not an observed outcome: it goes via the table
	out = Transition(Inputs{Source: SourceJob, Old: contracts.JobFailedCreate, Proposed: contracts.JobFailedInfra})
	assert.Equal(t, contracts.JobFailedInfra, out.Status)
	assert.True(t, out.Changed)
	assert.Equal(t, reasonAccepted, out.Reason)

	// FailedInit is terminal but absent from the table for FailedCreate → not-allowed.
	out = Transition(Inputs{Source: SourceJob, Old: contracts.JobFailedCreate, Proposed: contracts.JobFailedInit})
	assert.Equal(t, contracts.JobFailedCreate, out.Status)
	assert.False(t, out.Changed)
	assert.Equal(t, reasonNotAllowed, out.Reason)
}

// TestTransition_FailedCreateRecoveryExternal checks the asymmetry:
// an external source (pod) can recover FailedCreate → Running,
// unlike the Job controller (FailedCreate guard).
func TestTransition_FailedCreateRecoveryExternal(t *testing.T) {
	for _, source := range []Source{SourcePod, SourceEvent} {
		out := Transition(Inputs{Source: source, Old: contracts.JobFailedCreate, Proposed: contracts.JobRunning})

		assert.Equal(t, contracts.JobRunning, out.Status, "source=%v", source)
		assert.True(t, out.Changed, "source=%v", source)
		assert.Equal(t, reasonAccepted, out.Reason, "source=%v", source)
	}
}

// TestTransition_RunningDowngrade checks that Running does not downgrade
// to Pending/PendingError (retry race) neither by an external source nor by the Job controller.
func TestTransition_RunningDowngrade(t *testing.T) {
	for _, source := range []Source{SourcePod, SourceEvent} {
		for _, proposed := range []contracts.JobStatus{contracts.JobPending, contracts.JobPendingError} {
			out := Transition(Inputs{Source: source, Old: contracts.JobRunning, Proposed: proposed})

			assert.Equal(t, contracts.JobRunning, out.Status, "source=%v proposed=%v", source, proposed)
			assert.False(t, out.Changed, "source=%v proposed=%v", source, proposed)
			assert.Equal(t, reasonRunningDowngrade, out.Reason, "source=%v proposed=%v", source, proposed)
		}
	}

	// The Job controller does not downgrade either, but via the table (there is no Running→Pending there).
	out := Transition(Inputs{Source: SourceJob, Old: contracts.JobRunning, Proposed: contracts.JobPending})
	assert.Equal(t, contracts.JobRunning, out.Status)
	assert.False(t, out.Changed)
	assert.Equal(t, reasonNotAllowed, out.Reason)
}

// TestTransition_AcceptsValidTransitions checks typical valid transitions
// not intercepted by special guards, for all sources.
func TestTransition_AcceptsValidTransitions(t *testing.T) {
	tests := []struct {
		name     string
		old      contracts.JobStatus
		proposed contracts.JobStatus
	}{
		{name: "created-to-pending", old: contracts.JobCreated, proposed: contracts.JobPending},
		{name: "pending-to-running", old: contracts.JobPending, proposed: contracts.JobRunning},
		{name: "running-to-succeeded", old: contracts.JobRunning, proposed: contracts.JobSucceeded},
		{name: "running-to-failed", old: contracts.JobRunning, proposed: contracts.JobFailed},
		{name: "running-to-suspended", old: contracts.JobRunning, proposed: contracts.JobSuspended},
		{name: "completing-to-failed", old: contracts.JobCompleting, proposed: contracts.JobFailed},
		{name: "suspended-to-running", old: contracts.JobSuspended, proposed: contracts.JobRunning},
		{name: "retrying-to-failed", old: contracts.JobRetrying, proposed: contracts.JobFailed},
		{name: "created-to-failed-infra", old: contracts.JobCreated, proposed: contracts.JobFailedInfra},
		{name: "pending-to-failed-infra", old: contracts.JobPending, proposed: contracts.JobFailedInfra},
		{name: "pending-error-to-failed-infra", old: contracts.JobPendingError, proposed: contracts.JobFailedInfra},
		{name: "failed-create-to-failed-infra", old: contracts.JobFailedCreate, proposed: contracts.JobFailedInfra},
	}

	for _, tt := range tests {
		for _, source := range []Source{SourceJob, SourcePod, SourceEvent} {
			t.Run(tt.name+"/"+sourceNames[source], func(t *testing.T) {
				out := Transition(Inputs{Source: source, Old: tt.old, Proposed: tt.proposed})

				// An observed outcome from the Job controller is applied by the "fact, not transition" rule
				wantReason := reasonAccepted
				if source == SourceJob && contracts.IsObservedOutcome(tt.proposed) {
					wantReason = reasonObservedOutcome
				}

				assert.Equal(t, tt.proposed, out.Status)
				assert.True(t, out.Changed)
				assert.Equal(t, wantReason, out.Reason)
			})
		}
	}
}

// TestTransition_RejectsInvalidTransitions checks rejection of transitions
// absent from the table (for the Job controller).
func TestTransition_RejectsInvalidTransitions(t *testing.T) {
	tests := []struct {
		name     string
		old      contracts.JobStatus
		proposed contracts.JobStatus
	}{
		{name: "running-to-created", old: contracts.JobRunning, proposed: contracts.JobCreated},
		{name: "running-to-failed-create", old: contracts.JobRunning, proposed: contracts.JobFailedCreate},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := Transition(Inputs{Source: SourceJob, Old: tt.old, Proposed: tt.proposed})

			assert.Equal(t, tt.old, out.Status)
			assert.False(t, out.Changed)
			assert.Equal(t, reasonNotAllowed, out.Reason)
		})
	}
}

// TestTransition_Invariant checks the basic engine invariants on the full
// enumeration of all status pairs and all sources:
//  1. Changed == (Status != Old);
//  2. the final status is always Old, Proposed or Retrying (the only status
//     "synthesized" by the engine).
func TestTransition_Invariant(t *testing.T) {
	for _, source := range []Source{SourceJob, SourcePod, SourceEvent} {
		for _, old := range allStatuses {
			for _, proposed := range allStatuses {
				out := Transition(Inputs{Source: source, Old: old, Proposed: proposed})

				assert.Equal(t, out.Status != old, out.Changed,
					"source=%v old=%v proposed=%v", source, old, proposed)

				assert.True(t,
					out.Status == old || out.Status == proposed || out.Status == contracts.JobRetrying,
					"source=%v old=%v proposed=%v status=%v", source, old, proposed, out.Status)
			}
		}
	}
}

// TestIsAbsorbing checks the set of absorbing statuses.
func TestIsAbsorbing(t *testing.T) {
	for _, s := range []contracts.JobStatus{
		contracts.JobFailedDeadline,
		contracts.JobFailedInfra,
		contracts.JobSucceeded,
		contracts.JobDeleted,
		contracts.JobDeletedTTL,
	} {
		assert.True(t, isAbsorbing(s), "status=%v", s)
	}

	for _, s := range []contracts.JobStatus{
		contracts.JobCreated,
		contracts.JobPending,
		contracts.JobRunning,
		contracts.JobFailed,
		contracts.JobFailedInit,
		contracts.JobFailedCreate,
		contracts.JobRetrying,
	} {
		assert.False(t, isAbsorbing(s), "status=%v", s)
	}
}

// TestTransition_WatchdogProposesFailedInfra checks the watchdog verdict: FailedInfra is accepted
// from phases that never started, and after the verdict the status no longer moves.
func TestTransition_WatchdogProposesFailedInfra(t *testing.T) {
	for _, old := range []contracts.JobStatus{
		contracts.JobCreated,
		contracts.JobPending,
		contracts.JobPendingError,
		contracts.JobFailedCreate,
	} {
		out := Transition(Inputs{Source: SourceWatchdog, Old: old, Proposed: contracts.JobFailedInfra})

		assert.Equal(t, contracts.JobFailedInfra, out.Status, "old=%v", old)
		assert.True(t, out.Changed, "old=%v", old)
		assert.Equal(t, reasonAccepted, out.Reason, "old=%v", old)
	}

	// A repeated verdict for an already recorded infra outcome is a no-op
	out := Transition(Inputs{Source: SourceWatchdog, Old: contracts.JobFailedInfra, Proposed: contracts.JobFailedInfra})
	assert.Equal(t, contracts.JobFailedInfra, out.Status)
	assert.False(t, out.Changed)
	assert.Equal(t, reasonNoop, out.Reason)

	// External sources cannot "revive" the infra outcome
	out = Transition(Inputs{Source: SourcePod, Old: contracts.JobFailedInfra, Proposed: contracts.JobRunning})
	assert.Equal(t, contracts.JobFailedInfra, out.Status)
	assert.False(t, out.Changed)
	assert.Equal(t, reasonAbsorbing, out.Reason)
}
