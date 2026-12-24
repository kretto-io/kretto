package controller

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_k8s "github.com/kretto-io/kretto/internal/testutil/k8s"
)

// newCollectorTestCronJob creates a kretto CronJob (owner=kretto) for the collector check.
func newCollectorTestCronJob(name, action string, mutate func(cronJob *batchv1.CronJob)) *batchv1.CronJob {
	cronJob := &batchv1.CronJob{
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
		mutate(cronJob)
	}

	return cronJob
}

// setupCronJobCollectorTest creates a fake cluster and a CronJob metrics collector.
func setupCronJobCollectorTest(t *testing.T) (*CronJobMetricsCollector, *fake.Clientset) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()

	k8s := testutil_k8s.NewTestK8s(t)
	clientset := k8s.Client

	t.Cleanup(func() {
		k8s.Cleanup()
		config.Cleanup()
	})

	return NewCronJobMetricsCollector(context.Background(), cronJobListClient{clientset: clientset}, testutil.NewTestLogger(t)), clientset
}

// TestCronJobMetricsCollector_Snapshot checks the CronJob state snapshot:
//   - kretto_cronjob_status — exactly one series per CronJob (active | suspended from spec.suspend);
//   - kretto_cronjob_active_jobs — the number of active Jobs from the CronJob object itself;
//   - kretto_cronjob_last_success_timestamp_seconds / kretto_cronjob_last_schedule_timestamp_seconds.
//
// Route: fake CronJobs -> CronJobMetricsCollector.Collect -> exposition
func TestCronJobMetricsCollector_Snapshot(t *testing.T) {
	collector, clientset := setupCronJobCollectorTest(t)

	lastSuccessAt := time.Unix(1758300000, 0)
	lastScheduleAt := time.Unix(1758300060, 0)

	cronJobs := []*batchv1.CronJob{
		// alpha: active, has an active Job and both timestamps
		newCollectorTestCronJob("cronjob-alpha", "alpha", func(cronJob *batchv1.CronJob) {
			cronJob.Spec.Suspend = ptr.To(false)
			cronJob.Status.Active = []corev1.ObjectReference{{Name: "job-alpha-1"}}
			cronJob.Status.LastSuccessfulTime = &metav1.Time{Time: lastSuccessAt}
			cronJob.Status.LastScheduleTime = &metav1.Time{Time: lastScheduleAt}
		}),
		// beta: suspended, no active Jobs and no timestamps
		newCollectorTestCronJob("cronjob-beta", "beta", func(cronJob *batchv1.CronJob) {
			cronJob.Spec.Suspend = ptr.To(true)
		}),
	}

	for _, cronJob := range cronJobs {
		_, err := clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), cronJob, metav1.CreateOptions{})
		require.NoError(t, err)
	}

	expected := `
# HELP kretto_cronjob_status CronJob state by name and action (1 for the current state, active or suspended)
# TYPE kretto_cronjob_status gauge
kretto_cronjob_status{action="alpha",name="cronjob-alpha",status="active"} 1
kretto_cronjob_status{action="beta",name="cronjob-beta",status="suspended"} 1
# HELP kretto_cronjob_active_jobs Number of currently active jobs per cronjob (from cronjob status)
# TYPE kretto_cronjob_active_jobs gauge
kretto_cronjob_active_jobs{action="alpha",name="cronjob-alpha"} 1
kretto_cronjob_active_jobs{action="beta",name="cronjob-beta"} 0
# HELP kretto_cronjob_last_success_timestamp_seconds Unix timestamp of last successful execution
# TYPE kretto_cronjob_last_success_timestamp_seconds gauge
kretto_cronjob_last_success_timestamp_seconds{action="alpha",name="cronjob-alpha"} 1758300000
# HELP kretto_cronjob_last_schedule_timestamp_seconds Unix timestamp of last scheduled execution
# TYPE kretto_cronjob_last_schedule_timestamp_seconds gauge
kretto_cronjob_last_schedule_timestamp_seconds{action="alpha",name="cronjob-alpha"} 1758300060
`

	require.NoError(t, promtest.CollectAndCompare(collector, strings.NewReader(expected)))
}

