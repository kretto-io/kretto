package controller

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/util/workqueue"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	statusengine "github.com/kretto-io/kretto/internal/statusengine"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_k8s "github.com/kretto-io/kretto/internal/testutil/k8s"
	kube "github.com/kretto-io/kretto/kubernetes"
)

// recordingPublisher records the canonical events published by the engine.
type recordingPublisher struct {
	changes []*contracts.JobStatusChange
}

func (p *recordingPublisher) PublishJobEvent(change *contracts.JobStatusChange) {
	p.changes = append(p.changes, change)
}

// newWatchdogTestController — a minimal job controller, sufficient for checkJobStart.
func newWatchdogTestController(t *testing.T) (*controllerJob, *fake.Clientset, *recordingPublisher) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	conf.Config.Kubernetes.JobStartTimeout = 5 * time.Minute
	conf.Config.Kubernetes.JobStartProblemTimeout = time.Minute

	k8sEnv := testutil_k8s.NewTestK8s(t)
	t.Cleanup(k8sEnv.Cleanup)

	queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[string]())
	t.Cleanup(queue.ShutDown)

	publisher := &recordingPublisher{}

	return &controllerJob{
		clientset: k8sEnv.Client,
		queue:     queue,
		engine:    statusengine.NewEngine(publisher, testutil.NewTestLogger(t)),
		logger:    testutil.NewTestLogger(t),
	}, k8sEnv.Client, publisher
}

// watchdogJob — a Job waiting for pods to start for the given time.
func watchdogJob(waiting time.Duration) *batchv1.Job {
	startedAt := metav1.NewTime(time.Now().Add(-waiting))

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "job-1",
			Namespace: conf.Config.Kubernetes.Namespace,
			Labels:    map[string]string{"job_type": "video", "job_id": "job-1"},
		},
		Spec: batchv1.JobSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"job-name": "job-1"}},
		},
		Status: batchv1.JobStatus{StartTime: &startedAt, Active: 1},
	}
}

// createWatchdogJob creates a Job (and its pod, if given) in the fake cluster.
func createWatchdogJob(t *testing.T, clientset *fake.Clientset, job *batchv1.Job, pod *corev1.Pod) *batchv1.Job {
	t.Helper()

	created, err := clientset.BatchV1().Jobs(job.Namespace).Create(context.Background(), job, metav1.CreateOptions{})
	require.NoError(t, err)

	if pod == nil {
		return created
	}

	podCopy := pod.DeepCopy()
	podCopy.Name = "job-1-pod"
	podCopy.Namespace = created.Namespace
	podCopy.Labels = map[string]string{"job-name": "job-1", "owner": "kretto", "job_type": "video"}
	podCopy.OwnerReferences = []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: created.Name, UID: created.UID}}

	_, err = clientset.CoreV1().Pods(created.Namespace).Create(context.Background(), podCopy, metav1.CreateOptions{})
	require.NoError(t, err)

	return created
}

// seedWatchdogEngine moves the engine to the Created state (as after a Job add event)
// and clears the event log: the tests check only what the watchdog produced.
func seedWatchdogEngine(t *testing.T, c *controllerJob, publisher *recordingPublisher, job *batchv1.Job) {
	t.Helper()

	change := c.engine.Observe(statusengine.Observation{
		Key:       job.Namespace + "/" + job.Name,
		Source:    statusengine.SourceJob,
		EventType: "add",
		Name:      job.Name,
		Job:       job,
	})
	require.NotNil(t, change, "the add event must restore the Job status")

	publisher.changes = nil
}

// watchdogUnschedulablePod — a pod that cannot start: not enough resources.
func watchdogUnschedulablePod() corev1.Pod {
	return corev1.Pod{
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			Conditions: []corev1.PodCondition{{
				Type:    corev1.PodScheduled,
				Status:  corev1.ConditionFalse,
				Reason:  corev1.PodReasonUnschedulable,
				Message: "0/3 nodes are available: 3 Insufficient cpu.",
			}},
		},
	}
}

// watchdogRunningPod — a pod that has started running.
func watchdogRunningPod() corev1.Pod {
	return corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning}}
}

