package statusengine

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/log"
)

// mockPublisher accumulates published events for verification.
type mockPublisher struct {
	events []*contracts.JobStatusChange
}

func (m *mockPublisher) PublishJobEvent(e *contracts.JobStatusChange) {
	m.events = append(m.events, e)
}

// testJob creates a Job with a minimal label set and applies mutate.
func testJob(name string, mutate func(*batchv1.Job)) *batchv1.Job {
	j := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "dispatcher",
			Labels: map[string]string{
				"job_type":   "test-action",
				"job_id":     "task-1",
				"trigger-by": "schedule",
			},
		},
	}
	if mutate != nil {
		mutate(j)
	}
	return j
}

// jobObs builds an Observation for the Job controller.
func jobObs(key, eventType string, job *batchv1.Job) Observation {
	return Observation{
		Key:       key,
		Source:    SourceJob,
		EventType: eventType,
		Name:      job.Name,
		TaskID:    "task-1",
		JobType:   "test-action",
		Trigger:   "schedule",
		Job:       job,
	}
}

// runningJob returns a Job in the Running status (Active=1, Ready=1).
func runningJob(name string) *batchv1.Job {
	return testJob(name, func(j *batchv1.Job) {
		j.Status = batchv1.JobStatus{
			StartTime: &metav1.Time{Time: time.Now()},
			Active:    1,
			Ready:     ptr.To(int32(1)),
		}
	})
}

// recordingLogger intercepts the engine structured logs (DebugwCtx/InfowCtx/WarnwCtx);
// the other methods come from the embedded log.LoggerWrapper.
// Needed because testutil.NewTestLogger silences everything below Error.
type recordingLogger struct {
	*log.LoggerWrapper

	entries []logEntry
}

// logEntry — one log entry: level, message + key=value fields.
type logEntry struct {
	level string
	msg   string
	kv    map[string]interface{}
}

func newRecordingLogger() *recordingLogger {
	return &recordingLogger{LoggerWrapper: &log.LoggerWrapper{SugaredLogger: zap.NewNop().Sugar()}}
}

// record saves an entry by parsing key=value pairs
func (r *recordingLogger) record(level, msg string, kv []interface{}) {
	fields := make(map[string]interface{}, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		if key, ok := kv[i].(string); ok {
			fields[key] = kv[i+1]
		}
	}

	r.entries = append(r.entries, logEntry{level: level, msg: msg, kv: fields})
}

func (r *recordingLogger) DebugwCtx(_ context.Context, _, msg string, kv ...interface{}) {
	r.record("debug", msg, kv)
}

func (r *recordingLogger) InfowCtx(_ context.Context, _, msg string, kv ...interface{}) {
	r.record("info", msg, kv)
}

func (r *recordingLogger) WarnwCtx(_ context.Context, _, msg string, kv ...interface{}) {
	r.record("warn", msg, kv)
}

// findLevel looks up the first entry of the given level with the given message
func (r *recordingLogger) findLevel(level, msg string) (logEntry, bool) {
	for _, e := range r.entries {
		if e.level == level && e.msg == msg {
			return e, true
		}
	}

	return logEntry{}, false
}

// find looks up the first entry with the given message
func (r *recordingLogger) find(msg string) (logEntry, bool) {
	for _, e := range r.entries {
		if e.msg == msg {
			return e, true
		}
	}

	return logEntry{}, false
}

// failedJob — a Job after an attempt failure: Failed>0, Active=0 → GetJobStatus returns Failed.
func failedJob(name string, failures int32) *batchv1.Job {
	return testJob(name, func(j *batchv1.Job) {
		j.Status = batchv1.JobStatus{
			StartTime: &metav1.Time{Time: time.Now()},
			Failed:    failures,
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"},
			},
		}
	})
}

// retryingJob — a Job at retry time: Failed>0 and Active>0 → GetJobStatus returns Running.
func retryingJob(name string) *batchv1.Job {
	return testJob(name, func(j *batchv1.Job) {
		j.Status = batchv1.JobStatus{
			StartTime: &metav1.Time{Time: time.Now()},
			Failed:    1,
			Active:    1,
		}
	})
}

// TestEngine_JobAdd checks publication of "" → Created and cache population.
func TestEngine_JobAdd(t *testing.T) {
	pub := &mockPublisher{}
	e := NewEngine(pub, nil)

	change := e.Observe(jobObs("dispatcher/j", "add", testJob("j", nil)))

	require.NotNil(t, change)
	assert.Equal(t, contracts.JobStatus(""), change.OldStatus)
	assert.Equal(t, contracts.JobCreated, change.NewStatus)
	assert.Equal(t, "add", change.EventType)
	assert.Equal(t, "task-1", change.TaskID)
	assert.Equal(t, "test-action", change.JobType)

	require.Len(t, pub.events, 1)
	assert.Same(t, change, pub.events[0])

	assert.Equal(t, contracts.JobCreated, e.state["dispatcher/j"].status)
}

// TestEngine_JobAddTerminal checks that add is published for a terminal status too
// (unlike update, which goes through Transition).
func TestEngine_JobAddTerminal(t *testing.T) {
	pub := &mockPublisher{}
	e := NewEngine(pub, nil)

	now := time.Now()
	job := testJob("j", func(j *batchv1.Job) {
		j.Status = batchv1.JobStatus{
			StartTime:      &metav1.Time{Time: now},
			CompletionTime: &metav1.Time{Time: now},
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
			},
		}
	})

	change := e.Observe(jobObs("dispatcher/j", "add", job))

	require.NotNil(t, change)
	assert.Equal(t, contracts.JobStatus(""), change.OldStatus)
	assert.Equal(t, contracts.JobSucceeded, change.NewStatus)
	assert.Len(t, pub.events, 1)
}