// TestCronJobMetricsCollector_SuspendedHasSingleStatusSeries checks that a suspended
// CronJob has exactly one status series (suspended) — the former push variant with DeletePartialMatch is no longer needed.
//
// Route: spec.suspend=true -> Collect -> one kretto_cronjob_status series with status="suspended"
func TestCronJobMetricsCollector_SuspendedHasSingleStatusSeries(t *testing.T) {
	collector, clientset := setupCronJobCollectorTest(t)

	cronJob := newCollectorTestCronJob("cronjob-alpha", "alpha", func(cronJob *batchv1.CronJob) {
		cronJob.Spec.Suspend = ptr.To(true)
	})

	_, err := clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), cronJob, metav1.CreateOptions{})
	require.NoError(t, err)

	require.Equal(t, 1, promtest.CollectAndCount(collector, "kretto_cronjob_status"), "a CronJob must have exactly one status series")

	expected := `
# HELP kretto_cronjob_status CronJob state by name and action (1 for the current state, active or suspended)
# TYPE kretto_cronjob_status gauge
kretto_cronjob_status{action="alpha",name="cronjob-alpha",status="suspended"} 1
`

	require.NoError(t, promtest.CollectAndCompare(collector, strings.NewReader(expected), "kretto_cronjob_status"))
}

// TestCronJobMetricsCollector_NoLastTimesWhenUnset checks that with empty
// LastSuccessfulTime/LastScheduleTime the corresponding series are not emitted,
// while the status and the number of active Jobs are always counted.
//
// Route: CronJob without timestamps -> Collect -> no kretto_cronjob_last_* series; kretto_cronjob_status and kretto_cronjob_active_jobs present
func TestCronJobMetricsCollector_NoLastTimesWhenUnset(t *testing.T) {
	collector, clientset := setupCronJobCollectorTest(t)

	cronJob := newCollectorTestCronJob("cronjob-alpha", "alpha", nil)

	_, err := clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), cronJob, metav1.CreateOptions{})
	require.NoError(t, err)

	require.Equal(t, 0, promtest.CollectAndCount(collector, "kretto_cronjob_last_success_timestamp_seconds"), "without LastSuccessfulTime the series is not emitted")
	require.Equal(t, 0, promtest.CollectAndCount(collector, "kretto_cronjob_last_schedule_timestamp_seconds"), "without LastScheduleTime the series is not emitted")
	require.Equal(t, 1, promtest.CollectAndCount(collector, "kretto_cronjob_status"))
	require.Equal(t, 1, promtest.CollectAndCount(collector, "kretto_cronjob_active_jobs"))
}

// TestCronJobMetricsCollector_ListErrorEmitsNothing checks that on a LIST error no metrics
// are emitted (no false zeros go out), and the error is not cached — the next scrape repeats the request.
//
// Route: LIST (error) -> Collect = 0 metrics -> LIST (ok) -> Collect = metrics
func TestCronJobMetricsCollector_ListErrorEmitsNothing(t *testing.T) {
	collector, clientset := setupCronJobCollectorTest(t)

	_, err := clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Create(
		context.Background(), newCollectorTestCronJob("cronjob-alpha", "alpha", nil), metav1.CreateOptions{},
	)
	require.NoError(t, err)

	var listCalls int32

	clientset.PrependReactor("list", "cronjobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		if atomic.AddInt32(&listCalls, 1) == 1 {
			return true, nil, errors.New("boom")
		}

		return false, nil, nil
	})

	require.Equal(t, 0, promtest.CollectAndCount(collector), "on a LIST error no metrics are emitted")
	require.Equal(t, 1, promtest.CollectAndCount(collector, "kretto_cronjob_status"), "the error is not cached — the next scrape reads the data")
	require.Equal(t, int32(2), atomic.LoadInt32(&listCalls))
}
