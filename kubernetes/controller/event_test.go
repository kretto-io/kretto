package controller

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/statusengine"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_k8s "github.com/kretto-io/kretto/internal/testutil/k8s"
	kube "github.com/kretto-io/kretto/kubernetes"
)

// TestIsFailedCreateEvent checks filtering of FailedCreate events for a Job.
func TestIsFailedCreateEvent(t *testing.T) {
	tests := []struct {
		name   string
		event  *corev1.Event
		expect bool
	}{
		{name: "nil event", event: nil, expect: false},
		{
			name:   "failed create for job",
			event:  &corev1.Event{Reason: "FailedCreate", InvolvedObject: corev1.ObjectReference{Kind: "Job"}},
			expect: true,
		},
		{
			name:   "wrong reason",
			event:  &corev1.Event{Reason: "SuccessfulCreate", InvolvedObject: corev1.ObjectReference{Kind: "Job"}},
			expect: false,
		},
		{
			name:   "wrong kind",
			event:  &corev1.Event{Reason: "FailedCreate", InvolvedObject: corev1.ObjectReference{Kind: "Pod"}},
			expect: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expect, isFailedCreateEvent(tt.event))
		})
	}
}

// newEventReconcilerForTest builds a reconciler over a controller-runtime fake client:
// in the test the cache and direct read are the same client. It also returns the mock publisher
// of the engine's canonical events.
func newEventReconcilerForTest(t *testing.T, objs ...client.Object) (*EventReconciler, *testutil_k8s.MockJobHandler) {
	t.Helper()

	pub := testutil_k8s.NewMockJobHandler()
	engine := statusengine.NewEngine(pub, testutil.NewTestLogger(t))

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, batchv1.AddToScheme(scheme))

	fakeClient := testutil.NewFakeClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()

	return NewEventReconciler(fakeClient, fakeClient, engine, nil, testutil.NewTestLogger(t)), pub
}

// reconcileEvent runs one reconcile for an event the same way the manager does.
func reconcileEvent(t *testing.T, r *EventReconciler, event *corev1.Event) {
	t.Helper()

	_, err := r.Reconcile(context.Background(), reconcile.Request{
		NamespacedName: types.NamespacedName{Namespace: event.Namespace, Name: event.Name},
	})
	require.NoError(t, err)
}

// newFailedCreateEvent builds a FailedCreate event for a Job in the test namespace.
func newFailedCreateEvent(name, jobName, uid string) *corev1.Event {
	return &corev1.Event{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: conf.Config.Kubernetes.Namespace,
			UID:       types.UID(uid),
		},
		Reason:         "FailedCreate",
		Message:        `Error creating: pods "x" is forbidden: error looking up service account dispatcher/temporary: serviceaccount "temporary" not found`,
		InvolvedObject: corev1.ObjectReference{Kind: "Job", Name: jobName},
	}
}

// newTestJob builds a Job of our service in the test namespace.
func newTestJob(name string, mutate ...func(*batchv1.Job)) *batchv1.Job {
	startTime := metav1.Now()

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: conf.Config.Kubernetes.Namespace,
			Labels: map[string]string{
				"owner":    "kretto",
				"job_type": "perf",
				"job_id":   "task-1",
			},
		},
		Status: batchv1.JobStatus{StartTime: &startTime},
	}

	for _, m := range mutate {
		m(job)
	}

	return job
}