// jobIsDeleted — the Job is no longer in the fake cluster.
func jobIsDeleted(t *testing.T, clientset *fake.Clientset, job *batchv1.Job) bool {
	t.Helper()

	_, err := clientset.BatchV1().Jobs(job.Namespace).Get(context.Background(), job.Name, metav1.GetOptions{})

	return k8s_errors.IsNotFound(err)
}

// TestCheckJobStart_TerminatesNotStartedJob checks the full path: a terminal status with a reason
// → a canonical event to the Hub → Job deletion.
func TestCheckJobStart_TerminatesNotStartedJob(t *testing.T) {
	controller, clientset, publisher := newWatchdogTestController(t)

	pod := watchdogUnschedulablePod()
	job := createWatchdogJob(t, clientset, watchdogJob(2*time.Minute), &pod)
	key := job.Namespace + "/" + job.Name
	seedWatchdogEngine(t, controller, publisher, job)

	require.NoError(t, controller.checkJobStart(context.Background(), key, job))

	state, known := controller.engine.Get(key)
	require.True(t, known)
	assert.Equal(t, contracts.JobFailedInfra, state, "the Job must get a terminal infra status")

	require.Len(t, publisher.changes, 1)
	change := publisher.changes[0]
	assert.Equal(t, contracts.JobFailedInfra, change.NewStatus)
	assert.Equal(t, corev1.PodReasonUnschedulable, change.NewReason, "the waiting reason must go to subscribers")
	assert.Equal(t, "video", change.JobType)
	assert.Equal(t, "job-1", change.TaskID)
	assert.Positive(t, change.Duration, "the waiting duration must be computed")
	assert.False(t, change.FinishedAt.IsZero(), "an infra failure has no k8s condition: the verdict time is the completion time")

	assert.True(t, jobIsDeleted(t, clientset, job), "the Job must be deleted")
}

// TestCheckJobStart_RunningPodIsNotTerminated checks that a running pod stops the watchdog.
func TestCheckJobStart_RunningPodIsNotTerminated(t *testing.T) {
	controller, clientset, publisher := newWatchdogTestController(t)

	pod := watchdogRunningPod()
	job := createWatchdogJob(t, clientset, watchdogJob(30*time.Minute), &pod)
	key := job.Namespace + "/" + job.Name
	seedWatchdogEngine(t, controller, publisher, job)

	require.NoError(t, controller.checkJobStart(context.Background(), key, job))

	state, _ := controller.engine.Get(key)
	assert.Equal(t, contracts.JobCreated, state, "the status must not change")
	assert.Empty(t, publisher.changes, "there must be no events")
	assert.False(t, jobIsDeleted(t, clientset, job), "the Job must not be deleted")
}

// TestCheckJobStart_WaitsForTimeout checks that the Job is not touched before the timeout expires.
func TestCheckJobStart_WaitsForTimeout(t *testing.T) {
	controller, clientset, publisher := newWatchdogTestController(t)

	pod := watchdogUnschedulablePod()
	job := createWatchdogJob(t, clientset, watchdogJob(30*time.Second), &pod) // fast-fail = 1m
	key := job.Namespace + "/" + job.Name
	seedWatchdogEngine(t, controller, publisher, job)

	require.NoError(t, controller.checkJobStart(context.Background(), key, job))

	assert.Empty(t, publisher.changes)
	assert.False(t, jobIsDeleted(t, clientset, job))
}

// TestCheckJobStart_NoPods checks the case "no pod created at all": reason NoPodCreated.
func TestCheckJobStart_NoPods(t *testing.T) {
	controller, clientset, publisher := newWatchdogTestController(t)

	job := createWatchdogJob(t, clientset, watchdogJob(6*time.Minute), nil)
	key := job.Namespace + "/" + job.Name
	seedWatchdogEngine(t, controller, publisher, job)

	require.NoError(t, controller.checkJobStart(context.Background(), key, job))

	require.Len(t, publisher.changes, 1)
	assert.Equal(t, contracts.JobFailedInfra, publisher.changes[0].NewStatus)
	assert.Equal(t, kube.JobStartNoPodReason, publisher.changes[0].NewReason)
	assert.True(t, jobIsDeleted(t, clientset, job))
}

