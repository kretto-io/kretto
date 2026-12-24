package controller

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_k8s "github.com/kretto-io/kretto/internal/testutil/k8s"
)

// workloadSnapshotStub is a test ResourceSnapshot: returns the given objects and sync flag.
type workloadSnapshotStub struct {
	jobs   []*batchv1.Job
	pods   []*corev1.Pod
	synced bool
}

func (s *workloadSnapshotStub) JobsSnapshot() ([]*batchv1.Job, bool) { return s.jobs, s.synced }

func (s *workloadSnapshotStub) PodsSnapshot() ([]*corev1.Pod, bool) { return s.pods, s.synced }

// TestWorkloadMetricsCollector_Collect_Snapshot checks the workload snapshot: pods by action and
// pod phase, Jobs by action and state (Active/Suspended/Complete/Failed; deleting Jobs are not
// counted). Dashboard tiles read these gauges, so a wrong mapping shows a wrong cluster picture.
func TestWorkloadMetricsCollector_Collect_Snapshot(t *testing.T) {
	started := metav1.NewTime(time.Now().Add(-time.Minute))

	collector := NewWorkloadMetricsCollector(
		&workloadSnapshotStub{jobs: workloadTestJobs(started), pods: workloadTestPods(), synced: true},
	)

	families := gatherWorkload(t, collector)

	value, ok := workloadMetricValue(t, families, "kretto_pods", map[string]string{"action": "a-on", "phase": "Pending"})
	require.True(t, ok)
	assert.Equal(t, 2.0, value)

	value, ok = workloadMetricValue(t, families, "kretto_pods", map[string]string{"action": "a-off", "phase": string(corev1.PodUnknown)})
	require.True(t, ok, "pod with empty phase is reported as Unknown")
	assert.Equal(t, 1.0, value)

	for state, want := range map[string]float64{"Active": 2, "Suspended": 1, "Complete": 1, "Failed": 1} {
		value, ok = workloadMetricValue(t, families, "kretto_jobs", map[string]string{"action": "a-on", "state": state})
		require.True(t, ok, "job state %s must be present in the snapshot", state)
		assert.Equal(t, want, value, "job state %s", state)
	}

	assert.False(t, workloadHasFamily(families, "kretto_actions"), "Actions are emitted by their own collector")
}

// TestWorkloadMetricsCollector_Collect_UnsyncedSnapshot checks the "no series = no data"
// contract: while the pod/Job watch caches are not synced their series are not emitted (no fake
// zeros), so the dashboard shows gaps instead of misleading values.
func TestWorkloadMetricsCollector_Collect_UnsyncedSnapshot(t *testing.T) {
	collector := NewWorkloadMetricsCollector(&workloadSnapshotStub{synced: false})

	families := gatherWorkload(t, collector)

	for _, name := range []string{
		"kretto_pods", "kretto_jobs", "kretto_jobs_waiting",
	} {
		assert.False(t, workloadHasFamily(families, name), "unsynced cache must not emit %s", name)
	}
}

// workloadTestJobs builds snapshot Jobs: Active (Running and retry window), Suspended, Complete,
// Failed and a deleting one (not counted in the state metric).
func workloadTestJobs(started metav1.Time) []*batchv1.Job {
	return []*batchv1.Job{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "j-running", Labels: map[string]string{"job_type": "a-on"}},
			Status:     batchv1.JobStatus{StartTime: &started, Active: 1, Ready: ptr.To[int32](1)},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "j-retry", Labels: map[string]string{"job_type": "a-on"}},
			Spec:       batchv1.JobSpec{BackoffLimit: ptr.To[int32](2)},
			Status:     batchv1.JobStatus{StartTime: &started, Failed: 1},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "j-suspended", Labels: map[string]string{"job_type": "a-on"}},
			Status: batchv1.JobStatus{
				StartTime:  &started,
				Conditions: []batchv1.JobCondition{{Type: batchv1.JobSuspended, Status: corev1.ConditionTrue}},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "j-complete", Labels: map[string]string{"job_type": "a-on"}},
			Status: batchv1.JobStatus{
				StartTime:  &started,
				Succeeded:  1,
				Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "j-failed", Labels: map[string]string{"job_type": "a-on"}},
			Spec:       batchv1.JobSpec{BackoffLimit: ptr.To(int32(0))},
			Status: batchv1.JobStatus{
				StartTime:  &started,
				Failed:     1,
				Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "j-deleting",
				Labels:            map[string]string{"job_type": "a-on"},
				DeletionTimestamp: &started,
			},
		},
	}
}

