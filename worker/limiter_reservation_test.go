package worker

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
	redisclient "github.com/kretto-io/kretto/redis"
)

func newDedupTask(id string) *contracts.JobTask {
	return &contracts.JobTask{
		ID:      id,
		Type:    "test-action",
		UserID:  "user-456",
		Payload: json.RawMessage(`{"command":"echo hello"}`),
	}
}

// TestWorker_DedupReleasesReservation — a duplicate of a task whose Job already exists does not leave
// a phantom limiter slot and notifies the delayed worker.
//
// Route: Job exists -> Enqueue -> Run -> slot freed, notifier called, queue empty
func TestWorker_DedupReleasesReservation(t *testing.T) {
	_, testRedis, fakeK8s, limiter, _, obsManager, actionProvider := setupTest(t, "list")
	q := testRedis.Client

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	freed := make(chan string, 1)

	worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), make(chan bool), WithCapacityFreedNotifier(func(action string) {
		freed <- action
	}))

	require.NoError(t, limiter.Init(ctx, actionProvider))

	task := newDedupTask("test-123")
	taskJSON, err := json.Marshal(task)
	require.NoError(t, err)

	_, err = fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(ctx, &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: task.ID, Namespace: conf.Config.Kubernetes.Namespace},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	require.NoError(t, q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON))

	go worker.Run(ctx)

	select {
	case action := <-freed:
		assert.Equal(t, task.Type, action, "the delayed worker is notified about the capacity release")
	case <-time.After(3 * time.Second):
		t.Fatal("the delayed worker was not notified about the capacity release")
	}

	assert.Equal(t, 0, limiter.GetTotalPods(), "the phantom slot is gone")

	queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")
	require.NoError(t, err)
	assert.Equal(t, int64(0), queueLen, "the message is acknowledged")
}

// TestWorker_DedupKeepsForeignReservation — a duplicate does not free a live execution's slot:
// the reservation belongs to it, not to the redelivery.
//
// Route: Acquire before start -> Job exists -> Enqueue -> Run -> slot stays busy, notifier not called
func TestWorker_DedupKeepsForeignReservation(t *testing.T) {
	_, testRedis, fakeK8s, limiter, _, obsManager, actionProvider := setupTest(t, "list")
	q := testRedis.Client

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	freed := make(chan string, 1)

	worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), make(chan bool), WithCapacityFreedNotifier(func(action string) {
		freed <- action
	}))

	require.NoError(t, limiter.Init(ctx, actionProvider))

	task := newDedupTask("test-123")

	// The slot is taken by a live execution (as if the Job had been created by a previous delivery).
	require.True(t, limiter.Acquire(task.Type, task.ID, 1))

	taskJSON, err := json.Marshal(task)
	require.NoError(t, err)

	_, err = fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(ctx, &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: task.ID, Namespace: conf.Config.Kubernetes.Namespace},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	require.NoError(t, q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON))

	go worker.Run(ctx)

	require.Eventually(t, func() bool {
		queueLen, err := q.GetQueueLength(ctx, redisclient.QueueJobs, "")

		return err == nil && queueLen == 0
	}, 3*time.Second, 20*time.Millisecond, "the message is processed")

	assert.Equal(t, 1, limiter.GetTotalPods(), "the live execution slot is kept")

	select {
	case action := <-freed:
		t.Fatalf("the notifier must not be called for a foreign reservation, got action=%s", action)
	default:
	}
}

// TestWorker_CreateConfirmsReservation — a successful Job creation moves the reservation to active
// (pending → active): a repeated Confirm returns false.
//
// Route: Enqueue -> Run -> Job in k8s -> Confirm = false (already active), slot busy
func TestWorker_CreateConfirmsReservation(t *testing.T) {
	_, testRedis, fakeK8s, limiter, _, obsManager, actionProvider := setupTest(t, "list")
	q := testRedis.Client

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	worker := NewWorker(fakeK8s, q, limiter, obsManager.GetTracingService(), testutil_observability.NewTestMetrics(t), actionProvider, testutil.NewTestLogger(t), make(chan bool))

	require.NoError(t, limiter.Init(ctx, actionProvider))

	task := newDedupTask("test-confirm-1")
	taskJSON, err := json.Marshal(task)
	require.NoError(t, err)

	// The worker clears the DLQ hint right after the Job is created and the reservation is
	// confirmed: the cleared hint is the observable boundary of the confirm. The Job itself
	// appears in k8s slightly earlier, while the reservation is still pending.
	require.NoError(t, q.SetDLQHint(ctx, contracts.DLQHint{
		ID:     task.ID,
		Action: task.Type,
		Reason: contracts.DeadLetterReasonUnknown,
		At:     time.Now().UTC(),
	}))

	require.NoError(t, q.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON))

	go worker.Run(ctx)

	require.Eventually(t, func() bool {
		_, ok := q.GetDLQHint(ctx, task.ID)

		return !ok
	}, 3*time.Second, 20*time.Millisecond, "the task is processed and the DLQ hint is cleared")

	_, err = fakeK8s.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Get(ctx, task.ID, metav1.GetOptions{})
	require.NoError(t, err, "Job created")

	assert.False(t, limiter.Confirm(task.Type, task.ID), "the reservation is already active — Confirm is not needed")
	assert.Equal(t, 1, limiter.GetTotalPods(), "a confirmed reservation holds the slot")
}