// TestCheckJobStart_SkipsTerminalKrettoStatus checks that the watchdog does not touch a Job
// with a terminal kretto status. The exception is FailedCreate: it is finalized by finalizeFailedCreate.
func TestCheckJobStart_SkipsTerminalKrettoStatus(t *testing.T) {
	controller, clientset, publisher := newWatchdogTestController(t)

	job := createWatchdogJob(t, clientset, watchdogJob(6*time.Minute), nil)
	key := job.Namespace + "/" + job.Name
	seedWatchdogEngine(t, controller, publisher, job)

	change := controller.engine.Observe(statusengine.Observation{
		Key:            key,
		Source:         statusengine.SourceWatchdog,
		EventType:      "update",
		Name:           job.Name,
		TaskID:         "job-1",
		JobType:        "video",
		StartTime:      kube.JobStartTime(job),
		ProposedStatus: contracts.JobFailedDeadline,
		ProposedReason: "DeadlineExceeded",
		Job:            job,
	})
	require.NotNil(t, change, "the terminal status must be recorded in the engine")
	publisher.changes = nil

	require.NoError(t, controller.checkJobStart(context.Background(), key, job))

	state, _ := controller.engine.Get(key)
	assert.Equal(t, contracts.JobFailedDeadline, state, "the status must not change")
	assert.Empty(t, publisher.changes, "a finished Job is not transitioned again")
	assert.False(t, jobIsDeleted(t, clientset, job), "k8s removes the object by the deadline")
}

// seedFailedCreate moves the engine to FailedCreate with the same event that comes from k8s
// and clears the log: after that the test checks only the finalizeFailedCreate decision.
func seedFailedCreate(t *testing.T, c *controllerJob, publisher *recordingPublisher, job *batchv1.Job) {
	t.Helper()

	change := c.engine.Observe(statusengine.Observation{
		Key:    job.Namespace + "/" + job.Name,
		Source: statusengine.SourceEvent,
		Event: &corev1.Event{
			Reason:         "FailedCreate",
			Message:        `Error creating: pods "job-1-" is forbidden: error looking up service account test-namespace/missing: serviceaccounts "missing" not found`,
			InvolvedObject: corev1.ObjectReference{Kind: "Job", Name: job.Name, Namespace: job.Namespace},
		},
	})
	require.NotNil(t, change, "FailedCreate must be recorded in the engine")
	require.Equal(t, contracts.JobFailedCreate, change.NewStatus)
	require.Equal(t, "ServiceAccountNotFound", change.NewReason)

	publisher.changes = nil
}

// TestCheckJobStart_FinalizesFailedCreate checks that after the waiting window FailedCreate
// turns into an infra outcome for the IS and the Job is deleted without waiting for activeDeadlineSeconds.
func TestCheckJobStart_FinalizesFailedCreate(t *testing.T) {
	controller, clientset, publisher := newWatchdogTestController(t)

	// The Job is older than the window (JobStartProblemTimeout = 1m) — the configuration was never fixed
	job := createWatchdogJob(t, clientset, watchdogJob(2*time.Minute), nil)
	key := job.Namespace + "/" + job.Name
	seedWatchdogEngine(t, controller, publisher, job)
	seedFailedCreate(t, controller, publisher, job)

	require.NoError(t, controller.checkJobStart(context.Background(), key, job))

	state, _ := controller.engine.Get(key)
	assert.Equal(t, contracts.JobFailedInfra, state, "FailedCreate must reach the IS as an infra outcome")

	require.Len(t, publisher.changes, 1)
	change := publisher.changes[0]
	assert.Equal(t, contracts.JobFailedCreate, change.OldStatus)
	assert.Equal(t, contracts.JobFailedInfra, change.NewStatus)
	assert.Equal(t, "ServiceAccountNotFound", change.NewReason, "the reason category must be preserved")
	assert.False(t, change.FinishedAt.IsZero())

	assert.True(t, jobIsDeleted(t, clientset, job), "delete the Job so as not to wait for activeDeadlineSeconds")
}