// workloadTestPods builds snapshot pods: Pending/Running/Succeeded and a pod with an empty phase (Unknown).
func workloadTestPods() []*corev1.Pod {
	return []*corev1.Pod{
		{ObjectMeta: metav1.ObjectMeta{Name: "p1", Labels: map[string]string{"job_type": "a-on"}}, Status: corev1.PodStatus{Phase: corev1.PodPending}},
		{ObjectMeta: metav1.ObjectMeta{Name: "p2", Labels: map[string]string{"job_type": "a-on"}}, Status: corev1.PodStatus{Phase: corev1.PodPending}},
		{ObjectMeta: metav1.ObjectMeta{Name: "p3", Labels: map[string]string{"job_type": "a-on"}}, Status: corev1.PodStatus{Phase: corev1.PodRunning}},
		{ObjectMeta: metav1.ObjectMeta{Name: "p4", Labels: map[string]string{"job_type": "a-off"}}, Status: corev1.PodStatus{Phase: corev1.PodSucceeded}},
		{ObjectMeta: metav1.ObjectMeta{Name: "p5", Labels: map[string]string{"job_type": "a-off"}}},
	}
}

// gatherWorkload collects the collector into an isolated registry and returns metric families.
func gatherWorkload(t *testing.T, collector prometheus.Collector) []*dto.MetricFamily {
	t.Helper()

	reg := prometheus.NewRegistry()
	require.NoError(t, reg.Register(collector))

	families, err := reg.Gather()
	require.NoError(t, err)

	return families
}

// workloadMetricValue looks up a gauge value by metric family name and expected labels.
func workloadMetricValue(t *testing.T, families []*dto.MetricFamily, name string, labels map[string]string) (float64, bool) {
	t.Helper()

	for _, family := range families {
		if family.GetName() != name {
			continue
		}

		for _, metric := range family.GetMetric() {
			matched := true

			for key, want := range labels {
				found := false

				for _, pair := range metric.GetLabel() {
					if pair.GetName() == key && pair.GetValue() == want {
						found = true

						break
					}
				}

				if !found {
					matched = false

					break
				}
			}

			if matched {
				return metric.GetGauge().GetValue(), true
			}
		}
	}

	return 0, false
}

// workloadHasFamily reports whether the collected families contain the given metric name.
func workloadHasFamily(families []*dto.MetricFamily, name string) bool {
	for _, family := range families {
		if family.GetName() == name {
			return true
		}
	}

	return false
}

// newStateTestJob creates a Job with the given status mutation for the Jobs state gauges.
func newStateTestJob(name, action string, mutate func(job *batchv1.Job)) *batchv1.Job {
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: conf.Config.Kubernetes.Namespace,
			Labels: map[string]string{
				"owner":    "kretto",
				"job_type": action,
			},
		},
	}

	if mutate != nil {
		mutate(job)
	}

	return job
}

// newStateTestPod creates a Job pod with the given phase and optional waiting reason.
func newStateTestPod(name, action, jobName string, phase corev1.PodPhase, waitingReason string) *corev1.Pod {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: conf.Config.Kubernetes.Namespace,
			Labels: map[string]string{
				"owner":    "kretto",
				"job_type": action,
			},
			OwnerReferences: []metav1.OwnerReference{
				{APIVersion: "batch/v1", Kind: "Job", Name: jobName},
			},
		},
		Status: corev1.PodStatus{Phase: phase},
	}

	if waitingReason != "" {
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{
			{Name: "main", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: waitingReason}}},
		}
	}

	return pod
}

