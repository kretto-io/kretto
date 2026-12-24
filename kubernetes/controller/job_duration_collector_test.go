package controller

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/system/ttlmap"
)

// TestJobDurationCollector_Collect_WithRunningJobs checks that the collector gathers metrics from k8s
// only for active jobs (Running, and in the retry window of a Failed one).
// Expects 2 metrics for job1 and job2. job3 without the owner label is ignored
func TestJobDurationCollector_Collect_WithRunningJobs(t *testing.T) {
	now := time.Now()
	startTime := metav1.NewTime(now.Add(-5 * time.Minute))

	_, _, _, _, _, clientset, cancel := setupTestController(t, startTime.Time)
	defer cancel()

	ctx := context.Background()

	job1 := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "job1",
			Labels: map[string]string{
				"owner":    "kretto",
				"job_type": "action1",
			},
			CreationTimestamp: startTime,
			ResourceVersion:   "1",
		},
	}

	job1Created, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(ctx, job1, metav1.CreateOptions{})
	require.NoError(t, err)

	job1Created.ObjectMeta.ResourceVersion = "2"
	job1Created.Status = batchv1.JobStatus{
		StartTime: &startTime,
		Active:    1,
		Ready:     ptr.To[int32](1),
	}
	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), job1Created, metav1.UpdateOptions{})
	require.NoError(t, err)

	job2 := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "job2",
			Labels: map[string]string{
				"owner":    "kretto",
				"job_type": "action2",
			},
			CreationTimestamp: startTime,
			ResourceVersion:   "1",
		},
	}

	job2Created, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(ctx, job2, metav1.CreateOptions{})
	require.NoError(t, err)

	job2Created.ObjectMeta.ResourceVersion = "2"
	job2Created.Status = batchv1.JobStatus{
		StartTime: &startTime,
		Active:    1,
		Ready:     ptr.To[int32](1),
	}
	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), job2Created, metav1.UpdateOptions{})
	require.NoError(t, err)

	job3 := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "job3",
			Labels: map[string]string{
				"job_type": "action1",
			},
			CreationTimestamp: startTime,
			ResourceVersion:   "1",
		},
	}

	job3Created, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(ctx, job3, metav1.CreateOptions{})
	require.NoError(t, err)

	job1Created.ObjectMeta.ResourceVersion = "2"
	job1Created.Status = batchv1.JobStatus{
		StartTime: &startTime,
		Active:    1,
	}
	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), job3Created, metav1.UpdateOptions{})
	require.NoError(t, err)

	collector := NewJobDurationCollector(ctx, newClientsetSnapshot(clientset), testutil.NewTestLogger(t))

	ch := make(chan prometheus.Metric, 10)
	collector.Collect(ch)
	close(ch)

	metrics := make([]prometheus.Metric, 0)
	for metric := range ch {
		metrics = append(metrics, metric)
	}

	// Expect 2 metrics (job1 and job2)
	assert.Len(t, metrics, 2)

	// Check the metric values
	for _, metric := range metrics {
		var pb dto.Metric
		err := metric.Write(&pb)
		require.NoError(t, err)

		// Check that the duration is about 300 seconds
		assert.InDelta(t, 300.0, *pb.Gauge.Value, 2.0)

		// Check the labels
		labels := make(map[string]string)
		for _, label := range pb.Label {
			labels[*label.Name] = *label.Value
		}

		assert.Contains(t, []string{"job1", "job2"}, labels["job_name"])
		assert.Contains(t, []string{"action1", "action2"}, labels["action"])
	}
}

// TestJobDurationCollector_WithNonRunningJobs checks that the collector does not gather metrics from k8s
// for completed or failed jobs. Such jobs must get into metrics only via HandleJobEvent
// Expects the job with Failed status to be absent from the metrics
func TestJobDurationCollector_WithNonRunningJobs(t *testing.T) {
	now := time.Now()
	startTime := metav1.NewTime(now.Add(-5 * time.Minute))

	_, _, _, _, _, clientset, cancel := setupTestController(t, startTime.Time)
	defer cancel()

	ctx := context.Background()

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "completed-job",
			Labels: map[string]string{
				"owner":    "kretto",
				"job_type": "action1",
			},
			CreationTimestamp: startTime,
			ResourceVersion:   "1",
		},
	}

	jobCreated, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(ctx, job, metav1.CreateOptions{})
	require.NoError(t, err)

	jobCreated.ObjectMeta.ResourceVersion = "2"
	jobCreated.Status = batchv1.JobStatus{
		StartTime: &startTime,
		Active:    0,
		Failed:    1,
	}
	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), jobCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	collector := NewJobDurationCollector(ctx, newClientsetSnapshot(clientset), testutil.NewTestLogger(t))

	ch := make(chan prometheus.Metric, 10)
	collector.Collect(ch)
	close(ch)

	metrics := make([]prometheus.Metric, 0)
	for metric := range ch {
		metrics = append(metrics, metric)
	}

	assert.Empty(t, metrics)
}