// TestCheckJobStart_FailedCreateWaitsGrace checks that before the window expires FailedCreate is not
// finalized: if the configuration is fixed, k8s creates the pod and the Job recovers.
func TestCheckJobStart_FailedCreateWaitsGrace(t *testing.T) {
	controller, clientset, publisher := newWatchdogTestController(t)
	conf.Config.Kubernetes.JobStartProblemTimeout = 200 * time.Millisecond

	job := createWatchdogJob(t, clientset, watchdogJob(0), nil)
	key := job.Namespace + "/" + job.Name
	seedWatchdogEngine(t, controller, publisher, job)
	seedFailedCreate(t, controller, publisher, job)

	require.NoError(t, controller.checkJobStart(context.Background(), key, job))

	state, _ := controller.engine.Get(key)
	assert.Equal(t, contracts.JobFailedCreate, state, "the window has not expired yet — the status is not changed")
	assert.Empty(t, publisher.changes)
	assert.False(t, jobIsDeleted(t, clientset, job), "the Job must wait for the end of the window")

	// Window expiry is a re-enqueue, not a busy-loop
	require.Eventually(t, func() bool { return controller.queue.Len() == 1 }, 2*time.Second, 10*time.Millisecond)

	item, shutdown := controller.queue.Get()
	require.False(t, shutdown)
	assert.Equal(t, key, item)
	controller.queue.Done(item)
}

// TestCheckJobStart_SkipsSuspendedJob checks that the watchdog does not touch a suspended Job
// (k8s does not count activeDeadlineSeconds for it either).
func TestCheckJobStart_SkipsSuspendedJob(t *testing.T) {
	controller, clientset, publisher := newWatchdogTestController(t)

	suspend := true
	job := watchdogJob(10 * time.Minute)
	job.Spec.Suspend = &suspend
	created := createWatchdogJob(t, clientset, job, nil)
	key := created.Namespace + "/" + created.Name
	seedWatchdogEngine(t, controller, publisher, created)

	require.NoError(t, controller.checkJobStart(context.Background(), key, created))

	assert.Empty(t, publisher.changes)
	assert.False(t, jobIsDeleted(t, clientset, created))
}

// TestCheckJobStart_SkipsFinishedJob checks that a Job with Complete/Failed from k8s is not touched.
func TestCheckJobStart_SkipsFinishedJob(t *testing.T) {
	controller, clientset, publisher := newWatchdogTestController(t)

	job := watchdogJob(10 * time.Minute)
	job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
	created := createWatchdogJob(t, clientset, job, nil)
	key := created.Namespace + "/" + created.Name
	seedWatchdogEngine(t, controller, publisher, created)

	require.NoError(t, controller.checkJobStart(context.Background(), key, created))

	assert.Empty(t, publisher.changes)
	assert.False(t, jobIsDeleted(t, clientset, created))
}

// TestCheckJobStart_Disabled checks the off switch: JobStartTimeout=0.
func TestCheckJobStart_Disabled(t *testing.T) {
	controller, clientset, publisher := newWatchdogTestController(t)
	conf.Config.Kubernetes.JobStartTimeout = 0

	pod := watchdogUnschedulablePod()
	job := createWatchdogJob(t, clientset, watchdogJob(10*time.Minute), &pod)
	key := job.Namespace + "/" + job.Name
	seedWatchdogEngine(t, controller, publisher, job)

	require.NoError(t, controller.checkJobStart(context.Background(), key, job))

	assert.Empty(t, publisher.changes)
	assert.False(t, jobIsDeleted(t, clientset, job))
}

// TestCheckJobStart_UnknownEngineState checks that the Job is not touched until a status appears in the engine.
func TestCheckJobStart_UnknownEngineState(t *testing.T) {
	controller, clientset, publisher := newWatchdogTestController(t)

	pod := watchdogUnschedulablePod()
	job := createWatchdogJob(t, clientset, watchdogJob(10*time.Minute), &pod)

	require.NoError(t, controller.checkJobStart(context.Background(), job.Namespace+"/"+job.Name, job))

	assert.Empty(t, publisher.changes)
	assert.False(t, jobIsDeleted(t, clientset, job))
}

// TestCheckJobStart_WatchedJobPods checks pod selection: the selector is taken from the Job itself.
func TestCheckJobStart_WatchedJobPods(t *testing.T) {
	controller, clientset, _ := newWatchdogTestController(t)

	pod := watchdogUnschedulablePod()
	job := createWatchdogJob(t, clientset, watchdogJob(time.Minute), &pod)

	otherPod := watchdogRunningPod()
	otherPod.Name = "other-pod"
	otherPod.Namespace = job.Namespace
	otherPod.Labels = map[string]string{"job-name": "other", "owner": "kretto"}

	_, err := clientset.CoreV1().Pods(job.Namespace).Create(context.Background(), &otherPod, metav1.CreateOptions{})
	require.NoError(t, err)

	pods, err := controller.watchedJobPods(context.Background(), job)
	require.NoError(t, err)
	require.Len(t, pods, 1)
	assert.Equal(t, "job-1-pod", pods[0].Name)
}