// TestWorkloadMetricsCollector_JobsStateSnapshot checks the job state snapshot:
//   - kretto_jobs{state} reports Jobs by action and state (Active, Suspended, Complete, Failed);
//   - kretto_jobs_waiting counts Jobs with a waiting pod, reason taken from the pod state;
//   - Running pods do not count as waiting.
//
// Route: fake Jobs/Pods -> WorkloadMetricsCollector.Collect -> exposition
func TestWorkloadMetricsCollector_JobsStateSnapshot(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()

	k8s := testutil_k8s.NewTestK8s(t)
	clientset := k8s.Client

	t.Cleanup(func() {
		k8s.Cleanup()
		config.Cleanup()
	})

	started := metav1.NewTime(time.Now().Add(-time.Minute))

	jobs := []*batchv1.Job{
		// alpha: active (Running) + active (created, no StartTime yet)
		newStateTestJob("job-alpha-running", "alpha", func(job *batchv1.Job) {
			job.Status.StartTime = &started
			job.Status.Active = 1
			job.Status.Ready = ptr.To[int32](1)
		}),
		newStateTestJob("job-alpha-created", "alpha", nil),
		// beta: active
		newStateTestJob("job-beta-running", "beta", func(job *batchv1.Job) {
			job.Status.StartTime = &started
			job.Status.Active = 1
			job.Status.Ready = ptr.To[int32](1)
		}),
		// gamma: terminal — not active, counted as Complete
		newStateTestJob("job-gamma-succeeded", "gamma", func(job *batchv1.Job) {
			job.Status.StartTime = &started
			job.Status.Conditions = []batchv1.JobCondition{
				{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
			}
		}),
		// delta: suspended — not active
		newStateTestJob("job-delta-suspended", "delta", func(job *batchv1.Job) {
			job.Status.Conditions = []batchv1.JobCondition{
				{Type: batchv1.JobSuspended, Status: corev1.ConditionTrue},
			}
		}),
	}

	for _, job := range jobs {
		_, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), job, metav1.CreateOptions{})
		require.NoError(t, err)
	}

	pods := []*corev1.Pod{
		newStateTestPod("pod-alpha", "alpha", "job-alpha-running", corev1.PodPending, "ContainerCreating"),
		newStateTestPod("pod-beta", "beta", "job-beta-running", corev1.PodPending, "ImagePullBackOff"),
		newStateTestPod("pod-gamma", "gamma", "job-gamma-succeeded", corev1.PodRunning, ""),
	}

	for _, pod := range pods {
		_, err := clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).Create(context.Background(), pod, metav1.CreateOptions{})
		require.NoError(t, err)
	}

	collector := NewWorkloadMetricsCollector(newClientsetSnapshot(clientset))

	expected := `
# HELP kretto_jobs Number of Jobs by action and state (Active, Suspended, Complete, Failed)
# TYPE kretto_jobs gauge
kretto_jobs{action="alpha",state="Active"} 2
kretto_jobs{action="beta",state="Active"} 1
kretto_jobs{action="delta",state="Suspended"} 1
kretto_jobs{action="gamma",state="Complete"} 1
# HELP kretto_jobs_waiting Number of jobs whose pod has not started yet by action and reason (subset of kretto_jobs{state="Active"})
# TYPE kretto_jobs_waiting gauge
kretto_jobs_waiting{action="alpha",reason="ContainerCreating"} 1
kretto_jobs_waiting{action="beta",reason="ImagePullBackOff"} 1
# HELP kretto_pods Number of Job pods by action and pod phase
# TYPE kretto_pods gauge
kretto_pods{action="alpha",phase="Pending"} 1
kretto_pods{action="beta",phase="Pending"} 1
kretto_pods{action="gamma",phase="Running"} 1
`

	require.NoError(t, promtest.CollectAndCompare(collector, strings.NewReader(expected)))
}

