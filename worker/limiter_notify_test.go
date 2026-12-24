package worker

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	actiondiff "github.com/kretto-io/kretto/internal/actiondiff"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	redisclient "github.com/kretto-io/kretto/redis"
)

// TestManager_ReconcileLimiter_NotifiesOneShot — a reconcile that freed capacity sends a one-shot signal
// to the delayed worker: batch-shot moves the whole queue regardless of capacity, so it is not
// suitable for freeing a slot.
//
// Route: Job parallelism 2 -> Init (pods=2) -> Job parallelism 1 -> reconcile -> one-shot
func TestManager_ReconcileLimiter_NotifiesOneShot(t *testing.T) {
	manager, _, _, lim, _, _, actionProvider := setupTest(t, "list")

	provider, ok := actionProvider.(*testutil.TestActionProvider)
	require.True(t, ok)

	ctx := context.Background()

	provider.JobsPage = contracts.JobPage{Items: []contracts.JobResponse{
		{Name: "job-1", Action: "test-action", StateKube: contracts.JobRunning, Parallelism: 2},
	}}

	require.NoError(t, lim.Init(ctx, actionProvider))
	require.Equal(t, 2, lim.GetTotalPods())

	provider.JobsPage = contracts.JobPage{Items: []contracts.JobResponse{
		{Name: "job-1", Action: "test-action", StateKube: contracts.JobRunning, Parallelism: 1},
	}}

	manager.reconcileLimiter(ctx, false)

	select {
	case action := <-manager.delayOneShotSignalCh:
		assert.Equal(t, "test-action", action)
	case batch := <-manager.delayBatchShotSignalCh:
		t.Fatalf("capacity release must not go through batch-shot: %s", batch)
	case <-time.After(time.Second):
		t.Fatal("one-shot signal to the delayed worker was not sent")
	}

	assert.Equal(t, 1, lim.GetTotalPods())
}

// TestManager_HandleJobEvent_NotifiesDelayedWhenSlotAlreadyFree — a terminal event wakes the
// delayed worker even if the reconcile has already released the reservation (Release returned false): the capacity is free.
//
// Route: empty limiter -> terminal event -> one-shot signal
func TestManager_HandleJobEvent_NotifiesDelayedWhenSlotAlreadyFree(t *testing.T) {
	manager, _, _, lim, _, _, actionProvider := setupTest(t, "list")

	require.NoError(t, lim.Init(context.Background(), actionProvider))
	require.Equal(t, 0, lim.GetTotalPods())

	manager.HandleJobEvent(&contracts.JobStatusChange{
		Name:      "job-1",
		JobType:   "test-action",
		NewStatus: contracts.JobSucceeded,
		OldStatus: contracts.JobRunning,
	})

	select {
	case action := <-manager.delayOneShotSignalCh:
		assert.Equal(t, "test-action", action)
	case <-time.After(time.Second):
		t.Fatal("one-shot signal to the delayed worker was not sent")
	}
}

// TestManager_NewQueueWorker_NotifiesOneShot — the main queue worker wires the capacity-release
// notification as one-shot specifically: batch-shot moves the whole delayed queue regardless of the limit.
//
// Route: setupTest -> newQueueWorker -> capacityFreed("test-action") -> one-shot signal
func TestManager_NewQueueWorker_NotifiesOneShot(t *testing.T) {
	manager, _, _, lim, _, _, actionProvider := setupTest(t, "list")

	require.NoError(t, lim.Init(context.Background(), actionProvider))

	worker := manager.newQueueWorker(testutil.NewTestLogger(t))
	require.NotNil(t, worker)
	require.NotNil(t, worker.capacityFreed, "the capacity-release notification is wired")

	worker.capacityFreed("test-action")

	select {
	case action := <-manager.delayOneShotSignalCh:
		assert.Equal(t, "test-action", action)
	case batch := <-manager.delayBatchShotSignalCh:
		t.Fatalf("capacity release must not go through batch-shot: %s", batch)
	case <-time.After(time.Second):
		t.Fatal("one-shot signal to the delayed worker was not sent")
	}
}

// TestManager_HandleActionEvent_LimitIncreaseNotifiesDelayed — raising the limit drains delayed:
// the limiter announces the capacity transition, the manager sends as many one-shot signals as slots were added.
//
// Route: limit 5 -> 8 -> HandleActionEvent -> 3 one-shot, no batch-shot
func TestManager_HandleActionEvent_LimitIncreaseNotifiesDelayed(t *testing.T) {
	manager, _, _, lim, _, _, actionProvider := setupTest(t, "list")

	require.NoError(t, lim.Init(context.Background(), actionProvider))

	oldAction := renderableAction()
	oldAction.Spec.Params.Limit = 5
	newAction := renderableAction()
	newAction.Spec.Params.Limit = 8

	manager.HandleActionEvent(actiondiff.CompareActions(oldAction, newAction))

	for i := 0; i < 3; i++ {
		select {
		case action := <-manager.delayOneShotSignalCh:
			assert.Equal(t, "test-action", action)
		case <-time.After(time.Second):
			t.Fatalf("one-shot signal %d was not sent", i+1)
		}
	}

	select {
	case batch := <-manager.delayBatchShotSignalCh:
		t.Fatalf("raising the limit must not go through batch-shot: %s", batch)
	default:
	}
}

