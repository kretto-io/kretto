package contracts

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// TestExecutionDuration checks execution duration calculation:
// for finished ones — from the result passport (Outcome), for active ones — "now − start"
// (the last attempt start, falling back to the first).
//
// Route: ActionExecution fixture -> ExecutionDuration(exec) -> expected duration
func TestExecutionDuration(t *testing.T) {
	start := time.Now().Add(-10 * time.Minute)

	newExec := func(mutate func(*actionv1.ActionExecution)) actionv1.ActionExecution {
		exec := actionv1.ActionExecution{
			Spec: actionv1.ActionExecutionSpec{
				ParentRef: corev1.LocalObjectReference{Name: "test-action"},
				StartTime: &metav1.Time{Time: start},
			},
		}

		if mutate != nil {
			mutate(&exec)
		}

		return exec
	}

	t.Run("outcome duration wins", func(t *testing.T) {
		exec := newExec(func(e *actionv1.ActionExecution) {
			e.Status.Outcome = &actionv1.ExecutionOutcome{Duration: &actionv1.Duration{Duration: 5 * time.Minute}}
		})

		duration := ExecutionDuration(exec)
		require.NotNil(t, duration)
		assert.Equal(t, 5*time.Minute, duration.Duration)
	})

	t.Run("outcome without duration derives from finishedAt", func(t *testing.T) {
		exec := newExec(func(e *actionv1.ActionExecution) {
			e.Status.Outcome = &actionv1.ExecutionOutcome{
				FinishedAt: &metav1.Time{Time: start.Add(3 * time.Minute)},
			}
		})

		duration := ExecutionDuration(exec)
		require.NotNil(t, duration)
		assert.Equal(t, 3*time.Minute, duration.Duration)
	})

	t.Run("outcome without data returns nil", func(t *testing.T) {
		exec := newExec(func(e *actionv1.ActionExecution) {
			e.Status.Outcome = &actionv1.ExecutionOutcome{}
		})

		assert.Nil(t, ExecutionDuration(exec))
	})

	t.Run("running execution uses lastStartTime", func(t *testing.T) {
		exec := newExec(func(e *actionv1.ActionExecution) {
			e.Status.LastStartTime = &metav1.Time{Time: time.Now().Add(-2 * time.Minute)}
		})

		duration := ExecutionDuration(exec)
		require.NotNil(t, duration)
		assert.InDelta(t, (2 * time.Minute).Seconds(), duration.Duration.Seconds(), 5.0)
	})

	t.Run("running execution falls back to spec startTime", func(t *testing.T) {
		exec := newExec(nil)

		duration := ExecutionDuration(exec)
		require.NotNil(t, duration)
		assert.InDelta(t, (10 * time.Minute).Seconds(), duration.Duration.Seconds(), 5.0)
	})

	t.Run("no start time returns nil", func(t *testing.T) {
		exec := newExec(func(e *actionv1.ActionExecution) {
			e.Spec.StartTime = nil
		})

		assert.Nil(t, ExecutionDuration(exec))
	})
}