// TestJobDurationCollector_HandleJobEvent checks that when a job completion event is received
// via HandleJobEvent, the job info is correctly stored in the internal completedJobs store.
// Expects 1 entry in the store
func TestJobDurationCollector_HandleJobEvent(t *testing.T) {
	_, _, _, _, _, clientset, cancel := setupTestController(t, time.Now())
	defer cancel()

	ctx := context.Background()

	collector := NewJobDurationCollector(ctx, newClientsetSnapshot(clientset), testutil.NewTestLogger(t))

	collector.HandleJobEvent(&contracts.JobStatusChange{
		Name:       "test-job1",
		JobType:    "action1",
		Duration:   15 * time.Second,
		NewStatus:  kube.JobFailed,
		FailedPods: 1, BackoffLimit: 0,
	})

	// Verify that the job was added to the store
	assert.Equal(t, 1, collector.completedJobs.Len())

	completed, exists := collector.completedJobs.Get("test-job1")
	assert.True(t, exists)
	assert.Equal(t, "action1", completed.action)
	assert.InDelta(t, 15.0, completed.duration, 0.1)
}

// TestJobDurationCollector_Collect_WithCompletedJobs checks that completed jobs stored
// via HandleJobEvent are correctly exported to Prometheus metrics.
// Expects 2 jobs with values of 10 and 20 seconds respectively
func TestJobDurationCollector_Collect_WithCompletedJobs(t *testing.T) {
	_, _, _, _, _, clientset, cancel := setupTestController(t, time.Now())
	defer cancel()

	ctx := context.Background()

	collector := NewJobDurationCollector(ctx, newClientsetSnapshot(clientset), testutil.NewTestLogger(t))

	// Add a completed job to the store
	collector.HandleJobEvent(&contracts.JobStatusChange{
		Name:       "completed-job1",
		JobType:    "action1",
		Duration:   10 * time.Second,
		NewStatus:  kube.JobFailed,
		FailedPods: 1, BackoffLimit: 0,
	})

	// Add a completed job to the store
	collector.HandleJobEvent(&contracts.JobStatusChange{
		Name:       "completed-job2",
		JobType:    "action2",
		Duration:   20 * time.Second,
		NewStatus:  kube.JobFailed,
		FailedPods: 1, BackoffLimit: 0,
	})

	// Verify that the jobs were added to the store
	assert.Equal(t, 2, collector.completedJobs.Len())

	ch := make(chan prometheus.Metric, 10)
	collector.Collect(ch)
	close(ch)

	metrics := make([]prometheus.Metric, 0)
	for metric := range ch {
		metrics = append(metrics, metric)
	}

	// Check that completed jobs got into the metrics
	foundJob1, foundJob2 := false, false

	for _, metric := range metrics {
		var pb dto.Metric
		err := metric.Write(&pb)
		require.NoError(t, err)

		// Check the labels
		labels := make(map[string]string)
		for _, label := range pb.Label {
			labels[*label.Name] = *label.Value
		}

		if labels["job_name"] == "completed-job1" {
			foundJob1 = true
			assert.Equal(t, "action1", labels["action"])
			assert.InDelta(t, 10.0, *pb.Gauge.Value, 0.1)
		}

		if labels["job_name"] == "completed-job2" {
			foundJob2 = true
			assert.Equal(t, "action2", labels["action"])
			assert.InDelta(t, 20.0, *pb.Gauge.Value, 0.1)
		}
	}

	assert.True(t, foundJob1)
	assert.True(t, foundJob2)
}

// collectorClock — a controlled clock: the collector TTL tests do not depend on the wall clock.
type collectorClock struct {
	now time.Time
}

func (c *collectorClock) Now() time.Time { return c.now }