// TestManager_HandleActionEvent_LimitDecreaseDoesNotNotify — lowering the limit does not grow capacity:
// no signals to the delayed worker.
//
// Route: limit 8 -> 2 -> HandleActionEvent -> no signals
func TestManager_HandleActionEvent_LimitDecreaseDoesNotNotify(t *testing.T) {
	manager, _, _, lim, _, _, actionProvider := setupTest(t, "list")

	require.NoError(t, lim.Init(context.Background(), actionProvider))

	oldAction := renderableAction()
	oldAction.Spec.Params.Limit = 8
	newAction := renderableAction()
	newAction.Spec.Params.Limit = 2

	manager.HandleActionEvent(actiondiff.CompareActions(oldAction, newAction))

	assert.Empty(t, manager.delayOneShotSignalCh, "lowering the limit does not wake the delayed worker")
	assert.Empty(t, manager.delayBatchShotSignalCh, "lowering the limit does not send batch-shot")
}

// TestManager_HandleActionEvent_LimitRemovedNotifiesBatch — the limit is removed (0): wake the whole delayed queue.
//
// Route: limit 5 -> 0 -> HandleActionEvent -> batch-shot
func TestManager_HandleActionEvent_LimitRemovedNotifiesBatch(t *testing.T) {
	manager, _, _, lim, _, _, actionProvider := setupTest(t, "list")

	require.NoError(t, lim.Init(context.Background(), actionProvider))

	oldAction := renderableAction()
	oldAction.Spec.Params.Limit = 5
	newAction := renderableAction()
	newAction.Spec.Params.Limit = 0

	manager.HandleActionEvent(actiondiff.CompareActions(oldAction, newAction))

	select {
	case action := <-manager.delayBatchShotSignalCh:
		assert.Equal(t, "test-action", action)
	case <-time.After(time.Second):
		t.Fatal("removing the limit must wake the delayed worker with batch-shot")
	}
}

// TestManager_ReconcileLimiter_ReemitsFreeCapacity — the reconcile re-emits the signal if there is free capacity
// and the delayed queue is not empty: a safety net for lost/unsent signals.
//
// Route: limit 5, 0 busy, 1 task in delayed -> reconcile(reemit) -> one-shot
func TestManager_ReconcileLimiter_ReemitsFreeCapacity(t *testing.T) {
	manager, testRedis, _, lim, _, _, actionProvider := setupTest(t, "list")
	q := testRedis.Client
	ctx := context.Background()

	require.NoError(t, lim.Init(ctx, actionProvider))

	taskJSON, err := json.Marshal(&contracts.JobTask{ID: "delayed-1", Type: "test-action", UserID: "user-1"})
	require.NoError(t, err)
	require.NoError(t, q.Enqueue(ctx, redisclient.DelayJobs, "test-action", taskJSON))

	manager.reconcileLimiter(ctx, true)

	select {
	case action := <-manager.delayOneShotSignalCh:
		assert.Equal(t, "test-action", action)
	case <-time.After(time.Second):
		t.Fatal("the reconcile did not re-emit the signal with free capacity and a non-empty delayed queue")
	}
}

// TestManager_ReconcileLimiter_NoReemitWithoutDelayed — an empty delayed queue produces no signals.
//
// Route: limit 5, 0 busy, delayed empty -> reconcile(reemit) -> no signals
func TestManager_ReconcileLimiter_NoReemitWithoutDelayed(t *testing.T) {
	manager, _, _, lim, _, _, actionProvider := setupTest(t, "list")

	ctx := context.Background()
	require.NoError(t, lim.Init(ctx, actionProvider))

	manager.reconcileLimiter(ctx, true)

	assert.Empty(t, manager.delayOneShotSignalCh, "an empty delayed queue does not re-emit signals")
	assert.Empty(t, manager.delayBatchShotSignalCh)
}

// TestManager_FreeSlots — the free capacity of an Action in executions.
//
// Route: limit 5 -> free 5 -> 3 busy -> free 2 -> 5 busy -> free 0
func TestManager_FreeSlots(t *testing.T) {
	manager, _, _, lim, _, _, actionProvider := setupTest(t, "list")

	require.NoError(t, lim.Init(context.Background(), actionProvider))

	assert.Equal(t, 5, manager.freeSlots("test-action"))
	require.True(t, lim.Acquire("test-action", "job-1", 3))
	assert.Equal(t, 2, manager.freeSlots("test-action"))
	require.True(t, lim.Acquire("test-action", "job-2", 2))
	assert.Equal(t, 0, manager.freeSlots("test-action"))
}