// TestWorkloadMetricsCollector_WaitingCountedByJob checks that waiting is counted per Job, not
// per pod: two retry pods of one Job produce one waiting entry, and the reason comes from the
// pod state. Expects kretto_jobs_waiting{action,reason} == 1.
func TestWorkloadMetricsCollector_WaitingCountedByJob(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()

	k8s := testutil_k8s.NewTestK8s(t)
	clientset := k8s.Client

	t.Cleanup(func() {
		k8s.Cleanup()
		config.Cleanup()
	})

	job := newStateTestJob("job-video", "video", func(job *batchv1.Job) {
		job.Status.StartTime = &metav1.Time{Time: time.Now().Add(-time.Minute)}
		job.Status.Active = 1
		job.Status.Ready = ptr.To(int32(1))
	})

	_, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), job, metav1.CreateOptions{})
	require.NoError(t, err)

	for _, name := range []string{"pod-video-1", "pod-video-2"} {
		pod := newStateTestPod(name, "video", "job-video", corev1.PodPending, "ContainerCreating")

		_, err := clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).Create(context.Background(), pod, metav1.CreateOptions{})
		require.NoError(t, err)
	}

	collector := NewWorkloadMetricsCollector(newClientsetSnapshot(clientset))

	expected := `
# HELP kretto_jobs Number of Jobs by action and state (Active, Suspended, Complete, Failed)
# TYPE kretto_jobs gauge
kretto_jobs{action="video",state="Active"} 1
# HELP kretto_jobs_waiting Number of jobs whose pod has not started yet by action and reason (subset of kretto_jobs{state="Active"})
# TYPE kretto_jobs_waiting gauge
kretto_jobs_waiting{action="video",reason="ContainerCreating"} 1
# HELP kretto_pods Number of Job pods by action and pod phase
# TYPE kretto_pods gauge
kretto_pods{action="video",phase="Pending"} 2
`

	require.NoError(t, promtest.CollectAndCompare(collector, strings.NewReader(expected)))
}

// TestWorkloadMetricsCollector_JobsSurvivePodsSnapshotFailure checks that when the pod snapshot
// is unavailable, the Job snapshot still emits job metrics while pod-derived series are omitted
// (no stale snapshot, no fake zeros).
//
// Route: Collect (ok) -> pods LIST error -> Collect -> Job gauges present, pods/waiting absent
func TestWorkloadMetricsCollector_JobsSurvivePodsSnapshotFailure(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()

	k8s := testutil_k8s.NewTestK8s(t)
	clientset := k8s.Client

	t.Cleanup(func() {
		k8s.Cleanup()
		config.Cleanup()
	})

	job := newStateTestJob("job-alpha", "alpha", func(job *batchv1.Job) {
		job.Status.StartTime = &metav1.Time{Time: time.Now().Add(-time.Minute)}
		job.Status.Active = 1
		job.Status.Ready = ptr.To(int32(1))
	})

	_, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), job, metav1.CreateOptions{})
	require.NoError(t, err)

	collector := NewWorkloadMetricsCollector(newClientsetSnapshot(clientset))

	require.Equal(t, 1, promtest.CollectAndCount(collector, "kretto_jobs"))

	// Break reading pods: the snapshot source reports "not available"
	clientset.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom")
	})

	assert.Equal(t, 1, promtest.CollectAndCount(collector, "kretto_jobs"), "Job state gauge must not disappear on a pods failure")
	assert.Equal(t, 0, promtest.CollectAndCount(collector, "kretto_jobs_waiting"), "waiting requires the pod snapshot")
	assert.Equal(t, 0, promtest.CollectAndCount(collector, "kretto_pods"), "pods metric requires the pod snapshot")
}