// TestEngine_JobUpdateTransition checks the Created → Running transition.
func TestEngine_JobUpdateTransition(t *testing.T) {
	pub := &mockPublisher{}
	e := NewEngine(pub, nil)

	e.Observe(jobObs("dispatcher/j", "add", testJob("j", nil)))

	change := e.Observe(jobObs("dispatcher/j", "update", runningJob("j")))

	require.NotNil(t, change)
	assert.Equal(t, contracts.JobCreated, change.OldStatus)
	assert.Equal(t, contracts.JobRunning, change.NewStatus)
	assert.Len(t, pub.events, 2)

	assert.Equal(t, contracts.JobRunning, e.state["dispatcher/j"].status)
}

// TestEngine_JobUpdateDedup checks that a repeated observation with the same
// status is not published and does not change the cache.
func TestEngine_JobUpdateDedup(t *testing.T) {
	pub := &mockPublisher{}
	e := NewEngine(pub, nil)

	e.Observe(jobObs("dispatcher/j", "add", testJob("j", nil)))

	change := e.Observe(jobObs("dispatcher/j", "update", testJob("j", nil)))

	assert.Nil(t, change)
	assert.Len(t, pub.events, 1)
}

// TestEngine_JobDelete checks publication of Created → Deleted and cache cleanup.
func TestEngine_JobDelete(t *testing.T) {
	pub := &mockPublisher{}
	e := NewEngine(pub, nil)

	e.Observe(jobObs("dispatcher/j", "add", testJob("j", nil)))

	// Deleted (unlike DeletedTTL) must be published
	pub.events = nil

	deleting := testJob("j", func(j *batchv1.Job) {
		j.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	})
	change := e.Observe(jobObs("dispatcher/j", "delete", deleting))

	require.NotNil(t, change)
	assert.Equal(t, contracts.JobCreated, change.OldStatus)
	assert.Equal(t, contracts.JobDeleted, change.NewStatus)
	assert.Equal(t, "delete", change.EventType)

	require.Len(t, pub.events, 1, "Deleted must be published to the Hub")
	assert.Equal(t, contracts.JobDeleted, pub.events[0].NewStatus)

	_, known := e.state["dispatcher/j"]
	assert.False(t, known)
}

// TestEngine_JobDeleteTTLToDeletedSkipped checks that DeletedTTL → Deleted is cut off.
func TestEngine_JobDeleteTTLToDeletedSkipped(t *testing.T) {
	pub := &mockPublisher{}
	e := NewEngine(pub, nil)

	// Pre-fill the cache with the DeletedTTL status.
	e.state["dispatcher/j"] = stateEntry{status: contracts.JobDeletedTTL}

	deleting := testJob("j", func(j *batchv1.Job) {
		j.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	})
	change := e.Observe(jobObs("dispatcher/j", "delete", deleting))

	assert.Nil(t, change)
	assert.Len(t, pub.events, 0)
}

// TestEngine_PodObservation checks a pod observation: Created → Running.
func TestEngine_PodObservation(t *testing.T) {
	pub := &mockPublisher{}
	e := NewEngine(pub, nil)

	e.Observe(jobObs("dispatcher/j", "add", testJob("j", nil)))

	change := e.Observe(Observation{
		Key:       "dispatcher/j",
		Source:    SourcePod,
		EventType: "update",
		Name:      "j",
		TaskID:    "task-1",
		JobType:   "test-action",
		Pod:       &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning}},
	})

	require.NotNil(t, change)
	assert.Equal(t, contracts.JobCreated, change.OldStatus)
	assert.Equal(t, contracts.JobRunning, change.NewStatus)
	assert.Equal(t, "update", change.EventType)
}

// TestEngine_EventObservation checks a FailedCreate observation: Created → FailedCreate.
func TestEngine_EventObservation(t *testing.T) {
	pub := &mockPublisher{}
	e := NewEngine(pub, nil)

	e.Observe(jobObs("dispatcher/j", "add", testJob("j", nil)))

	change := e.Observe(Observation{
		Key:       "dispatcher/j",
		Source:    SourceEvent,
		EventType: "update",
		Name:      "j",
		TaskID:    "task-1",
		JobType:   "test-action",
		Event: &corev1.Event{
			Reason:         "FailedCreate",
			InvolvedObject: corev1.ObjectReference{Kind: "Job"},
			Message:        "service account not found",
		},
	})

	require.NotNil(t, change)
	assert.Equal(t, contracts.JobCreated, change.OldStatus)
	assert.Equal(t, contracts.JobFailedCreate, change.NewStatus)
	assert.Equal(t, "ServiceAccountNotFound", change.NewReason)
}

// TestEngine_NilPublisher checks that the engine works without a publisher.
func TestEngine_NilPublisher(t *testing.T) {
	e := NewEngine(nil, nil)

	change := e.Observe(jobObs("dispatcher/j", "add", testJob("j", nil)))

	require.NotNil(t, change)
	assert.Equal(t, contracts.JobCreated, change.NewStatus)
}

// TestEngine_ExternalUnknownKey checks that a pod observation for a Job
// not in the cache yet is not published ("" → Running is forbidden by the table).
func TestEngine_ExternalUnknownKey(t *testing.T) {
	pub := &mockPublisher{}
	e := NewEngine(pub, nil)

	change := e.Observe(Observation{
		Key:       "dispatcher/unknown",
		Source:    SourcePod,
		EventType: "update",
		Name:      "unknown",
		Pod:       &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning}},
	})

	assert.Nil(t, change)
	assert.Len(t, pub.events, 0)
}

// TestEngine_JobFailedReasonAndFailedCount checks that for Failed
// the reason from the JobFailed condition and the attempts counter are filled.
//
// Route: Created → Running → Failed.
func TestEngine_JobFailedReasonAndFailedCount(t *testing.T) {
	pub := &mockPublisher{}
	e := NewEngine(pub, nil)

	e.Observe(jobObs("dispatcher/j", "add", testJob("j", nil)))
	e.Observe(jobObs("dispatcher/j", "update", runningJob("j")))

	failed := testJob("j", func(j *batchv1.Job) {
		j.Status = batchv1.JobStatus{
			StartTime: &metav1.Time{Time: time.Now()},
			Failed:    1,
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"},
			},
		}
	})
	change := e.Observe(jobObs("dispatcher/j", "update", failed))

	require.NotNil(t, change)
	assert.Equal(t, contracts.JobRunning, change.OldStatus)
	assert.Equal(t, contracts.JobFailed, change.NewStatus)
	assert.Equal(t, int32(1), change.FailedCount)
	assert.Equal(t, "BackoffLimitExceeded", change.NewReason)
}

