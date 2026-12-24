package statusengine

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"

	"github.com/kretto-io/kretto/internal/contracts"
)

// multipodTestJob — a Job with the given number of pods in the "pods created but not ready" state
// (Active=1, Ready=0 → status Created), so pod observations can move it further
func multipodTestJob(name string, parallelism, completions int32) *batchv1.Job {
	return testJob(name, func(j *batchv1.Job) {
		j.Spec.Parallelism = ptr.To(parallelism)
		j.Spec.Completions = ptr.To(completions)
		j.Spec.BackoffLimit = ptr.To(int32(6))
		j.Status = batchv1.JobStatus{
			Active:    1,
			Ready:     ptr.To(int32(0)),
			StartTime: runningJob(name).Status.StartTime,
		}
	})
}

// pendingPod — a pod waiting for container creation
func pendingPod() *corev1.Pod {
	return podWaiting("ContainerCreating")
}

// failedInitPod — a pod whose init container terminated with an error
func failedInitPod() *corev1.Pod {
	return &corev1.Pod{Status: corev1.PodStatus{
		Phase: corev1.PodPending,
		InitContainerStatuses: []corev1.ContainerStatus{
			{Name: "init", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}}},
		},
	}}
}

// podObs comes from engine_test.go — a pod observation with the same fields

// TestEngine_MultipodIgnoresFailedPodObservation — the main engine guard: in a Job with
// several pods, the failure of one pod does not move the execution status.
//
// Regression without the rule: the first pod with a failed init container moved the whole Job
// to FailedInit, although the other pods were running and k8s was replacing the failed one.
func TestEngine_MultipodIgnoresFailedPodObservation(t *testing.T) {
	key := "dispatcher/j"

	pub := &mockPublisher{}
	e := NewEngine(pub, nil)

	e.Observe(jobObs(key, "add", multipodTestJob("j", 3, 3)))

	// Intermediate progress from pods applies: without it the Job would not leave Created
	change := e.Observe(podObs(key, pendingPod()))
	require.NotNil(t, change)
	require.Equal(t, contracts.JobPending, change.NewStatus)

	// ...but "pod failed" does not
	assert.Nil(t, e.Observe(podObs(key, failedInitPod())))

	status, ok := e.Get(key)
	require.True(t, ok)
	assert.Equal(t, contracts.JobPending, status, "the status did not change")
}

// TestEngine_SinglepodAppliesFailedPodObservation — control for the previous test:
// in a single-pod Job a pod failure still moves it to FailedInit
func TestEngine_SinglepodAppliesFailedPodObservation(t *testing.T) {
	key := "dispatcher/j"

	pub := &mockPublisher{}
	e := NewEngine(pub, nil)

	e.Observe(jobObs(key, "add", multipodTestJob("j", 1, 1)))
	e.Observe(podObs(key, pendingPod()))

	change := e.Observe(podObs(key, failedInitPod()))
	require.NotNil(t, change)
	assert.Equal(t, contracts.JobFailedInit, change.NewStatus)
}

// TestEngine_MultipodJobUpdateIgnoredFailedCount — the Job controller sees one failed
// pod out of three, but that does not count as a failure: the status stays Running
func TestEngine_MultipodJobUpdateIgnoredFailedCount(t *testing.T) {
	key := "dispatcher/j"

	pub := &mockPublisher{}
	e := NewEngine(pub, nil)

	runningMultipod := func() *batchv1.Job {
		job := multipodTestJob("j", 3, 3)
		job.Status.Active = 3
		job.Status.Ready = ptr.To(int32(3))

		return job
	}

	e.Observe(jobObs(key, "add", runningMultipod()))

	job := runningMultipod()
	job.Status.Active = 2
	job.Status.Ready = ptr.To(int32(2))
	job.Status.Failed = 1

	change := e.Observe(jobObs(key, "update", job))
	assert.Nil(t, change, "Running → Running, no changes")

	status, ok := e.Get(key)
	require.True(t, ok)
	assert.Equal(t, contracts.JobRunning, status)
}

// failedCreateEventObs — an event controller observation of a Job pod creation error
func failedCreateEventObs(key string) Observation {
	return Observation{
		Key:       key,
		Source:    SourceEvent,
		EventType: "update",
		Name:      "j",
		TaskID:    "task-1",
		JobType:   "test-action",
		Event: &corev1.Event{
			Reason:         "FailedCreate",
			InvolvedObject: corev1.ObjectReference{Kind: "Job"},
			Message:        "exceeded quota: jobs-quota",
		},
	}
}

// TestEngine_MultipodIgnoresFailedCreateEvent — a gap guard: in a Job with several pods
// the "pod could not be created" event refers to one pod and does not announce the execution
// as finished.
//
// Regression without the rule: the first pod that could not be created (quota, service account, admission)
// gave a terminal FailedCreate — the limiter slot was freed, the jobs_active metric
// dropped, the ActionExecution record looked finished, although the other pods kept
// running and could complete the Job successfully.
func TestEngine_MultipodIgnoresFailedCreateEvent(t *testing.T) {
	key := "dispatcher/j"

	pub := &mockPublisher{}
	e := NewEngine(pub, nil)

	e.Observe(jobObs(key, "add", multipodTestJob("j", 3, 3)))

	before, ok := e.Get(key)
	require.True(t, ok)

	published := len(pub.events)

	assert.Nil(t, e.Observe(failedCreateEventObs(key)), "the failure of one pod does not publish an event")

	after, ok := e.Get(key)
	require.True(t, ok)
	assert.Equal(t, before, after, "the status did not change")
	assert.Len(t, pub.events, published, "the canonical event is not published")
}

// TestEngine_SinglepodAppliesFailedCreateEvent — control: in a single-pod Job the FailedCreate
// event stays terminal — there is nothing more to create, no retries will happen
func TestEngine_SinglepodAppliesFailedCreateEvent(t *testing.T) {
	key := "dispatcher/j"

	pub := &mockPublisher{}
	e := NewEngine(pub, nil)

	e.Observe(jobObs(key, "add", multipodTestJob("j", 1, 1)))

	change := e.Observe(failedCreateEventObs(key))
	require.NotNil(t, change)
	assert.Equal(t, contracts.JobFailedCreate, change.NewStatus)
}
