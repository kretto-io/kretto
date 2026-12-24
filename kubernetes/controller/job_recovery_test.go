package controller

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_k8s "github.com/kretto-io/kretto/internal/testutil/k8s"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/system/files"
	"github.com/kretto-io/kretto/system/observability"
)

// Characterization tests of catch-up in the Job controller at startup.
// They pin the EXPECTED behavior: a job that finished before the service started
// must be processed by its actual state. Before the fix such jobs were skipped in AddFunc
// (job.CreationTimestamp.Before(startTime)) — the tests failed, confirming the bug.

// setupJobCatchUpController creates a Job BEFORE the job controller starts and starts the controller.
func setupJobCatchUpController(t *testing.T, job *batchv1.Job) (*testutil_k8s.MockJobHandler, context.CancelFunc) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())

	config := testutil.NewTestConfig(t)
	config.Setup()

	fm := files.NewFileManager()
	tracingService, err := observability.NewTracingService(context.Background(), fm, testutil.NewTestLogger(t), observability.NewMetricsManager())
	require.NoError(t, err)

	k8s := testutil_k8s.NewTestK8s(t)
	clientset := k8s.Client

	job.Namespace = conf.Config.Kubernetes.Namespace
	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), job, metav1.CreateOptions{})
	require.NoError(t, err)

	startTime := time.Now()
	mockHandler := testutil_k8s.NewMockJobHandler()
	controllerJobs := newJobEventHandlerTest(t, clientset, mockHandler, startTime, tracingService)

	jobReady := make(chan error, 1)
	runStopped := make(chan struct{})

	go func() {
		defer close(runStopped)

		controllerJobs.run(ctx, jobReady)
	}()

	select {
	case err := <-jobReady:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for job controller to be ready")
	}

	t.Cleanup(func() {
		cancel()

		// Wait for run to return before cleaning up the config: otherwise the worker manages to read
		// the zeroed conf.Config and the test fails from a race rather than the behavior under test.
		<-runStopped

		mockHandler.Cleanup()
		k8s.Cleanup()
		config.Cleanup()
	})

	return mockHandler, cancel
}

// TestControllerJob_CatchUpSucceededJobOnStartup checks that a job successfully
// finished before the service start emits a Succeeded event.
func TestControllerJob_CatchUpSucceededJobOnStartup(t *testing.T) {
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "test-job-completed",
			CreationTimestamp: metav1.NewTime(time.Now().Add(-1 * time.Hour)),
			Labels: map[string]string{
				"job_type": "test",
			},
		},
		Status: batchv1.JobStatus{
			StartTime:      &metav1.Time{Time: time.Now().Add(-10 * time.Minute)},
			CompletionTime: &metav1.Time{Time: time.Now().Add(-1 * time.Minute)},
			Succeeded:      1,
			Conditions: []batchv1.JobCondition{
				{
					Type:   batchv1.JobComplete,
					Status: corev1.ConditionTrue,
				},
			},
		},
	}

	handler, _ := setupJobCatchUpController(t, job)

	select {
	case change := <-handler.Changes:
		assert.Equal(t, kube.JobSucceeded, change.NewStatus)
		assert.Equal(t, "add", change.EventType)

	case <-time.After(2 * time.Second):
		t.Fatal("expected a JobSucceeded event for a job that finished before the service start")
	}
}

// TestControllerJob_CatchUpFailedJobOnStartup checks that a job that failed
// before the service start emits a Failed event.
func TestControllerJob_CatchUpFailedJobOnStartup(t *testing.T) {
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "test-job-failed",
			CreationTimestamp: metav1.NewTime(time.Now().Add(-1 * time.Hour)),
			Labels: map[string]string{
				"job_type": "test",
			},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit: ptr.To[int32](0),
		},
		Status: batchv1.JobStatus{
			StartTime: &metav1.Time{Time: time.Now().Add(-10 * time.Minute)},
			Failed:    1,
			Conditions: []batchv1.JobCondition{
				{
					Type:   batchv1.JobFailed,
					Status: corev1.ConditionTrue,
				},
			},
		},
	}

	handler, _ := setupJobCatchUpController(t, job)

	select {
	case change := <-handler.Changes:
		assert.Equal(t, kube.JobFailed, change.NewStatus)
		assert.Equal(t, "add", change.EventType)

	case <-time.After(2 * time.Second):
		t.Fatal("expected a JobFailed event for a job that finished before the service start")
	}
}

// TestControllerJob_CatchUpRunningJobOnStartup checks that a job started
// before the service start is correctly recorded as Running.
func TestControllerJob_CatchUpRunningJobOnStartup(t *testing.T) {
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "test-job-running",
			CreationTimestamp: metav1.NewTime(time.Now().Add(-30 * time.Minute)),
			Labels: map[string]string{
				"job_type": "test",
			},
		},
		Status: batchv1.JobStatus{
			StartTime: &metav1.Time{Time: time.Now().Add(-5 * time.Minute)},
			Active:    1,
			Ready:     ptr.To[int32](1),
		},
	}

	handler, _ := setupJobCatchUpController(t, job)

	select {
	case change := <-handler.Changes:
		assert.Equal(t, kube.JobRunning, change.NewStatus)
		assert.Equal(t, "add", change.EventType)

	case <-time.After(2 * time.Second):
		t.Fatal("expected a JobRunning event for a job started before the service start")
	}
}