// TestEngine_LenAndGet checks the Len and Get methods (access to the engine cache).
func TestEngine_LenAndGet(t *testing.T) {
	e := NewEngine(nil, nil)

	assert.Equal(t, 0, e.Len())

	_, ok := e.Get("dispatcher/j")
	assert.False(t, ok)

	e.Observe(jobObs("dispatcher/j", "add", testJob("j", nil)))

	assert.Equal(t, 1, e.Len())

	status, ok := e.Get("dispatcher/j")
	assert.True(t, ok)
	assert.Equal(t, contracts.JobCreated, status)
}

// TestEngine_LogChangeWithLogger checks that logging with a real logger
// (logChange branches) does not panic and does not affect the returned change.
func TestEngine_LogChangeWithLogger(t *testing.T) {
	logger := testutil.NewTestLogger(t)
	e := NewEngine(&mockPublisher{}, logger)

	now := time.Now()
	job := testJob("j", func(j *batchv1.Job) {
		j.Status = batchv1.JobStatus{
			StartTime:      &metav1.Time{Time: now},
			CompletionTime: &metav1.Time{Time: now},
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
			},
		}
	})

	change := e.Observe(jobObs("dispatcher/j", "add", job))

	require.NotNil(t, change)
	assert.Equal(t, contracts.JobSucceeded, change.NewStatus)
}

// TestEngine_AttemptLogs checks the attempts counter: [JOB FAILED] accumulates failures,
// [JOB RETRY] prints attempt=N/M where M = backoffLimit+1.
//
// Route: add → Created → Running → Failed(1) → Retrying → Failed(2)
func TestEngine_AttemptLogs(t *testing.T) {
	const (
		key          = "dispatcher/j"
		backoffLimit = int32(3)
	)

	pub := &mockPublisher{}
	logger := newRecordingLogger()
	e := NewEngine(pub, logger)

	// BackoffLimit is filled by the Job controller from job.Spec.BackoffLimit
	obs := func(eventType string, job *batchv1.Job) Observation {
		o := jobObs(key, eventType, job)
		o.BackoffLimit = backoffLimit

		return o
	}

	require.NotNil(t, e.Observe(obs("add", testJob("j", nil))))
	require.NotNil(t, e.Observe(obs("update", runningJob("j"))))

	// 1st failure → [JOB FAILED] failures=1 backoffLimit=3
	require.NotNil(t, e.Observe(obs("update", failedJob("j", 1))))

	entry, ok := logger.find("[JOB FAILED] was failed")
	require.True(t, ok, "the log [JOB FAILED] is expected")
	assert.Equal(t, "j", entry.kv["name"])
	assert.Equal(t, int32(1), entry.kv["failures"])
	assert.Equal(t, backoffLimit, entry.kv["backoffLimit"])

	// retry → [JOB RETRY] attempt=2/4
	logger.entries = nil

	change := e.Observe(obs("update", retryingJob("j")))
	require.NotNil(t, change)
	assert.Equal(t, contracts.JobRetrying, change.NewStatus)

	entry, ok = logger.find("[JOB RETRY]")
	require.True(t, ok, "the log [JOB RETRY] is expected")
	assert.Equal(t, "2/4", entry.kv["attempt"], "failures=1 → attempt 2 of backoffLimit+1=4")

	// 2nd failure → the counter accumulated
	logger.entries = nil
	require.NotNil(t, e.Observe(obs("update", failedJob("j", 2))))

	entry, ok = logger.find("[JOB FAILED] was failed")
	require.True(t, ok)
	assert.Equal(t, int32(2), entry.kv["failures"])
}

// TestEngine_AttemptLogsResetOnDelete checks that the attempts counter is reset
// together with the cache entry.
func TestEngine_AttemptLogsResetOnDelete(t *testing.T) {
	const (
		key          = "dispatcher/j"
		backoffLimit = int32(3)
	)

	pub := &mockPublisher{}
	logger := newRecordingLogger()
	e := NewEngine(pub, logger)

	obs := func(eventType string, job *batchv1.Job) Observation {
		o := jobObs(key, eventType, job)
		o.BackoffLimit = backoffLimit

		return o
	}

	require.NotNil(t, e.Observe(obs("add", testJob("j", nil))))
	require.NotNil(t, e.Observe(obs("update", runningJob("j"))))
	require.NotNil(t, e.Observe(obs("update", failedJob("j", 1))))

	// Job deletion: the cache entry (and the counter) is reset
	deleted := testJob("j", func(j *batchv1.Job) {
		ts := metav1.Now()
		j.DeletionTimestamp = &ts
	})
	require.NotNil(t, e.Observe(obs("delete", deleted)))
	assert.Equal(t, 0, e.Len(), "the cache entry must be deleted together with the counter")

	// A Job with the same name is created again → the counter starts from zero
	logger.entries = nil
	require.NotNil(t, e.Observe(obs("add", testJob("j", nil))))
	require.NotNil(t, e.Observe(obs("update", runningJob("j"))))
	require.NotNil(t, e.Observe(obs("update", failedJob("j", 1))))

	entry, ok := logger.find("[JOB FAILED] was failed")
	require.True(t, ok)
	assert.Equal(t, int32(1), entry.kv["failures"], "the counter must start over, not continue")
}