func (c *collectorClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

// TestJobDurationCollector_ExpiresCompletedJobs checks that only expired
// entries expire: a fresh one stays, an expired one disappears (ttlmap sets the boundaries).
//
// Route: HandleJobEvent(job1) -> +30s -> HandleJobEvent(job2) -> +40s -> Len(1), job2 is alive
func TestJobDurationCollector_ExpiresCompletedJobs(t *testing.T) {
	_, _, _, _, _, clientset, cancel := setupTestController(t, time.Now())
	defer cancel()

	ctx := context.Background()

	collector := NewJobDurationCollector(ctx, newClientsetSnapshot(clientset), testutil.NewTestLogger(t))

	clock := &collectorClock{now: time.Now()}
	collector.completedJobs = ttlmap.New[string, completedJobInfo](ttlmap.Options[string, completedJobInfo]{
		TTL: time.Minute,
		Now: clock.Now,
	})

	collector.HandleJobEvent(&contracts.JobStatusChange{
		Name:       "job1",
		JobType:    "action1",
		Duration:   5 * time.Second,
		NewStatus:  kube.JobFailed,
		FailedPods: 1, BackoffLimit: 0,
	})

	clock.Advance(30 * time.Second)

	collector.HandleJobEvent(&contracts.JobStatusChange{
		Name:       "job2",
		JobType:    "action2",
		Duration:   10 * time.Second,
		NewStatus:  kube.JobFailed,
		FailedPods: 1, BackoffLimit: 0,
	})

	clock.Advance(40 * time.Second) // job1 is expired (70s), job2 is alive (40s)

	assert.Equal(t, 1, collector.completedJobs.Len())

	_, exists := collector.completedJobs.Get("job2")
	assert.True(t, exists, "a fresh entry must stay")

	_, exists = collector.completedJobs.Get("job1")
	assert.False(t, exists, "an expired entry must disappear")
}

// TestJobDurationCollector_Collect_WithExpiredJobs checks that Jobs with an expired TTL
// do not get into the metrics: Collect purges the collection during the walk (Range).
//
// Route: TTL 100ms -> Advance(1s) -> Collect -> no metrics, Len(0)
func TestJobDurationCollector_Collect_WithExpiredJobs(t *testing.T) {
	_, _, _, _, _, clientset, cancel := setupTestController(t, time.Now())
	defer cancel()

	ctx := context.Background()

	collector := NewJobDurationCollector(ctx, newClientsetSnapshot(clientset), testutil.NewTestLogger(t))

	clock := &collectorClock{now: time.Now()}
	collector.completedJobs = ttlmap.New[string, completedJobInfo](ttlmap.Options[string, completedJobInfo]{
		TTL: 100 * time.Millisecond,
		Now: clock.Now,
	})

	collector.HandleJobEvent(&contracts.JobStatusChange{
		Name:       "expired-job",
		JobType:    "action1",
		Duration:   10 * time.Second,
		NewStatus:  kube.JobFailed,
		FailedPods: 1, BackoffLimit: 0,
	})

	assert.Equal(t, 1, collector.completedJobs.Len())

	clock.Advance(time.Second)

	ch := make(chan prometheus.Metric, 10)
	collector.Collect(ch)
	close(ch)

	metrics := make([]prometheus.Metric, 0)
	for metric := range ch {
		metrics = append(metrics, metric)
	}

	assert.Empty(t, metrics, "an expired job must not get into the metrics")
	assert.Equal(t, 0, collector.completedJobs.Len(), "Collect must purge the expired entries")
}

// TestJobDurationCollector_HandleJobEvent_Guards checks the HandleJobEvent filters:
// add-type events and non-terminal statuses are ignored, and a zero duration does not overwrite
// the already recorded completion duration.
//
// Route: HandleJobEvent(add | non-terminal | zero-duration) -> completedJobs does not change
func TestJobDurationCollector_HandleJobEvent_Guards(t *testing.T) {
	_, _, _, _, _, clientset, cancel := setupTestController(t, time.Now())
	defer cancel()

	ctx := context.Background()

	collector := NewJobDurationCollector(ctx, newClientsetSnapshot(clientset), testutil.NewTestLogger(t))

	// An add event must not be recorded even if the status is terminal
	collector.HandleJobEvent(&contracts.JobStatusChange{
		EventType: "add",
		Name:      "job-add",
		JobType:   "action1",
		Duration:  15 * time.Second,
		NewStatus: kube.JobSucceeded,
	})
	assert.Equal(t, 0, collector.completedJobs.Len(), "an add event must not be recorded")

	// A non-terminal status must not be recorded
	collector.HandleJobEvent(&contracts.JobStatusChange{
		EventType: "update",
		Name:      "job-running",
		JobType:   "action1",
		Duration:  15 * time.Second,
		NewStatus: kube.JobRunning,
	})
	assert.Equal(t, 0, collector.completedJobs.Len(), "a non-terminal status must not be recorded")

	// A completed event with a duration is recorded
	collector.HandleJobEvent(&contracts.JobStatusChange{
		EventType: "update",
		Name:      "job-done",
		JobType:   "action1",
		Duration:  15 * time.Second,
		NewStatus: kube.JobSucceeded,
	})

	completed, exists := collector.completedJobs.Get("job-done")
	assert.True(t, exists, "a completed job must get into completedJobs")
	assert.InDelta(t, 15.0, completed.duration, 0.1)

	// A subsequent deletion with a zero duration must not overwrite the entry
	collector.HandleJobEvent(&contracts.JobStatusChange{
		EventType: "update",
		Name:      "job-done",
		JobType:   "action1",
		Duration:  0,
		NewStatus: kube.JobDeleted,
	})

	completed, exists = collector.completedJobs.Get("job-done")
	assert.True(t, exists, "the entry must not disappear")
	assert.InDelta(t, 15.0, completed.duration, 0.1, "a zero duration must not overwrite the entry")
}

// TestJobDurationCollector_AttemptFailedIsNotCompletion — guard: an attempt failure
// does not create a "completed" execution entry (before the fix the attempt duration was published as
// the completed Job duration and stayed in the output for another 10 minutes).
func TestJobDurationCollector_AttemptFailedIsNotCompletion(t *testing.T) {
	_, _, _, _, _, clientset, cancel := setupTestController(t, time.Now())
	defer cancel()

	ctx := context.Background()

	collector := NewJobDurationCollector(ctx, newClientsetSnapshot(clientset), testutil.NewTestLogger(t))

	collector.HandleJobEvent(&contracts.JobStatusChange{
		EventType:    "update",
		Name:         "job-attempt",
		JobType:      "action1",
		Duration:     15 * time.Second,
		NewStatus:    kube.JobFailed,
		FailedCount:  1,
		FailedPods:   1,
		BackoffLimit: 2,
	})
	assert.False(t, completedExists(collector, "job-attempt"), "a failed attempt is not a completed execution")

	collector.HandleJobEvent(&contracts.JobStatusChange{
		EventType:    "update",
		Name:         "job-attempt",
		JobType:      "action1",
		Duration:     45 * time.Second,
		NewStatus:    kube.JobFailed,
		FailedCount:  3,
		FailedPods:   3,
		BackoffLimit: 2,
	})
	assert.True(t, completedExists(collector, "job-attempt"), "the final failure is recorded")
}

// completedExists — the entry in completedJobs is checked via Get: it is a ttlmap.Map, not a map,
// so assert.Empty/assert.Len are not applicable to it
func completedExists(collector *JobDurationCollector, jobName string) bool {
	_, exists := collector.completedJobs.Get(jobName)

	return exists
}

// TestJobDurationCollector_Collect_DeduplicatesReusedJobName checks Job name reuse within the
// completedJobs TTL: a finished execution is still cached while a new Job with the same name is
// already running. Both Collect branches must not emit the same series twice — otherwise
// Registry.Gather() fails for the whole scrape (/metrics returns 500 and all service metrics go
// blind). Expects: Gather succeeds and exactly one series per job_name with the live Job value.
func TestJobDurationCollector_Collect_DeduplicatesReusedJobName(t *testing.T) {
	const jobName = "reused-job"

	now := time.Now()
	startTime := metav1.NewTime(now.Add(-5 * time.Minute))

	_, _, _, _, _, clientset, cancel := setupTestController(t, startTime.Time)
	defer cancel()

	ctx := context.Background()

	collector := NewJobDurationCollector(ctx, newClientsetSnapshot(clientset), testutil.NewTestLogger(t))

	// The previous execution with this name finished and stays in completedJobs until the TTL expires
	collector.HandleJobEvent(&contracts.JobStatusChange{
		EventType: contracts.EventTypeUpdate,
		Name:      jobName,
		JobType:   "action1",
		Duration:  15 * time.Second,
		NewStatus: kube.JobSucceeded,
	})

	// The name is reused: a new Job is already Running
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: jobName,
			Labels: map[string]string{
				kube.OwnerLabelKey: kube.OwnerLabelValue,
				"job_type":         "action1",
			},
			CreationTimestamp: startTime,
			ResourceVersion:   "1",
		},
	}

	jobCreated, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(ctx, job, metav1.CreateOptions{})
	require.NoError(t, err)

	jobCreated.ObjectMeta.ResourceVersion = "2"
	jobCreated.Status = batchv1.JobStatus{
		StartTime: &startTime,
		Active:    1,
		Ready:     ptr.To[int32](1),
	}
	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).UpdateStatus(ctx, jobCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	registry := prometheus.NewRegistry()
	collector.Register(registry)

	families, err := registry.Gather()
	require.NoError(t, err, "duplicate job_name series fails Gather entirely")

	var durationFamily *dto.MetricFamily
	for _, family := range families {
		if family.GetName() == "kretto_jobs_current_duration_seconds" {
			durationFamily = family
		}
	}

	require.NotNil(t, durationFamily)
	require.Len(t, durationFamily.Metric, 1, "exactly one series must be emitted per job_name")

	labels := make(map[string]string)
	for _, label := range durationFamily.Metric[0].Label {
		labels[label.GetName()] = label.GetValue()
	}

	assert.Equal(t, jobName, labels["job_name"])
	assert.Equal(t, "action1", labels["action"])
	assert.InDelta(t, 300.0, durationFamily.Metric[0].GetGauge().GetValue(), 2.0,
		"the live Job wins over the previous execution record")
	assert.False(t, completedExists(collector, jobName), "stale record of the previous execution is dropped")
}

