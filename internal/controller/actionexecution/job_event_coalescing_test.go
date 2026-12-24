package actionexecution

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	kube "github.com/kretto-io/kretto/kubernetes"
)

// testJobEvent builds a Job status event for the execution name
func testJobEvent(name, jobType string, status contracts.JobStatus, failedCount int32) *contracts.JobStatusChange {
	return &contracts.JobStatusChange{
		Name:        name,
		JobType:     jobType,
		EventType:   contracts.EventTypeUpdate,
		NewStatus:   status,
		StartTime:   time.Now().Add(-time.Minute),
		FailedCount: failedCount,
	}
}

// execKey — the execution key in a batch
func execKey(name string) types.NamespacedName {
	return types.NamespacedName{Namespace: conf.Config.Kubernetes.Namespace, Name: name}
}

// countExecutionStatusPatches — a counter of ActionExecution status writes
func countExecutionStatusPatches(patches *int32) interceptor.Funcs {
	return interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if _, ok := obj.(*actionv1.ActionExecution); ok {
				atomic.AddInt32(patches, 1)
			}

			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	}
}

// collectTestBatch collects a batch the same way run() does: the first event is already received, the rest are
// in the queue
func collectTestBatch(t *testing.T, h *JobEventHandler, events []*contracts.JobStatusChange) map[types.NamespacedName]*contracts.JobStatusChange {
	t.Helper()

	require.NotEmpty(t, events)

	for _, event := range events[1:] {
		h.queue <- event
	}

	batch, taken := h.collectBatch(events[0], jobEventBatchLimit)
	require.Equal(t, len(events), taken, "the batch must take all events from the queue")

	return batch
}

// TestJobEventBatch_CoalescesBurstIntoOneWrite — a burst of events for one execution gives one
// status write: intermediate states are overridden by the next event, and each write costs
// a pair of direct API reads and a Patch. The freshest state is applied.
//
// Route: 4 intermediate + final event -> collectBatch -> batch=1, handleBatch -> 1 Patch
func TestJobEventBatch_CoalescesBurstIntoOneWrite(t *testing.T) {
	var patches int32

	r := setupTestReconcilerWithInterceptors(t, countExecutionStatusPatches(&patches),
		testActionFixture("test-action"),
		throttleTestExecution("ae-1"),
	)

	h := NewJobEventHandler(r.Client, r.APIClient, testutil.NewTestLogger(t), nil)

	final := testJobEvent("ae-1", "test-action", kube.JobSucceeded, 0)
	final.Duration = time.Minute
	final.Attempts = 4

	events := []*contracts.JobStatusChange{
		testJobEvent("ae-1", "test-action", kube.JobRunning, 0),
		testJobEvent("ae-1", "test-action", kube.JobRunning, 1),
		testJobEvent("ae-1", "test-action", kube.JobRunning, 2),
		testJobEvent("ae-1", "test-action", kube.JobRunning, 3),
		final,
	}

	batch := collectTestBatch(t, h, events)
	require.Len(t, batch, 1, "one execution — one event in the batch")
	assert.Equal(t, kube.JobSucceeded, batch[execKey("ae-1")].NewStatus, "the freshest state remains in the batch")

	h.handleBatch(batch)

	assert.Equal(t, int32(1), atomic.LoadInt32(&patches), "the burst must give one status write")

	exec := &actionv1.ActionExecution{}
	require.NoError(t, r.Client.Get(context.Background(), execKey("ae-1"), exec))
	assert.Equal(t, actionv1.ExecutionSucceeded, exec.Status.State)
	require.NotNil(t, exec.Status.Outcome, "the final outcome must be recorded")
}