// TestEngine_AttemptLogsSurviveExternalObservation checks that a pod/event observation
// does not reset the failures counter accumulated by the Job controller: observeExternal
// overwrites stateEntry entirely, so failures must be carried over.
func TestEngine_AttemptLogsSurviveExternalObservation(t *testing.T) {
	const (
		key          = "dispatcher/j"
		backoffLimit = int32(3)
	)

	pub := &mockPublisher{}
	logger := newRecordingLogger()
	e := NewEngine(pub, logger)

	obs := func(eventType string, job *batchv1.Job) Observation {
		o := jobObs(key, eventType, job)
		o.BackoffLimit = backoffLimit

		return o
	}

	require.NotNil(t, e.Observe(obs("add", testJob("j", nil))))
	require.NotNil(t, e.Observe(obs("update", runningJob("j"))))
	require.NotNil(t, e.Observe(obs("update", failedJob("j", 1))))

	// A pod observation returns the Job to Running (retry race) — the counter must not be lost
	require.NotNil(t, e.Observe(Observation{
		Key:       key,
		Source:    SourcePod,
		EventType: "update",
		Name:      "j",
		TaskID:    "task-1",
		JobType:   "test-action",
		Pod:       &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning}},
	}))

	// the next failure → failures=2, not 1
	logger.entries = nil
	require.NotNil(t, e.Observe(obs("update", failedJob("j", 2))))

	entry, ok := logger.find("[JOB FAILED] was failed")
	require.True(t, ok)
	assert.Equal(t, int32(2), entry.kv["failures"], "the counter must be preserved after an external observation")
}

// TestEngine_ReplacedFlagReachesExternalObservations checks that the "Job replaced by a manual
// run" flag (worker.replaceActiveJobs marks the active Job and SYNCHRONOUSLY frees the limiter
// slot) reaches terminal statuses published from an external source too: the engine learns it
// from a Job observation, and the event/pod observation carries Replaced = true, otherwise
// worker.Manager would decrement the limiter again for a Job whose slot is already freed.
//
// The scenario is real: an instance being replaced by a CronJob has not got a pod yet (Created),
// while the event controller reports a pod creation error → terminal FailedCreate.
func TestEngine_ReplacedFlagReachesExternalObservations(t *testing.T) {
	pub := &mockPublisher{}
	e := NewEngine(pub, nil)

	const key = "dispatcher/j"

	annotated := testJob("j", func(j *batchv1.Job) {
		j.Annotations = map[string]string{kube.ReplaceByManualRunAnnotation: "true"}
		j.Status = batchv1.JobStatus{Active: 1}
	})

	require.NotNil(t, e.Observe(jobObs(key, "add", annotated)))
	assert.Equal(t, contracts.JobCreated, func() contracts.JobStatus {
		status, _ := e.Get(key)

		return status
	}())

	// The Job observation carries the replacement flag: in production it is filled by the job controller
	// from the annotation (kubernetes/controller/job.go)
	jobObservation := jobObs(key, "update", annotated)
	jobObservation.Replaced = true
	e.Observe(jobObservation)

	change := e.Observe(Observation{
		Key:       key,
		Source:    SourceEvent,
		EventType: "update",
		Name:      "j",
		TaskID:    "task-1",
		JobType:   "test-action",
		Event: &corev1.Event{
			Reason:         "FailedCreate",
			InvolvedObject: corev1.ObjectReference{Kind: "Job"},
			Message:        "service account not found",
		},
	})

	require.NotNil(t, change)
	assert.Equal(t, contracts.JobFailedCreate, change.NewStatus)
	assert.True(t, change.Replaced, "a terminal status from an external source must not free the limiter slot again")
}

// podObs builds an Observation for the pod controller
func podObs(key string, pod *corev1.Pod) Observation {
	return Observation{
		Key:       key,
		Source:    SourcePod,
		EventType: "update",
		Name:      "j",
		TaskID:    "task-1",
		JobType:   "test-action",
		Pod:       pod,
	}
}

// podWaiting — a pod waiting with the given reason (ContainerCreating / ImagePullBackOff)
func podWaiting(waitingReason string) *corev1.Pod {
	return &corev1.Pod{Status: corev1.PodStatus{
		Phase: corev1.PodPending,
		ContainerStatuses: []corev1.ContainerStatus{
			{Name: "c", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: waitingReason}}},
		},
	}}
}

// podRunning — a pod in the Running phase
func podRunning() *corev1.Pod {
	return &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning}}
}

// rejectedTransitionMsg — the Warn message about a dropped transition (see Engine.logRejected)
const rejectedTransitionMsg = "Rejected job status transition - keeping old status"

// TestEngine_LogsRejectedTransitions checks that only an unexpected refusal (not-allowed)
// reaches Warn, while regular absorbing/noop stay silent.
func TestEngine_LogsRejectedTransitions(t *testing.T) {
	const key = "dispatcher/j"

	t.Run("not-allowed logs a Warn", func(t *testing.T) {
		logger := newRecordingLogger()
		e := NewEngine(&mockPublisher{}, logger)

		require.NotNil(t, e.Observe(jobObs(key, "add", testJob("j", nil))))
		require.NotNil(t, e.Observe(podObs(key, podWaiting("ImagePullBackOff"))))
		logger.entries = nil

		// A stale pod event proposes Pending while the Job is already in PendingError
		assert.Nil(t, e.Observe(podObs(key, podWaiting("ContainerCreating"))))

		entry, ok := logger.findLevel("warn", rejectedTransitionMsg)
		require.True(t, ok, "a Warn about the rejected transition is expected")
		assert.Equal(t, "pod", entry.kv["source"])
		assert.Equal(t, key, entry.kv["key"])
		assert.Equal(t, contracts.JobPendingError, entry.kv["old_status"])
		assert.Equal(t, contracts.JobPending, entry.kv["new_status"])
		assert.Equal(t, reasonNotAllowed, entry.kv["reason"])
	})

	t.Run("absorbing is silent", func(t *testing.T) {
		logger := newRecordingLogger()
		e := NewEngine(&mockPublisher{}, logger)

		succeeded := testJob("j", func(j *batchv1.Job) {
			j.Status = batchv1.JobStatus{
				StartTime:      &metav1.Time{Time: time.Now().Add(-time.Minute)},
				CompletionTime: &metav1.Time{Time: time.Now()},
				Conditions:     []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}},
			}
		})
		require.NotNil(t, e.Observe(jobObs(key, "add", succeeded)))

		// A stale pod event for a finished Job: absorbed without logs
		assert.Nil(t, e.Observe(podObs(key, podRunning())))

		_, ok := logger.findLevel("warn", rejectedTransitionMsg)
		assert.False(t, ok, "absorbing must not reach Warn")
	})
}