// TestJobDurationCollector_Collect_KeepsRetryWindowSeries — guard: in the retry
// window the status is `Failed` but the execution continues, so the "current duration" keeps
// being published (before the fix the series disappeared for the whole window).
func TestJobDurationCollector_Collect_KeepsRetryWindowSeries(t *testing.T) {
	now := time.Now()
	startTime := metav1.NewTime(now.Add(-5 * time.Minute))

	_, _, _, _, _, clientset, cancel := setupTestController(t, startTime.Time)
	defer cancel()

	ctx := context.Background()

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "job-retry-window",
			Labels: map[string]string{
				kube.OwnerLabelKey: kube.OwnerLabelValue,
				"job_type":         "action1",
			},
			CreationTimestamp: startTime,
			ResourceVersion:   "1",
		},
		Spec: batchv1.JobSpec{BackoffLimit: ptr.To(int32(2))},
	}

	jobCreated, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(ctx, job, metav1.CreateOptions{})
	require.NoError(t, err)

	// Retry window: the attempt failed, the replacement pod is not created yet, the budget is not exhausted
	jobCreated.ObjectMeta.ResourceVersion = "2"
	jobCreated.Status = batchv1.JobStatus{StartTime: &startTime, Failed: 1, Active: 0}

	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).UpdateStatus(ctx, jobCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	// A suspended Job does not do work — there must be no series (otherwise the timer grows while paused)
	suspended := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "job-suspended",
			Labels: map[string]string{
				kube.OwnerLabelKey: kube.OwnerLabelValue,
				"job_type":         "action1",
			},
			CreationTimestamp: startTime,
			ResourceVersion:   "1",
		},
		Spec: batchv1.JobSpec{BackoffLimit: ptr.To(int32(2))},
	}
	suspended.Status = batchv1.JobStatus{
		StartTime:  &startTime,
		Conditions: []batchv1.JobCondition{{Type: batchv1.JobSuspended, Status: corev1.ConditionTrue}},
	}

	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(ctx, suspended, metav1.CreateOptions{})
	require.NoError(t, err)

	collector := NewJobDurationCollector(ctx, newClientsetSnapshot(clientset), testutil.NewTestLogger(t))

	ch := make(chan prometheus.Metric, 10)
	collector.Collect(ch)
	close(ch)

	metrics := make([]prometheus.Metric, 0)
	for metric := range ch {
		metrics = append(metrics, metric)
	}

	require.Len(t, metrics, 1, "only the execution in the retry window: a suspended Job does not do work")
	assert.False(t, completedExists(collector, "job-retry-window"), "there is no completion entry")
}