// TestJobEventBatch_KeepsResultOverLaterIntermediate — the execution result is not overridden by a later
// intermediate event: otherwise Outcome would be lost and the state rolled back.
//
// Route: Succeeded -> JobRunning -> coalesceEvent -> Succeeded remains
func TestJobEventBatch_KeepsResultOverLaterIntermediate(t *testing.T) {
	var patches int32

	r := setupTestReconcilerWithInterceptors(t, countExecutionStatusPatches(&patches),
		testActionFixture("test-action"),
		throttleTestExecution("ae-1"),
	)

	h := NewJobEventHandler(r.Client, r.APIClient, testutil.NewTestLogger(t), nil)

	succeeded := testJobEvent("ae-1", "test-action", kube.JobSucceeded, 0)
	intermediate := testJobEvent("ae-1", "test-action", kube.JobRunning, 0)

	batch := collectTestBatch(t, h, []*contracts.JobStatusChange{succeeded, intermediate})
	require.Len(t, batch, 1)
	assert.Equal(t, kube.JobSucceeded, batch[execKey("ae-1")].NewStatus)

	h.handleBatch(batch)

	exec := &actionv1.ActionExecution{}
	require.NoError(t, r.Client.Get(context.Background(), execKey("ae-1"), exec))
	assert.Equal(t, actionv1.ExecutionSucceeded, exec.Status.State)
	require.NotNil(t, exec.Status.Outcome)
}

// TestJobEventBatch_KeepsFailedOverTTLDeletion — Failed is not overridden by a TTL Job deletion: the outcome
// could have been recorded by that very event, and the Unknown state does not replace it.
//
// Route: Failed (retry budget exhausted) -> DeletedTTL -> coalesceEvent -> Failed remains
func TestJobEventBatch_KeepsFailedOverTTLDeletion(t *testing.T) {
	var patches int32

	r := setupTestReconcilerWithInterceptors(t, countExecutionStatusPatches(&patches),
		testActionFixture("test-action"),
		throttleTestExecution("ae-1"),
		testJobWithBackoff("ae-1", ptr.To[int32](0), 1),
	)

	h := NewJobEventHandler(r.Client, r.APIClient, testutil.NewTestLogger(t), nil)

	failed := testJobEvent("ae-1", "test-action", kube.JobFailed, 0)
	deleted := testJobEvent("ae-1", "test-action", kube.JobDeletedTTL, 0)

	batch := collectTestBatch(t, h, []*contracts.JobStatusChange{failed, deleted})
	require.Len(t, batch, 1)
	assert.Equal(t, kube.JobFailed, batch[execKey("ae-1")].NewStatus)

	h.handleBatch(batch)

	exec := &actionv1.ActionExecution{}
	require.NoError(t, r.Client.Get(context.Background(), execKey("ae-1"), exec))
	assert.Equal(t, actionv1.ExecutionFailed, exec.Status.State)
	require.NotNil(t, exec.Status.Outcome, "the Failed outcome must be recorded")
}

// TestJobEventBatch_DoesNotCoalesceDifferentExecutions — coalescing happens only within one
// execution: events of different Jobs in one batch give separate status writes.
//
// Route: 2 events ae-1 + 2 events ae-2 -> batch=2, handleBatch -> 2 Patch
func TestJobEventBatch_DoesNotCoalesceDifferentExecutions(t *testing.T) {
	var patches int32

	r := setupTestReconcilerWithInterceptors(t, countExecutionStatusPatches(&patches),
		testActionFixture("test-action"),
		throttleTestExecution("ae-1"),
		throttleTestExecution("ae-2"),
	)

	h := NewJobEventHandler(r.Client, r.APIClient, testutil.NewTestLogger(t), nil)

	events := []*contracts.JobStatusChange{
		testJobEvent("ae-1", "test-action", kube.JobRunning, 0),
		testJobEvent("ae-2", "test-action", kube.JobRunning, 0),
		testJobEvent("ae-1", "test-action", kube.JobSucceeded, 0),
		testJobEvent("ae-2", "test-action", kube.JobSucceeded, 0),
	}

	batch := collectTestBatch(t, h, events)
	require.Len(t, batch, 2, "different executions are not coalesced")

	h.handleBatch(batch)

	assert.Equal(t, int32(2), atomic.LoadInt32(&patches), "one write per execution")
}