// TestEngine_LogsExpectedRejectionsInDebug checks that expected refusals (retry race,
// guard operation, a briefly not-ready Job) go to Debug, not Warn; noop is silent.
func TestEngine_LogsExpectedRejectionsInDebug(t *testing.T) {
	const key = "dispatcher/j"

	t.Run("running-downgrade logs a Debug", func(t *testing.T) {
		logger := newRecordingLogger()
		e := NewEngine(&mockPublisher{}, logger)

		require.NotNil(t, e.Observe(jobObs(key, "add", runningJob("j"))))
		logger.entries = nil

		// A pod event proposes Pending while the Job is already Running (retry race)
		assert.Nil(t, e.Observe(podObs(key, podWaiting("ContainerCreating"))))

		entry, ok := logger.findLevel("debug", "Keeping old status for expected race/guard")
		require.True(t, ok, "a Debug about the expected race is expected")
		assert.Equal(t, reasonRunningDowngrade, entry.kv["reason"])
		assert.Equal(t, contracts.JobRunning, entry.kv["old_status"])
		assert.Equal(t, contracts.JobPending, entry.kv["new_status"])
	})

	t.Run("failedcreate-guard logs a Debug", func(t *testing.T) {
		logger := newRecordingLogger()
		e := NewEngine(&mockPublisher{}, logger)

		require.NotNil(t, e.Observe(jobObs(key, "add", testJob("j", nil))))
		require.NotNil(t, e.Observe(Observation{
			Key: key, Source: SourceEvent, EventType: "update", Name: "j", TaskID: "task-1", JobType: "test-action",
			Event: &corev1.Event{
				Reason:         "FailedCreate",
				InvolvedObject: corev1.ObjectReference{Kind: "Job"},
				Message:        "service account not found",
			},
		}))
		logger.entries = nil

		// The Job controller sees the pod and proposes Running — the guard prevents degradation
		assert.Nil(t, e.Observe(jobObs(key, "update", runningJob("j"))))

		entry, ok := logger.findLevel("debug", "Keeping old status for expected race/guard")
		require.True(t, ok, "a Debug about the guard operation is expected")
		assert.Equal(t, reasonFailedCreateGuard, entry.kv["reason"])
		assert.Equal(t, contracts.JobFailedCreate, entry.kv["old_status"])
	})

	t.Run("transient not-ready logs a Debug", func(t *testing.T) {
		logger := newRecordingLogger()
		e := NewEngine(&mockPublisher{}, logger)

		require.NotNil(t, e.Observe(jobObs(key, "add", runningJob("j"))))
		logger.entries = nil

		// The Job is active but Ready is briefly 0 → Created is proposed
		notReady := testJob("j", func(j *batchv1.Job) {
			j.Status = batchv1.JobStatus{
				StartTime: &metav1.Time{Time: time.Now()},
				Active:    1,
				Ready:     ptr.To(int32(0)),
			}
		})
		assert.Nil(t, e.Observe(jobObs(key, "update", notReady)))

		entry, ok := logger.findLevel("debug", "Keeping old status for transient not-ready job")
		require.True(t, ok, "a Debug about the briefly not-ready Job is expected")
		assert.Equal(t, contracts.JobRunning, entry.kv["old_status"])
		assert.Equal(t, contracts.JobCreated, entry.kv["new_status"])

		_, ok = logger.findLevel("warn", rejectedTransitionMsg)
		assert.False(t, ok, "regular Job not-readiness must not reach Warn")
	})

	t.Run("noop is silent", func(t *testing.T) {
		logger := newRecordingLogger()
		e := NewEngine(&mockPublisher{}, logger)

		require.NotNil(t, e.Observe(jobObs(key, "add", runningJob("j"))))

		// The same status: nothing changes and nothing is logged
		assert.Nil(t, e.Observe(podObs(key, podRunning())))

		_, ok := logger.findLevel("warn", rejectedTransitionMsg)
		assert.False(t, ok, "noop must not reach Warn")
	})
}

// TestEngine_DeletedTTLNotPublished checks that DeletedTTL is not published to the Hub:
// the change is returned to the controller and logged, but subscribers (worker, duration
// collector) do not receive it.
//
// Route: add → Succeeded → (DeletionTimestamp == CompletionTime+TTL) → DeletedTTL
func TestEngine_DeletedTTLNotPublished(t *testing.T) {
	pub := &mockPublisher{}
	logger := newRecordingLogger()
	e := NewEngine(pub, logger)

	// Fixture for contracts.GetJobStatus: DeletionTimestamp == CompletionTime+TTL → DeletedTTL
	completed := time.Now()
	ttl := int32(60)

	succeeded := testJob("j", func(j *batchv1.Job) {
		j.Spec.TTLSecondsAfterFinished = ptr.To(ttl)
		j.Status = batchv1.JobStatus{
			StartTime:      &metav1.Time{Time: completed},
			CompletionTime: &metav1.Time{Time: completed},
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
			},
		}
	})

	require.NotNil(t, e.Observe(jobObs("dispatcher/j", "add", succeeded)))

	// Act: the Job is deleted by the TTL controller — k8s sets DeletionTimestamp at the TTL moment
	pub.events = nil

	deleted := succeeded.DeepCopy()
	deleted.DeletionTimestamp = &metav1.Time{Time: completed.Add(time.Duration(ttl) * time.Second)}

	change := e.Observe(jobObs("dispatcher/j", "update", deleted))

	// The change is returned to the controller, the engine cache advances
	require.NotNil(t, change)
	assert.Equal(t, contracts.JobSucceeded, change.OldStatus)
	assert.Equal(t, contracts.JobDeletedTTL, change.NewStatus)

	status, known := e.Get("dispatcher/j")
	require.True(t, known)
	assert.Equal(t, contracts.JobDeletedTTL, status)

	// The log is preserved
	_, ok := logger.find("[JOB DELETED] was deleted by TTL")
	assert.True(t, ok, "the log [JOB DELETED] was deleted by TTL is expected")

	// In the Hub — silence
	assert.Empty(t, pub.events, "DeletedTTL must not be published to the Hub")
}