// TestAnnotateStartWatchDog checks that the reason, details, and verdict phase stay on the Job itself.
func TestAnnotateStartWatchDog(t *testing.T) {
	controller, clientset, _ := newWatchdogTestController(t)

	job := createWatchdogJob(t, clientset, watchdogJob(time.Minute), nil)
	verdict := kube.JobStartState{Reason: corev1.PodReasonUnschedulable, Message: "0/3 nodes are available"}

	require.NoError(t, controller.annotateStartWatchdog(context.Background(), job, verdict, kube.JobStartStateVerdict))

	updated, err := clientset.BatchV1().Jobs(job.Namespace).Get(context.Background(), job.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, corev1.PodReasonUnschedulable, updated.Annotations[kube.JobStartWatchdogReasonAnnotation])
	assert.Equal(t, "0/3 nodes are available", updated.Annotations[kube.JobStartWatchdogMessageAnnotation])
	assert.Equal(t, kube.JobStartStateVerdict, updated.Annotations[kube.JobStartWatchdogStateAnnotation])

	require.NoError(t, controller.annotateStartWatchdog(context.Background(), job, verdict, kube.JobStartStatePublished))

	updated, err = clientset.BatchV1().Jobs(job.Namespace).Get(context.Background(), job.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, kube.JobStartStatePublished, updated.Annotations[kube.JobStartWatchdogStateAnnotation])
}

// TestCheckJobStart_MarkedPublishedDeletesWithoutPublish checks a restart after the verdict:
// the event is already sent to the Hub, so we do not publish again and do not wait for the timeout — we delete the Job right away.
func TestCheckJobStart_MarkedPublishedDeletesWithoutPublish(t *testing.T) {
	controller, clientset, publisher := newWatchdogTestController(t)

	job := watchdogJob(2 * time.Minute)
	job.Annotations = map[string]string{
		kube.JobStartWatchdogStateAnnotation:   kube.JobStartStatePublished,
		kube.JobStartWatchdogReasonAnnotation:  corev1.PodReasonUnschedulable,
		kube.JobStartWatchdogMessageAnnotation: "0/3 nodes are available",
	}

	pod := watchdogUnschedulablePod()
	created := createWatchdogJob(t, clientset, job, &pod)
	key := created.Namespace + "/" + created.Name
	seedWatchdogEngine(t, controller, publisher, created)

	require.NoError(t, controller.checkJobStart(context.Background(), key, created))

	assert.Empty(t, publisher.changes, "the verdict is already published — no second increment needed")
	assert.True(t, jobIsDeleted(t, clientset, created), "the Job is deleted immediately, without waiting again")

	state, _ := controller.engine.Get(key)
	assert.Equal(t, contracts.JobCreated, state, "the engine status is not rewritten")
}

// TestCheckJobStart_MarkedVerdictRepublishes checks a restart between the verdict and publication:
// the event may not have reached subscribers, so the verdict is republished (at-least-once) and the Job is deleted.
func TestCheckJobStart_MarkedVerdictRepublishes(t *testing.T) {
	controller, clientset, publisher := newWatchdogTestController(t)

	job := watchdogJob(2 * time.Minute)
	job.Annotations = map[string]string{
		kube.JobStartWatchdogStateAnnotation:  kube.JobStartStateVerdict,
		kube.JobStartWatchdogReasonAnnotation: corev1.PodReasonUnschedulable,
	}

	pod := watchdogUnschedulablePod()
	created := createWatchdogJob(t, clientset, job, &pod)
	key := created.Namespace + "/" + created.Name
	seedWatchdogEngine(t, controller, publisher, created)

	require.NoError(t, controller.checkJobStart(context.Background(), key, created))

	require.Len(t, publisher.changes, 1, "the verdict is republished so that the AE is not left without a result")
	change := publisher.changes[0]
	assert.Equal(t, contracts.JobFailedInfra, change.NewStatus)
	assert.Equal(t, corev1.PodReasonUnschedulable, change.NewReason, "the reason is taken from the annotation")
	assert.True(t, jobIsDeleted(t, clientset, created))
}