// TestEventReconciler_SkipsTerminalJob checks that a stale FailedCreate event
// does not change the status of an already finished (Succeeded) Job — the restart scenario when the cache
// re-reads old Events.
//
// Route: Job(Succeeded) + FailedCreate event -> Reconcile -> no changes, the event is not marked
func TestEventReconciler_SkipsTerminalJob(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()

	defer config.Cleanup()

	job := newTestJob("cronjob-perf-manual-1", func(j *batchv1.Job) {
		j.Status.Conditions = []batchv1.JobCondition{
			{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
		}
	})
	event := newFailedCreateEvent("cronjob-perf-manual-1.1234", job.Name, "event-uid-terminal")

	r, pub := newEventReconcilerForTest(t, job, event)

	reconcileEvent(t, r, event)

	assert.Empty(t, pub.Changes, "for a finished Job the FailedCreate event must not change the status")
	assert.Equal(t, 0, r.reported.Len(), "a stale event must not be marked as processed")
}

// TestEventReconciler_SetsFailedCreateForActiveJob checks that for an active
// (not finished) Job the FailedCreate event sets JobFailedCreate and the event
// is marked processed by UID.
//
// Route: Job(active) + FailedCreate event -> Reconcile -> change JobFailedCreate, reported[UID]=true
func TestEventReconciler_SetsFailedCreateForActiveJob(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()

	defer config.Cleanup()

	job := newTestJob("cronjob-perf-manual-1")
	event := newFailedCreateEvent("cronjob-perf-manual-1.1234", job.Name, "event-uid-1")

	r, pub := newEventReconcilerForTest(t, job, event)

	reconcileEvent(t, r, event)

	require.Len(t, pub.Changes, 1)
	assert.Equal(t, kube.JobFailedCreate, (<-pub.Changes).NewStatus)
	_, reported := r.reported.Get(string(event.UID))
	assert.True(t, reported, "the event must be marked as processed")
}

// TestEventReconciler_IgnoresForeignJob checks that FailedCreate for a foreign Job
// (without the kretto owner label) does not touch statuses: the controller sees all
// Job events of the namespace, but must react only to its own.
//
// Route: Job(owner=other) + FailedCreate event -> Reconcile -> no changes
func TestEventReconciler_IgnoresForeignJob(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()

	defer config.Cleanup()

	job := newTestJob("foreign-job", func(j *batchv1.Job) {
		j.Labels["owner"] = "someone-else"
	})
	event := newFailedCreateEvent("foreign-job.1234", job.Name, "event-uid-foreign")

	r, pub := newEventReconcilerForTest(t, job, event)

	reconcileEvent(t, r, event)

	assert.Empty(t, pub.Changes, "a foreign Job must not change the status")
}

// TestEventReconciler_DedupByUID checks deduplication: the aggregated event
// is updated (count grows), the UID is stable — a repeated reconcile must not publish
// the change a second time.
//
// Route: Reconcile(event) -> change; Reconcile(event) -> no second change
func TestEventReconciler_DedupByUID(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()

	defer config.Cleanup()

	job := newTestJob("cronjob-perf-manual-3")
	event := newFailedCreateEvent("cronjob-perf-manual-3.1234", job.Name, "event-uid-dup")

	r, pub := newEventReconcilerForTest(t, job, event)

	reconcileEvent(t, r, event)
	reconcileEvent(t, r, event)

	assert.Len(t, pub.Changes, 1, "a repeated delivery of the same UID must not publish a second transition")
}

// TestEventReconciler_PropagatesReplacedFlag checks that a terminal FailedCreate
// for a Job marked by the worker as replaced (concurrencyPolicy=Replace) carries
// Replaced = true: the limiter slot for such a Job was already released synchronously in
// worker.replaceActiveJobs, and a repeated decrement on the event is not allowed.
//
// Route: Job(annotation replace-by-manual-run=true, active) + FailedCreate -> change.Replaced = true
func TestEventReconciler_PropagatesReplacedFlag(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()

	defer config.Cleanup()

	job := newTestJob("cronjob-perf-manual-2", func(j *batchv1.Job) {
		j.Annotations = map[string]string{kube.ReplaceByManualRunAnnotation: "true"}
	})
	event := newFailedCreateEvent("cronjob-perf-manual-2.1234", job.Name, "event-uid-2")

	r, pub := newEventReconcilerForTest(t, job, event)

	reconcileEvent(t, r, event)

	require.Len(t, pub.Changes, 1)

	change := <-pub.Changes
	assert.Equal(t, kube.JobFailedCreate, change.NewStatus)
	assert.True(t, change.Replaced, "a terminal status of a marked Job must not release the limiter slot again")
}