// TestEngine_TerminalStatusFillsFinishedAt checks completion time (FinishedAt)
// is filled for terminal statuses: ActionExecution records the result before
// the Job is deleted, and this time cannot be recovered otherwise.
func TestEngine_TerminalStatusFillsFinishedAt(t *testing.T) {
	t.Run("succeeded uses completionTime", func(t *testing.T) {
		pub := &mockPublisher{}
		e := NewEngine(pub, nil)

		completed := time.Now().Add(-time.Minute)
		job := testJob("j", func(j *batchv1.Job) {
			j.Status = batchv1.JobStatus{
				StartTime:      &metav1.Time{Time: completed.Add(-4 * time.Minute)},
				CompletionTime: &metav1.Time{Time: completed},
				Conditions:     []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}},
			}
		})

		change := e.Observe(jobObs("dispatcher/j", "add", job))

		require.NotNil(t, change)
		assert.Equal(t, contracts.JobSucceeded, change.NewStatus)
		assert.Equal(t, completed.Unix(), change.FinishedAt.Unix())
	})

	t.Run("failed uses failed condition lastProbeTime", func(t *testing.T) {
		pub := &mockPublisher{}
		e := NewEngine(pub, nil)

		probe := time.Now().Add(-2 * time.Minute)
		job := testJob("j", func(j *batchv1.Job) {
			j.Status = batchv1.JobStatus{
				StartTime: &metav1.Time{Time: probe.Add(-time.Minute)},
				Failed:    1,
				Conditions: []batchv1.JobCondition{{
					Type:          batchv1.JobFailed,
					Status:        corev1.ConditionTrue,
					LastProbeTime: metav1.Time{Time: probe},
				}},
			}
		})

		change := e.Observe(jobObs("dispatcher/j", "add", job))

		require.NotNil(t, change)
		assert.Equal(t, contracts.JobFailed, change.NewStatus)
		assert.Equal(t, probe.Unix(), change.FinishedAt.Unix())
	})

	t.Run("failed fills finishedAt and reason from failureTarget", func(t *testing.T) {
		// The real path after retries: the last pod has already failed, the counter is 2, but k8s
		// published only FailureTarget — the Failed condition is not in the object yet. Without this
		// the result passport stays without a completion time and a reason.
		pub := &mockPublisher{}
		e := NewEngine(pub, nil)

		probe := time.Now().Add(-2 * time.Minute)
		job := testJob("j", func(j *batchv1.Job) {
			j.Status = batchv1.JobStatus{
				StartTime: &metav1.Time{Time: probe.Add(-30 * time.Second)},
				Failed:    2,
				Conditions: []batchv1.JobCondition{{
					Type:          batchv1.JobFailureTarget,
					Status:        corev1.ConditionTrue,
					Reason:        "BackoffLimitExceeded",
					LastProbeTime: metav1.Time{Time: probe},
				}},
			}
		})

		change := e.Observe(jobObs("dispatcher/j", "add", job))

		require.NotNil(t, change)
		assert.Equal(t, contracts.JobFailed, change.NewStatus)
		assert.Equal(t, "BackoffLimitExceeded", change.NewReason)
		assert.Equal(t, probe.Unix(), change.FinishedAt.Unix())
		assert.InDelta(t, 30.0, change.Duration.Seconds(), 0.001)
	})

	t.Run("failed on retrying update carries finishedAt and reason", func(t *testing.T) {
		// The real event route (not "add"): Running → Failed (pod failed) → Retrying
		// (k8s started the next one) → Failed with FailureTarget. It is on this update transition
		// that used to lose data, so the guard follows the same path via Transition and dedup.
		pub := &mockPublisher{}
		e := NewEngine(pub, nil)

		probe := time.Now().Add(-time.Minute)
		startTime := probe.Add(-30 * time.Second)

		jobWith := func(failed, active int32, mutate func(*batchv1.Job)) *batchv1.Job {
			return testJob("j", func(j *batchv1.Job) {
				j.Status = batchv1.JobStatus{
					StartTime: &metav1.Time{Time: startTime},
					Failed:    failed,
					Active:    active,
					Ready:     ptr.To(active),
				}

				if mutate != nil {
					mutate(j)
				}
			})
		}

		require.NotNil(t, e.Observe(jobObs("dispatcher/j", "add", jobWith(0, 1, nil))))
		require.NotNil(t, e.Observe(jobObs("dispatcher/j", "update", jobWith(1, 0, nil))))
		require.NotNil(t, e.Observe(jobObs("dispatcher/j", "update", jobWith(1, 1, nil))))

		change := e.Observe(jobObs("dispatcher/j", "update", jobWith(2, 0, func(j *batchv1.Job) {
			j.Status.Conditions = []batchv1.JobCondition{{
				Type:          batchv1.JobFailureTarget,
				Status:        corev1.ConditionTrue,
				Reason:        "BackoffLimitExceeded",
				LastProbeTime: metav1.Time{Time: probe},
			}}
		})))

		require.NotNil(t, change)
		assert.Equal(t, contracts.JobRetrying, change.OldStatus)
		assert.Equal(t, contracts.JobFailed, change.NewStatus)
		assert.Equal(t, "BackoffLimitExceeded", change.NewReason)
		assert.Equal(t, probe.Unix(), change.FinishedAt.Unix())
		assert.Equal(t, int32(2), change.FailedCount)
	})

	t.Run("failed without terminal condition uses verdict time", func(t *testing.T) {
		// The worst case: k8s gave neither Failed nor FailureTarget (Failed is derived from the counter).
		// The completion time must be here too: the result is recorded once.
		pub := &mockPublisher{}
		e := NewEngine(pub, nil)

		job := testJob("j", func(j *batchv1.Job) {
			j.Status = batchv1.JobStatus{
				StartTime: &metav1.Time{Time: time.Now().Add(-30 * time.Second)},
				Failed:    1,
			}
		})

		before := time.Now()
		change := e.Observe(jobObs("dispatcher/j", "add", job))

		require.NotNil(t, change)
		assert.Equal(t, contracts.JobFailed, change.NewStatus)
		assert.WithinDuration(t, before, change.FinishedAt, time.Second)
	})

	t.Run("failed infra uses verdict time", func(t *testing.T) {
		pub := &mockPublisher{}
		e := NewEngine(pub, nil)

		job := testJob("j", func(j *batchv1.Job) {
			j.Status = batchv1.JobStatus{
				StartTime: &metav1.Time{Time: time.Now().Add(-2 * time.Minute)},
				// Active without Ready — k8s has not started the pod yet: GetJobStatus returns Created
				Active: 1,
			}
		})

		require.NotNil(t, e.Observe(jobObs("dispatcher/j", "add", job)))

		before := time.Now()
		change := e.Observe(Observation{
			Key:            "dispatcher/j",
			Source:         SourceWatchdog,
			EventType:      "update",
			Name:           "j",
			TaskID:         "task-1",
			JobType:        "test-action",
			StartTime:      job.Status.StartTime.Time,
			ProposedStatus: contracts.JobFailedInfra,
			ProposedReason: "NoPodCreated",
			Job:            job,
		})

		require.NotNil(t, change)
		assert.Equal(t, contracts.JobFailedInfra, change.NewStatus)
		// An infra failure has no k8s completion condition: the verdict moment is the completion time
		assert.WithinDuration(t, before, change.FinishedAt, time.Second)
		assert.Positive(t, change.Duration)
	})

	t.Run("non-terminal status keeps finishedAt empty", func(t *testing.T) {
		pub := &mockPublisher{}
		e := NewEngine(pub, nil)

		change := e.Observe(jobObs("dispatcher/j", "add", testJob("j", nil)))

		require.NotNil(t, change)
		assert.Equal(t, contracts.JobCreated, change.NewStatus)
		assert.True(t, change.FinishedAt.IsZero())
	})
}

