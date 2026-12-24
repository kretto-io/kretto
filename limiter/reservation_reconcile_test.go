package limiter

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
)

// TestLimiter_AcquirePending_Fresh — fresh only for a pending reservation created by this call.
//
// Route: AcquirePending -> (true,true) -> AcquirePending -> (true,false) -> the counter does not grow
func TestLimiter_AcquirePending_Fresh(t *testing.T) {
	limiter, _, _, actionProvider := setupLimiterTest(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	require.NoError(t, limiter.Init(ctx, actionProvider))

	acquired, fresh := limiter.AcquirePending("test-action", "job-1", 2)
	require.True(t, acquired)
	require.True(t, fresh, "the first AcquirePending creates a reservation")
	assert.Equal(t, 2, limiter.GetTotalPods())

	acquired, fresh = limiter.AcquirePending("test-action", "job-1", 2)
	require.True(t, acquired)
	assert.False(t, fresh, "the repeat is not fresh: the slot belongs to a live execution")
	assert.Equal(t, 2, limiter.GetTotalPods(), "the repeat does not take a second slot")
}

// TestLimiter_Reconcile_KeepsPendingReservation — a pending reservation (create in flight) survives
// reconciliation: it is an exact state, not an age.
//
// Route: AcquirePending -> ReconcileWithFreed -> pods unchanged, freed empty
func TestLimiter_Reconcile_KeepsPendingReservation(t *testing.T) {
	limiter, _, _, actionProvider := setupLimiterTest(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	require.NoError(t, limiter.Init(ctx, actionProvider))

	acquired, _ := limiter.AcquirePending("test-action", "inflight", 2)
	require.True(t, acquired)

	freed, err := limiter.ReconcileWithFreed(ctx)
	require.NoError(t, err)

	assert.Empty(t, freed, "pending does not free capacity")
	assert.Equal(t, 2, limiter.GetTotalPods(), "the in-flight reservation is kept")
}

// TestLimiter_Confirm_ActivatesReservation — after Confirm the reservation is active: without a Job in the list it
// is removed by reconciliation immediately.
//
// Route: AcquirePending -> Confirm -> ReconcileWithFreed -> freed, pods=0
func TestLimiter_Confirm_ActivatesReservation(t *testing.T) {
	limiter, _, _, actionProvider := setupLimiterTest(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	require.NoError(t, limiter.Init(ctx, actionProvider))

	acquired, _ := limiter.AcquirePending("test-action", "job-1", 2)
	require.True(t, acquired)
	require.True(t, limiter.Confirm("test-action", "job-1"))

	freed, err := limiter.ReconcileWithFreed(ctx)
	require.NoError(t, err)

	assert.True(t, freed["test-action"], "active without a Job is a phantom, capacity is freed")
	assert.Equal(t, 0, limiter.GetTotalPods())
	assert.False(t, limiter.Confirm("test-action", "job-1"), "there is nothing left to confirm")
}

// TestLimiter_Reconcile_FreesCapacityWhenJobGone — a Job gone from the list frees the slot,
// even if its completion event was lost.
//
// Route: Init with a running Job (pods=2) -> the Job disappeared from the list -> freed, pods=0
func TestLimiter_Reconcile_FreesCapacityWhenJobGone(t *testing.T) {
	limiter, _, _, actionProvider := setupLimiterTest(t)

	provider, ok := actionProvider.(*testutil.TestActionProvider)
	require.True(t, ok)

	provider.JobsPage = contracts.JobPage{Items: []contracts.JobResponse{
		{Name: "job-1", Action: "test-action", StateKube: contracts.JobRunning, Parallelism: 2},
	}}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	require.NoError(t, limiter.Init(ctx, actionProvider))
	require.Equal(t, 2, limiter.GetTotalPods())

	provider.JobsPage = contracts.JobPage{}

	freed, err := limiter.ReconcileWithFreed(ctx)
	require.NoError(t, err)

	assert.True(t, freed["test-action"], "capacity is freed — the delayed worker must be woken up")
	assert.Equal(t, 0, limiter.GetTotalPods())
	assert.Equal(t, 0, limiter.GetActionExecutions("test-action"))
}
