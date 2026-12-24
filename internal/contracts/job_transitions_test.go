package contracts

import (
	"testing"

	"github.com/stretchr/testify/assert"
	v1 "k8s.io/api/batch/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
)

// TestAllowedJobTransitions_TerminalOutcomesReachable — from any non-terminal
// Job status a terminal outcome (Succeeded and Failed) must be reachable. A short
// task may go Pending → Complete without hitting Running, and the table must not
// reject that. The test also guards future intermediate statuses: added a new one — add
// its transitions to the terminal ones (the "observed outcome" rule in statusengine will back it up,
// but the table is the contract for all sources and for documentation).
func TestAllowedJobTransitions_TerminalOutcomesReachable(t *testing.T) {
	// Terminal/absorbing statuses: no need to move from them to Succeeded/Failed
	final := map[JobStatus]bool{
		JobSucceeded:      true,
		JobFailedDeadline: true,
		JobFailedInfra:    true,
		JobDeleted:        true,
		JobDeletedTTL:     true,
	}

	for old := range AllowedJobTransitions {
		if old == "" || final[old] {
			continue
		}

		// A transition "into itself" is not a transition — step 1 (noop) suppresses it
		if old != JobSucceeded {
			assert.True(t, IsTransitionAllowed(old, JobSucceeded), "Succeeded must be reachable from %s", old)
		}

		if old != JobFailed {
			assert.True(t, IsTransitionAllowed(old, JobFailed), "Failed must be reachable from %s", old)
		}
	}
}

// TestIsObservedOutcome pins the boundary of the "fact, not transition" rule: only statuses
// from the Job conditions (JobComplete/JobFailed) count as observed outcomes. Derived engine
// states (Completing, Retrying, FailedInit, FailedCreate, FailedInfra) do not,
// otherwise the rule would bypass the table where it must work.
func TestIsObservedOutcome(t *testing.T) {
	observed := []JobStatus{JobSucceeded, JobFailed, JobFailedDeadline}
	for _, s := range observed {
		assert.True(t, IsObservedOutcome(s), "%s must count as an observed outcome", s)
	}

	derived := []JobStatus{
		"", JobCreated, JobPending, JobPendingError, JobRunning, JobRunningInit,
		JobSuspended, JobCompleting, JobRetrying, JobFailedInit, JobFailedCreate,
		JobFailedInfra, JobDeleted, JobDeletedTTL,
	}
	for _, s := range derived {
		assert.False(t, IsObservedOutcome(s), "%s is not an observed outcome", s)
	}
}

// TestIsFinalJobResult — the boundary of "terminal status" vs "final result".
// `Failed` is terminal by the dictionary, but becomes a result only when the retry budget is exhausted:
// before the fix an attempt failure was counted as completion in metrics, the limiter and Job management.
func TestIsFinalJobResult(t *testing.T) {
	tests := []struct {
		name         string
		state        JobStatus
		failedCount  int32
		backoffLimit int32
		want         bool
	}{
		{name: "succeeded — a result", state: JobSucceeded, want: true},
		{name: "failed: budget exhausted", state: JobFailed, failedCount: 3, backoffLimit: 2, want: true},
		{name: "failed: exactly at the boundary — not a result yet (k8s will make another attempt)", state: JobFailed, failedCount: 2, backoffLimit: 2, want: false},
		{name: "failed: budget 1 exhausted by the second failure", state: JobFailed, failedCount: 2, backoffLimit: 1, want: true},
		{name: "failed: retries disabled", state: JobFailed, failedCount: 1, backoffLimit: 0, want: true},
		{name: "failed: a failed attempt (budget not exhausted)", state: JobFailed, failedCount: 1, backoffLimit: 2, want: false},
		{name: "failedinit — intermediate", state: JobFailedInit, failedCount: 1, backoffLimit: 2, want: false},
		{name: "failedcreate — intermediate", state: JobFailedCreate, want: false},
		{name: "faileddeadline — a result", state: JobFailedDeadline, want: true},
		{name: "failedinfra — a result", state: JobFailedInfra, want: true},
		{name: "deleted — the execution is gone", state: JobDeleted, want: true},
		{name: "deletedttl — the execution is gone", state: JobDeletedTTL, want: true},
		{name: "retrying — a phase", state: JobRetrying, want: false},
		{name: "running — a phase", state: JobRunning, want: false},
		{name: "empty status — a phase", state: "", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, IsFinalJobResult(tt.state, tt.failedCount, tt.backoffLimit))
		})
	}
}

// TestJobFailedCount — the attempts counter includes pods k8s has not counted yet: otherwise
// a final Failed at the budget boundary would look non-final (the completion condition is published
// before the counter).
func TestJobFailedCount(t *testing.T) {
	assert.Zero(t, JobFailedCount(nil))
	assert.Zero(t, JobFailedCount(&v1.Job{}))

	job := &v1.Job{
		Status: v1.JobStatus{
			Failed:                  1,
			UncountedTerminatedPods: &v1.UncountedTerminatedPods{Failed: []types.UID{"pod-a", "pod-b"}},
		},
	}

	assert.Equal(t, int32(3), JobFailedCount(job))

	job.Spec.BackoffLimit = ptr.To(int32(2))
	assert.Equal(t, int32(2), BackoffLimitOf(job))
	assert.Zero(t, BackoffLimitOf(&v1.Job{}))
}