// TestEngine_FailedInfraIsAbsorbing checks that the infra outcome is not moved by external
// observations: a pod might have appeared at the verdict moment, but the result for the IS is already recorded.
func TestEngine_FailedInfraIsAbsorbing(t *testing.T) {
	e := NewEngine(nil, nil)

	job := testJob("j", func(j *batchv1.Job) {
		j.Status = batchv1.JobStatus{
			StartTime: &metav1.Time{Time: time.Now().Add(-time.Minute)},
			// Active without Ready — the pod has not started yet: GetJobStatus returns Created
			Active: 1,
		}
	})

	e.Observe(jobObs("dispatcher/j", "add", job))
	e.Observe(Observation{
		Key:            "dispatcher/j",
		Source:         SourceWatchdog,
		EventType:      "update",
		Name:           "j",
		TaskID:         "task-1",
		JobType:        "test-action",
		ProposedStatus: contracts.JobFailedInfra,
		ProposedReason: "Unschedulable",
		Job:            job,
	})

	change := e.Observe(Observation{
		Key:       "dispatcher/j",
		Source:    SourcePod,
		EventType: "update",
		Name:      "j",
		TaskID:    "task-1",
		JobType:   "test-action",
		Pod:       &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning}},
	})

	assert.Nil(t, change, "an external observation must not move the infra outcome")

	state, known := e.Get("dispatcher/j")
	require.True(t, known)
	assert.Equal(t, contracts.JobFailedInfra, state)
}

// TestEngine_Reason checks the reason of the current status: finalizeFailedCreate uses it
// to preserve the FailedCreate category (ServiceAccountNotFound etc.) in the infra outcome.
func TestEngine_Reason(t *testing.T) {
	e := NewEngine(nil, nil)

	e.Observe(jobObs("dispatcher/j", "add", testJob("j", nil)))

	reason, known := e.Reason("dispatcher/j")
	assert.True(t, known)
	assert.Empty(t, reason, "Created has no reason")

	e.Observe(Observation{
		Key:       "dispatcher/j",
		Source:    SourceEvent,
		EventType: "update",
		Name:      "j",
		TaskID:    "task-1",
		JobType:   "test-action",
		Event: &corev1.Event{
			Reason:         "FailedCreate",
			Message:        `pods "j-" is forbidden: error looking up service account dispatcher/missing: serviceaccounts "missing" not found`,
			InvolvedObject: corev1.ObjectReference{Kind: "Job", Name: "j"},
		},
	})

	reason, known = e.Reason("dispatcher/j")
	assert.True(t, known)
	assert.Equal(t, "ServiceAccountNotFound", reason)

	_, known = e.Reason("dispatcher/unknown")
	assert.False(t, known)
}