// TestWorkloadMetricsCollector_WaitingExcludesJobWithRunningPod checks the refined waiting rule:
// if a Job already has a Running pod (retry after a failure), it is not counted as waiting —
// otherwise "waiting" would show Jobs that are already running.
//
// Route: Job with Running and Pending pods -> kretto_jobs_waiting empty, kretto_jobs{state="Active"} == 1
func TestWorkloadMetricsCollector_WaitingExcludesJobWithRunningPod(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()

	k8s := testutil_k8s.NewTestK8s(t)
	clientset := k8s.Client

	t.Cleanup(func() {
		k8s.Cleanup()
		config.Cleanup()
	})

	job := newStateTestJob("job-video", "video", func(job *batchv1.Job) {
		job.Status.StartTime = &metav1.Time{Time: time.Now().Add(-time.Minute)}
		job.Status.Active = 1
		job.Status.Ready = ptr.To(int32(1))
	})

	_, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), job, metav1.CreateOptions{})
	require.NoError(t, err)

	pods := []*corev1.Pod{
		newStateTestPod("pod-video-running", "video", "job-video", corev1.PodRunning, ""),
		newStateTestPod("pod-video-retry", "video", "job-video", corev1.PodPending, "ContainerCreating"),
	}

	for _, pod := range pods {
		_, err = clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).Create(context.Background(), pod, metav1.CreateOptions{})
		require.NoError(t, err)
	}

	collector := NewWorkloadMetricsCollector(newClientsetSnapshot(clientset))

	families := gatherWorkload(t, collector)

	value, ok := workloadMetricValue(t, families, "kretto_jobs", map[string]string{"action": "video", "state": "Active"})
	require.True(t, ok, "unfinished Job must be present as state=Active")
	assert.Equal(t, 1.0, value)
	assert.False(t, workloadHasFamily(families, "kretto_jobs_waiting"), "a running pod means the Job is not waiting")
}

// TestWorkloadMetricsCollector_WaitingExcludesTerminalJob checks that a stuck Pending pod of a
// terminal Job is not counted as waiting: waiting is a subset of active.
//
// Route: terminal Job with a stuck Pending pod -> kretto_jobs_waiting empty
func TestWorkloadMetricsCollector_WaitingExcludesTerminalJob(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()

	k8s := testutil_k8s.NewTestK8s(t)
	clientset := k8s.Client

	t.Cleanup(func() {
		k8s.Cleanup()
		config.Cleanup()
	})

	job := newStateTestJob("job-done", "video", func(job *batchv1.Job) {
		job.Status.StartTime = &metav1.Time{Time: time.Now().Add(-time.Minute)}
		job.Status.CompletionTime = &metav1.Time{Time: time.Now()}
		job.Status.Conditions = []batchv1.JobCondition{
			{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
		}
	})

	_, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), job, metav1.CreateOptions{})
	require.NoError(t, err)

	pod := newStateTestPod("pod-done", "video", "job-done", corev1.PodPending, "ContainerCreating")

	_, err = clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).Create(context.Background(), pod, metav1.CreateOptions{})
	require.NoError(t, err)

	collector := NewWorkloadMetricsCollector(newClientsetSnapshot(clientset))

	families := gatherWorkload(t, collector)

	value, ok := workloadMetricValue(t, families, "kretto_jobs", map[string]string{"action": "video", "state": "Complete"})
	require.True(t, ok, "terminal Job must be present as state=Complete")
	assert.Equal(t, 1.0, value)
	assert.False(t, workloadHasFamily(families, "kretto_jobs_waiting"), "terminal Job is not counted as waiting")
}

// TestWorkloadMetricsCollector_RetryWindowCountedActive — A+ guard (H3a measurement): a Job in
// the retry window (failed > 0, active = 0, budget not exhausted) is still an unfinished
// execution and must stay in kretto_jobs{state="Active"}. Before the fix it dropped out of
// the gauge for the whole retry window.
func TestWorkloadMetricsCollector_RetryWindowCountedActive(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()

	k8s := testutil_k8s.NewTestK8s(t)
	clientset := k8s.Client

	t.Cleanup(func() {
		k8s.Cleanup()
		config.Cleanup()
	})

	started := metav1.NewTime(time.Now().Add(-time.Minute))

	retrying := newStateTestJob("job-epsilon-retrying", "epsilon", func(job *batchv1.Job) {
		job.Spec.BackoffLimit = ptr.To(int32(2))
		job.Status.StartTime = &started
		job.Status.Failed = 1
	})

	_, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), retrying, metav1.CreateOptions{})
	require.NoError(t, err)

	collector := NewWorkloadMetricsCollector(newClientsetSnapshot(clientset))

	expected := `
# HELP kretto_jobs Number of Jobs by action and state (Active, Suspended, Complete, Failed)
# TYPE kretto_jobs gauge
kretto_jobs{action="epsilon",state="Active"} 1
`

	require.NoError(t, promtest.CollectAndCompare(collector, strings.NewReader(expected), "kretto_jobs"))
}