// TestEngine_ReasonForJobFailures checks that the Job failure reason is kept in the engine cache:
// GET /api/v1/jobs/{id} reads it (the reason field in JobResponse), not only the Hub event.
func TestEngine_ReasonForJobFailures(t *testing.T) {
	t.Run("failed keeps condition reason", func(t *testing.T) {
		e := NewEngine(nil, nil)

		e.Observe(jobObs("dispatcher/j", "add", failedJob("j", 3)))

		reason, known := e.Reason("dispatcher/j")
		require.True(t, known)
		assert.Equal(t, "BackoffLimitExceeded", reason)
	})

	t.Run("deadline keeps condition reason", func(t *testing.T) {
		e := NewEngine(nil, nil)

		job := testJob("j", func(j *batchv1.Job) {
			j.Status = batchv1.JobStatus{
				StartTime: &metav1.Time{Time: time.Now().Add(-time.Minute)},
				Failed:    1,
				Conditions: []batchv1.JobCondition{{
					Type:   batchv1.JobFailed,
					Status: corev1.ConditionTrue,
					Reason: "DeadlineExceeded",
				}},
			}
		})

		e.Observe(jobObs("dispatcher/j", "add", job))

		reason, _ := e.Reason("dispatcher/j")
		assert.Equal(t, "DeadlineExceeded", reason)
	})

	t.Run("healthy status has no reason", func(t *testing.T) {
		e := NewEngine(nil, nil)

		e.Observe(jobObs("dispatcher/j", "add", testJob("j", nil)))

		reason, known := e.Reason("dispatcher/j")
		require.True(t, known)
		assert.Empty(t, reason)
	})
}

// TestEngine_LateJobUpdateAfterFailedInfraIsQuiet checks a late Job update event
// after the watchdog verdict (annotation patch) does not change the status and does not log WARN
// "Rejected job status transition".
func TestEngine_LateJobUpdateAfterFailedInfraIsQuiet(t *testing.T) {
	logger := newRecordingLogger()
	e := NewEngine(&mockPublisher{}, logger)

	started := time.Now().Add(-2 * time.Minute)
	job := testJob("j", func(j *batchv1.Job) {
		j.Status = batchv1.JobStatus{
			StartTime: &metav1.Time{Time: started},
			Active:    1,
		}
	})

	require.NotNil(t, e.Observe(jobObs("dispatcher/j", "add", job)))
	require.NotNil(t, e.Observe(Observation{
		Key:            "dispatcher/j",
		Source:         SourceWatchdog,
		EventType:      "update",
		Name:           "j",
		TaskID:         "task-1",
		JobType:        "test-action",
		ProposedStatus: contracts.JobFailedInfra,
		ProposedReason: "ServiceAccountNotFound",
		Job:            job,
	}))

	// A late update: k8s does not know about FailedInfra, so GetJobStatus proposes Running
	lateJob := testJob("j", func(j *batchv1.Job) {
		j.Status = batchv1.JobStatus{StartTime: &metav1.Time{Time: started}}
	})

	assert.Nil(t, e.Observe(jobObs("dispatcher/j", "update", lateJob)), "a late event does not change the status")

	state, known := e.Get("dispatcher/j")
	require.True(t, known)
	assert.Equal(t, contracts.JobFailedInfra, state)

	_, warned := logger.findLevel("warn", "Rejected job status transition - keeping old status")
	assert.False(t, warned, "a late event must not produce a WARN")
}

// TestEngine_TerminalStatusFillsAttempts checks that the engine itself counts the attempt number:
// it is the only one that has both the Job and the finality decision. The event consumer
// (ActionExecution) only saves the ready value.
func TestEngine_TerminalStatusFillsAttempts(t *testing.T) {
	t.Run("failed: the failed pod is not counted yet", func(t *testing.T) {
		probe := time.Now().Add(-time.Minute)
		job := testJob("j", func(j *batchv1.Job) {
			j.Status = batchv1.JobStatus{
				StartTime: &metav1.Time{Time: probe.Add(-time.Minute)},
				Failed:    2,
				Conditions: []batchv1.JobCondition{{
					Type:          batchv1.JobFailureTarget,
					Status:        corev1.ConditionTrue,
					Reason:        "BackoffLimitExceeded",
					LastProbeTime: metav1.Time{Time: probe},
				}},
				UncountedTerminatedPods: &batchv1.UncountedTerminatedPods{Failed: []types.UID{"pod-3"}},
			}
		})

		change := NewEngine(&mockPublisher{}, nil).Observe(jobObs("dispatcher/j", "add", job))

		require.NotNil(t, change)
		assert.Equal(t, contracts.JobFailed, change.NewStatus)
		assert.Equal(t, int32(3), change.Attempts)
	})

	t.Run("failed: immediate failure", func(t *testing.T) {
		job := testJob("j", func(j *batchv1.Job) {
			j.Status = batchv1.JobStatus{
				StartTime: &metav1.Time{Time: time.Now().Add(-time.Minute)},
				Conditions: []batchv1.JobCondition{{
					Type:   batchv1.JobFailed,
					Status: corev1.ConditionTrue,
					Reason: "BackoffLimitExceeded",
				}},
				UncountedTerminatedPods: &batchv1.UncountedTerminatedPods{Failed: []types.UID{"pod-1"}},
			}
		})

		change := NewEngine(&mockPublisher{}, nil).Observe(jobObs("dispatcher/j", "add", job))

		require.NotNil(t, change)
		assert.Equal(t, int32(1), change.Attempts)
	})

	t.Run("succeeded: the successful attempt after failures", func(t *testing.T) {
		completed := time.Now().Add(-time.Minute)
		job := testJob("j", func(j *batchv1.Job) {
			j.Status = batchv1.JobStatus{
				StartTime:      &metav1.Time{Time: completed.Add(-time.Minute)},
				CompletionTime: &metav1.Time{Time: completed},
				Failed:         2,
				Succeeded:      1,
				Conditions: []batchv1.JobCondition{{
					Type:   batchv1.JobComplete,
					Status: corev1.ConditionTrue,
				}},
			}
		})

		change := NewEngine(&mockPublisher{}, nil).Observe(jobObs("dispatcher/j", "add", job))

		require.NotNil(t, change)
		assert.Equal(t, contracts.JobSucceeded, change.NewStatus)
		assert.Equal(t, int32(3), change.Attempts)
	})
}
