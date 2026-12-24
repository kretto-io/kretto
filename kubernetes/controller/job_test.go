package controller

import (
	"context"
	"slices"
	"testing"
	"time"

	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientfeatures "k8s.io/client-go/features"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	statusengine "github.com/kretto-io/kretto/internal/statusengine"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_k8s "github.com/kretto-io/kretto/internal/testutil/k8s"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/system/files"
	"github.com/kretto-io/kretto/system/observability"
)

// Which status transition scenarios are tested:
// Created -> Pending -> PendingError -> FailedDeadline
// Created -> Pending -> Running -> Failed
// Created -> Pending -> Running -> Failed (1) -> Retrying -> Failed (2)
// Created -> Pending -> Running -> Succeeded -> DeletedTTL
// Created -> Pending -> Running -> Succeeded -> Deleted

func setupTestController(t *testing.T, timeStart time.Time) (*testutil.TestConfig, *controllerJob, *controllerPod, *testutil_k8s.MockJobHandler, *testutil_k8s.MockPodHandler, *fake.Clientset, context.CancelFunc) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())

	config := testutil.NewTestConfig(t)
	config.Setup()

	fm := files.NewFileManager()
	tracingService, err := observability.NewTracingService(context.Background(), fm, testutil.NewTestLogger(t), observability.NewMetricsManager())
	require.NoError(t, err)

	k8s := testutil_k8s.NewTestK8s(t)
	clientset := k8s.Client

	mockHandlerJobs := testutil_k8s.NewMockJobHandler()
	controllerJobs := newJobEventHandlerTest(t, clientset, mockHandlerJobs, timeStart, tracingService)

	mockHandlerPods := testutil_k8s.NewMockPodHandler()
	controllerPods := newPodEventHandlerTest(t, clientset, mockHandlerPods, controllerJobs.engine)

	jobReady := make(chan error, 1)
	podReady := make(chan error, 1)

	jobStopped := make(chan struct{})
	podStopped := make(chan struct{})

	go func() {
		defer close(jobStopped)

		controllerJobs.run(ctx, jobReady)
	}()

	go func() {
		defer close(podStopped)

		controllerPods.run(ctx, podReady)
	}()

	var initErrors []error
	remaining := 2

	for remaining > 0 {
		select {
		case err, ok := <-jobReady:
			if ok {
				if err != nil {
					initErrors = append(initErrors, err)
				}
				remaining--
				close(jobReady)
			}

		case err, ok := <-podReady:
			if ok {
				if err != nil {
					initErrors = append(initErrors, err)
				}
				remaining--
				close(podReady)
			}

		case <-time.After(5 * time.Second):
			t.Fatal("timeout waiting for controllers to initialize")
		}

	}
	require.Empty(t, initErrors, "controller initialization errors: %v", initErrors)

	time.Sleep(100 * time.Millisecond)

	t.Cleanup(func() {
		cancel()

		// Wait for both controllers to return before cleaning up the config: run returns
		// only when the worker is stopped, otherwise it reads the zeroed conf.Config
		// (DATA RACE under -race, flakes in a full run).
		<-jobStopped
		<-podStopped

		mockHandlerJobs.Cleanup()
		mockHandlerPods.Cleanup()
		k8s.Cleanup()

		config.Cleanup()
	})

	return config, controllerJobs, controllerPods, mockHandlerJobs, mockHandlerPods, clientset, cancel
}

func newJobEventHandlerTest(t *testing.T, clientset kubernetes.Interface, publisher statusengine.Publisher, timeStart time.Time, tracingService *observability.TracingService) *controllerJob {
	queue, informer := testutil_k8s.ComponentsJobEventHandlerTest(clientset, timeStart)

	engine := statusengine.NewEngine(publisher, testutil.NewTestLogger(t))

	return &controllerJob{
		clientset: clientset,
		queue:     queue,
		informer:  informer,
		engine:    engine,
		metrics:   observability.NewMetricsManager(),
		tracing:   observability.NewSpanHelper(tracingService, kubeJobComponentName, observability.TracingAlways),
		logger:    testutil.NewTestLogger(t),
	}
}

func newPodEventHandlerTest(t *testing.T, clientset kubernetes.Interface, handler podEventHandler, engine *statusengine.Engine) *controllerPod {
	queue, informer := testutil_k8s.ComponentsPodEventHandlerTest(clientset)

	return &controllerPod{
		clientset: clientset,
		queue:     queue,
		informer:  informer,
		handler:   handler,
		metrics:   observability.NewMetricsManager(),
		metadata:  newControllerMetadataPod(),
		engine:    engine,
		tracing:   observability.NewSpanHelper(nil, kubePodComponentName, observability.TracingNever),
		logger:    testutil.NewTestLogger(t),
	}
}

// TestControllerJob_FlowStartToPendingError checks the Job status transition chain
// Created -> Pending -> PendingError -> FailedDeadline
func TestControllerJob_FlowStartToPendingError(t *testing.T) {
	_, _, _, mockHandlerJobs, _, clientset, _ := setupTestController(t, time.Now())

	var actualValue float64
	metrics := testutil_observability.NewTestMetrics(t)
	handler := NewJobStatusMetricsHandler(metrics)

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job",
			Labels: map[string]string{
				"job_type": "test",
			},
			CreationTimestamp: metav1.Now(),
			ResourceVersion:   "1",
		},
		Status: batchv1.JobStatus{
			Active: 1,
		},
	}

	jobCreated, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), job, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobCreated, change.NewStatus)
		assert.Equal(t, "add", change.EventType)
		assert.Empty(t, change.NewReason)

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job-pod-1",
			Labels: map[string]string{
				"owner":    "kretto",
				"job_type": "test",
			},
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(job, batchv1.SchemeGroupVersion.WithKind("Job")),
			},
			ResourceVersion: "1",
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name: "test-pod",
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{
							Reason:  "ContainerCreating",
							Message: "",
						},
					},
				},
			},
		},
	}
	podCreated, err := clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).Create(context.Background(), pod, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobPending, change.NewStatus)
		assert.Equal(t, "update", change.EventType)
		assert.Empty(t, change.OldReason)
		assert.Equal(t, "ContainerCreating", change.NewReason)

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}

	podCreated.ObjectMeta.ResourceVersion = "2"
	podCreated.Status.ContainerStatuses = []corev1.ContainerStatus{
		{
			Name: "test-pod",
			State: corev1.ContainerState{
				Waiting: &corev1.ContainerStateWaiting{
					Reason:  "ImagePullBackOff",
					Message: "Image not found",
				},
			},
		},
	}

	_, err = clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), podCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobPendingError, change.NewStatus)
		assert.Equal(t, "update", change.EventType)
		assert.Equal(t, "ContainerCreating", change.OldReason)
		assert.Equal(t, "ImagePullBackOff", change.NewReason)

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}

	jobCreated.ObjectMeta.ResourceVersion = "2"
	jobCreated.Status = batchv1.JobStatus{
		Conditions: []batchv1.JobCondition{
			{
				Type:   batchv1.JobFailed,
				Status: corev1.ConditionTrue,
				Reason: "DeadlineExceeded",
			},
		},
		StartTime: &metav1.Time{
			Time: time.Now().Add(-2 * time.Second),
		},
	}

	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), jobCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobFailedDeadline, change.NewStatus)
		assert.Equal(t, "update", change.EventType)
		assert.Equal(t, "ImagePullBackOff", change.OldReason)
		assert.Equal(t, "DeadlineExceeded", change.NewReason)

		handler.HandleJobEvent(change)
		actualValue = promtest.ToFloat64(metrics.JobsFailed.WithLabelValues(change.JobType, change.NewReason))
		assert.Equal(t, actualValue, float64(1))

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}
}

// TestControllerJob_FlowStartToFailed checks the chain Created -> Pending -> Running -> Failed
func TestControllerJob_FlowStartToFailed(t *testing.T) {
	_, _, _, mockHandlerJobs, _, clientset, _ := setupTestController(t, time.Now())

	var actualValue float64
	metrics := testutil_observability.NewTestMetrics(t)
	handler := NewJobStatusMetricsHandler(metrics)

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job",
			Labels: map[string]string{
				"job_type": "test",
			},
			CreationTimestamp: metav1.Now(),
			ResourceVersion:   "1",
		},
		Status: batchv1.JobStatus{
			Active: 1,
		},
	}

	jobCreated, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), job, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobCreated, change.NewStatus)
		assert.Equal(t, "add", change.EventType)
		assert.Empty(t, change.OldReason)
		assert.Empty(t, change.NewReason)

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job-pod-1",
			Labels: map[string]string{
				"owner": "kretto",
			},
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(job, batchv1.SchemeGroupVersion.WithKind("Job")),
			},
			ResourceVersion: "1",
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name: "test-pod",
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{
							Reason:  "ContainerCreating",
							Message: "",
						},
					},
				},
			},
		},
	}
	podCreated, err := clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).Create(context.Background(), pod, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobPending, change.NewStatus)
		assert.Equal(t, "update", change.EventType)
		assert.Empty(t, change.OldReason)
		assert.Equal(t, "ContainerCreating", change.NewReason)

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}

	podCreated.ObjectMeta.ResourceVersion = "2"
	podCreated.Status.Phase = corev1.PodRunning
	podCreated.Status.ContainerStatuses = nil

	_, err = clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), podCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobRunning, change.NewStatus)
		assert.Equal(t, "update", change.EventType)
		assert.Equal(t, "ContainerCreating", change.OldReason)
		assert.Empty(t, change.NewReason)

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}

	jobCreated.ObjectMeta.ResourceVersion = "2"
	jobCreated.Status = batchv1.JobStatus{
		Conditions: []batchv1.JobCondition{
			{
				Type:   batchv1.JobFailed,
				Status: corev1.ConditionTrue,
			},
		},
		Failed: 1,
		StartTime: &metav1.Time{
			Time: time.Now().Add(-2 * time.Second),
		},
	}

	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), jobCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobFailed, change.NewStatus)
		assert.Equal(t, "update", change.EventType)
		assert.Empty(t, change.OldReason)
		assert.Empty(t, change.NewReason)

		handler.HandleJobEvent(change)
		actualValue = promtest.ToFloat64(metrics.JobsFailed.WithLabelValues(change.JobType, change.NewReason))
		assert.Equal(t, actualValue, float64(1))

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}
}

// TestControllerJob_RetryTracked checks retry with backoffLimit > 1.
// Route: Created -> Pending -> Running -> Failed(1) -> Retrying -> Failed(2)
func TestControllerJob_RetryTracked(t *testing.T) {
	_, _, _, mockHandlerJobs, _, clientset, _ := setupTestController(t, time.Now())

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job-retry",
			Labels: map[string]string{
				"job_type": "test",
				"job_id":   "retry-1",
			},
			CreationTimestamp: metav1.Now(),
			ResourceVersion:   "1",
		},
		Status: batchv1.JobStatus{
			Active: 1,
		},
	}

	jobCreated, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), job, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobCreated, change.NewStatus)
		assert.Equal(t, "add", change.EventType)

	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Created event")
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job-retry-pod-1",
			Labels: map[string]string{
				"owner":    "kretto",
				"job_type": "test",
				"job_id":   "retry-1",
			},
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(job, batchv1.SchemeGroupVersion.WithKind("Job")),
			},
			ResourceVersion: "1",
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name: "test-pod",
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{
							Reason: "ContainerCreating",
						},
					},
				},
			},
		},
	}
	podCreated, err := clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).Create(context.Background(), pod, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobPending, change.NewStatus)

	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Pending event")
	}

	podCreated.ObjectMeta.ResourceVersion = "2"
	podCreated.Status.Phase = corev1.PodRunning
	podCreated.Status.ContainerStatuses = nil

	_, err = clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), podCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobRunning, change.NewStatus)

	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Running event")
	}

	startTime := metav1.NewTime(time.Now().Add(-2 * time.Second))
	jobCreated.ObjectMeta.ResourceVersion = "2"
	jobCreated.Status = batchv1.JobStatus{
		Conditions: []batchv1.JobCondition{
			{
				Type:   batchv1.JobFailed,
				Status: corev1.ConditionTrue,
			},
		},
		StartTime: &startTime,
		Failed:    1,
	}

	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), jobCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobFailed, change.NewStatus)
		assert.Equal(t, "update", change.EventType)
		assert.Equal(t, int32(1), change.FailedCount)

	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for first Failed event")
	}

	jobUpdated, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Get(context.Background(), jobCreated.Name, metav1.GetOptions{})
	require.NoError(t, err)

	jobUpdated.ResourceVersion = "3"
	jobUpdated.Status = batchv1.JobStatus{
		Conditions: nil,
		StartTime:  &startTime,
		Active:     1,
		Failed:     1,
	}

	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Update(context.Background(), jobUpdated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobRetrying, change.NewStatus, "Retry with Active=1 should return Retrying")
		assert.Equal(t, kube.JobFailed, change.OldStatus)

	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Failed->Running event after retry")
	}

	jobUpdated, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Get(context.Background(), jobCreated.Name, metav1.GetOptions{})
	require.NoError(t, err)

	jobUpdated.ResourceVersion = "4"
	jobUpdated.Status = batchv1.JobStatus{
		Conditions: []batchv1.JobCondition{
			{
				Type:   batchv1.JobFailed,
				Status: corev1.ConditionTrue,
			},
		},
		StartTime: &startTime,
		Active:    0,
		Failed:    2,
	}

	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Update(context.Background(), jobUpdated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobFailed, change.NewStatus, "Second failure should return Failed")
		assert.Equal(t, kube.JobRetrying, change.OldStatus)

	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Running->Failed event (second failure)")
	}

	t.Log("PASS: all retry transitions are correctly tracked")
}

// TestControllerJob_DeleteHandledByFinalizer checks the Job lifecycle around the job-cleanup
// finalizer: a created Job gets the finalizer, a Job with DeletionTimestamp publishes the Deleted
// event, and the finalizer is removed only after that event.
func TestControllerJob_DeleteHandledByFinalizer(t *testing.T) {
	_, _, _, mockHandlerJobs, _, clientset, _ := setupTestController(t, time.Now())

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job-finalizer",
			Labels: map[string]string{
				"job_type": "test",
			},
			CreationTimestamp: metav1.Now(),
			ResourceVersion:   "1",
		},
		Status: batchv1.JobStatus{
			Active: 1,
		},
	}

	jobCreated, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), job, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobCreated, change.NewStatus)
		assert.Equal(t, "add", change.EventType)

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}

	// The finalizer is set in processItem AFTER publishing the change (engine.Observe),
	// so we wait for the patch instead of reading right after the event
	var finalizers []string

	require.Eventually(t, func() bool {
		jobAfterCreate, getErr := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Get(context.Background(), job.Name, metav1.GetOptions{})
		if getErr != nil {
			return false
		}

		finalizers = jobAfterCreate.Finalizers

		return slices.Contains(finalizers, jobFinalizer)
	}, 2*time.Second, 10*time.Millisecond, "finalizer should be added")

	assert.Contains(t, finalizers, jobFinalizer, "finalizer should be added")

	now := metav1.Now()
	jobCreated.DeletionTimestamp = &now
	jobCreated.ResourceVersion = "2"

	jobUpdated, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Update(context.Background(), jobCreated, metav1.UpdateOptions{})
	require.NoError(t, err)
	assert.NotNil(t, jobUpdated.DeletionTimestamp)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobDeleted, change.NewStatus)
		assert.Equal(t, "delete", change.EventType)

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}

	// removeFinalizer is also called AFTER publishing the change — wait for the patch
	require.Eventually(t, func() bool {
		jobAfterDelete, getErr := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Get(context.Background(), job.Name, metav1.GetOptions{})
		if getErr != nil {
			return false
		}

		finalizers = jobAfterDelete.Finalizers

		return !slices.Contains(finalizers, jobFinalizer)
	}, 2*time.Second, 10*time.Millisecond, "Finalizer should be removed")

	assert.NotContains(t, finalizers, jobFinalizer, "Finalizer should be removed")
}

// TestControllerJob_AddFinalizer checks that the job-cleanup finalizer is added only to a new
// Job (no StartTime) and not to a Job that already has a terminal status.
func TestControllerJob_AddFinalizer(t *testing.T) {
	_, _, _, _, _, clientset, _ := setupTestController(t, time.Now())

	jobExisting := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job-existing",
			Labels: map[string]string{
				"job_type": "test",
			},
			CreationTimestamp: metav1.Now(),
			ResourceVersion:   "1",
		},
		Status: batchv1.JobStatus{
			// StartTime is required: the Complete condition branch in GetJobStatus works only with it,
			// otherwise the job is treated as Created and the finalizer is added (as for a new job).
			StartTime: &metav1.Time{Time: time.Now().Add(-time.Minute)},
			Succeeded: 1,
			Conditions: []batchv1.JobCondition{
				{
					Type:   batchv1.JobComplete,
					Status: corev1.ConditionTrue,
				},
			},
		},
	}

	_, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), jobExisting, metav1.CreateOptions{})
	require.NoError(t, err)

	jobAfterCreate, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Get(context.Background(), jobExisting.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.NotContains(t, jobAfterCreate.Finalizers, jobFinalizer, "Finalizer should not be added for existing job")

	jobNew := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job-new",
			Labels: map[string]string{
				"job_type": "test",
			},
			CreationTimestamp: metav1.Now(),
			ResourceVersion:   "1",
		},
		Status: batchv1.JobStatus{
			StartTime: nil,
		},
	}

	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), jobNew, metav1.CreateOptions{})
	require.NoError(t, err)

	time.Sleep(100 * time.Millisecond)

	jobAfterCreate, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Get(context.Background(), jobNew.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Contains(t, jobAfterCreate.Finalizers, jobFinalizer, "Finalizer should be added for new job")
}

// TestControllerJob_FlowStartToDeletedTTL checks the chain Created -> Pending -> Running -> Succeeded -> DeletedTTL
func TestControllerJob_FlowStartToDeletedTTL(t *testing.T) {
	_, jobController, _, mockHandlerJobs, _, clientset, _ := setupTestController(t, time.Now())

	var actualValue float64
	metrics := testutil_observability.NewTestMetrics(t)
	handler := NewJobStatusMetricsHandler(metrics)

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job",
			Labels: map[string]string{
				"job_type": "test",
			},
			CreationTimestamp: metav1.Now(),
			ResourceVersion:   "1",
		},
		Status: batchv1.JobStatus{
			Active: 1,
		},
		Spec: batchv1.JobSpec{
			TTLSecondsAfterFinished: ptr.To(int32(10)),
		},
	}

	jobCreated, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), job, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobCreated, change.NewStatus)
		assert.Equal(t, "add", change.EventType)
		assert.Empty(t, change.OldReason)
		assert.Empty(t, change.NewReason)

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job-pod-1",
			Labels: map[string]string{
				"owner": "kretto",
			},
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(job, batchv1.SchemeGroupVersion.WithKind("Job")),
			},
			ResourceVersion: "1",
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name: "test-pod",
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{
							Reason:  "ContainerCreating",
							Message: "",
						},
					},
				},
			},
		},
	}
	podCreated, err := clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).Create(context.Background(), pod, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobPending, change.NewStatus)
		assert.Equal(t, "update", change.EventType)
		assert.Empty(t, change.OldReason)
		assert.Equal(t, "ContainerCreating", change.NewReason)

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}

	podCreated.ObjectMeta.ResourceVersion = "2"
	podCreated.Status.Phase = corev1.PodRunning
	podCreated.Status.ContainerStatuses = nil

	_, err = clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), podCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobRunning, change.NewStatus)
		assert.Equal(t, "update", change.EventType)
		assert.Equal(t, "ContainerCreating", change.OldReason)
		assert.Empty(t, change.NewReason)

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}

	jobCreated.ObjectMeta.ResourceVersion = "3"
	jobCreated.Status = batchv1.JobStatus{
		CompletionTime: &metav1.Time{
			Time: time.Now(),
		},
		StartTime: &metav1.Time{
			Time: time.Now().Add(-2 * time.Second),
		},
		Succeeded: 1,
		Conditions: []batchv1.JobCondition{
			{
				Type:   batchv1.JobComplete,
				Status: corev1.ConditionTrue,
			},
		},
	}

	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), jobCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobSucceeded, change.NewStatus)
		assert.Equal(t, "update", change.EventType)
		assert.Empty(t, change.OldReason)
		assert.Empty(t, change.NewReason)

		handler.HandleJobEvent(change)
		actualValue = promtest.ToFloat64(metrics.JobsSucceeded.WithLabelValues(change.JobType))
		assert.Equal(t, actualValue, float64(1))

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}

	jobCreated.ObjectMeta.ResourceVersion = "4"
	jobCreated.DeletionTimestamp = &metav1.Time{
		Time: time.Now().Add(time.Duration(*job.Spec.TTLSecondsAfterFinished) * time.Second),
	}

	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), jobCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	// DeletedTTL is not published to the Hub (parity with the former defaultJobHandler.OnStatusChange):
	// there must be no event, but the delete is handled — the entry left the engine cache.
	// Publishing in emit() happens before removing the entry, so the check is not racy.
	key := conf.Config.Kubernetes.Namespace + "/" + job.Name
	require.Eventually(t, func() bool {
		_, known := jobController.engine.Get(key)

		return !known
	}, 2*time.Second, 10*time.Millisecond, "the delete must be handled by the controller")

	select {
	case change := <-mockHandlerJobs.Changes:
		t.Fatalf("DeletedTTL must not be published to the Hub, got event: %s", change.NewStatus)

	default:
	}

	// The metrics did not change: the terminal Succeeded is already counted
	assert.Equal(t, float64(1), promtest.ToFloat64(metrics.JobsSucceeded.WithLabelValues("test")))
}

// TestControllerJob_OwnedByCronJob_PublishesAddOnce checks that for a Job
// created by a CronJob (trigger-by=schedule), the add event to the hub is published
// exactly once and with the correct Trigger.
func TestControllerJob_OwnedByCronJob_PublishesAddOnce(t *testing.T) {
	_, _, _, mockHandlerJobs, _, clientset, _ := setupTestController(t, time.Now())

	// Create a CronJob so the ownerReference is valid.
	cronJob := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cronjob-test",
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Spec: batchv1.CronJobSpec{
			Schedule: "*/5 * * * *",
			JobTemplate: batchv1.JobTemplateSpec{
				Spec: batchv1.JobSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							RestartPolicy: corev1.RestartPolicyNever,
							Containers: []corev1.Container{
								{
									Name:  "main",
									Image: "alpine:latest",
								},
							},
						},
					},
				},
			},
		},
	}

	createdCronJob, err := clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), cronJob, metav1.CreateOptions{})
	require.NoError(t, err)

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cronjob-owned-job",
			Namespace: conf.Config.Kubernetes.Namespace,
			Labels: map[string]string{
				"owner":      "kretto",
				"job_type":   "test",
				"trigger-by": contracts.TriggerSchedule,
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "batch/v1",
					Kind:       "CronJob",
					Name:       createdCronJob.Name,
					UID:        createdCronJob.UID,
				},
			},
			CreationTimestamp: metav1.Now(),
			ResourceVersion:   "1",
		},
		Status: batchv1.JobStatus{
			Active: 1,
		},
	}

	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), job, metav1.CreateOptions{})
	require.NoError(t, err)

	// Wait for the first add event.
	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, "add", change.EventType)
		assert.Equal(t, contracts.TriggerSchedule, change.Trigger)
		assert.Equal(t, kube.JobCreated, change.NewStatus)

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for add event")
	}

	// Make sure there are no repeated add events.
	addSeen := 1
	deadline := time.After(500 * time.Millisecond)
	for {
		select {
		case change := <-mockHandlerJobs.Changes:
			if change.EventType == "add" && change.NewStatus == kube.JobCreated {
				addSeen++
			}

			continue

		case <-deadline:
			assert.Equal(t, 1, addSeen, "the add event must be published exactly once")
			return
		}
	}
}

// TestControllerJob_FlowStartToDeleted checks the chain Created -> Pending -> Running -> Succeeded -> Deleted
func TestControllerJob_FlowStartToDeleted(t *testing.T) {
	_, _, _, mockHandlerJobs, _, clientset, _ := setupTestController(t, time.Now())

	var actualValue float64
	metrics := testutil_observability.NewTestMetrics(t)
	handler := NewJobStatusMetricsHandler(metrics)

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job",
			Labels: map[string]string{
				"job_type": "test",
			},
			CreationTimestamp: metav1.Now(),
			ResourceVersion:   "1",
		},
		Status: batchv1.JobStatus{
			Active: 1,
		},
		Spec: batchv1.JobSpec{
			TTLSecondsAfterFinished: ptr.To(int32(10)),
		},
	}

	jobCreated, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), job, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobCreated, change.NewStatus)
		assert.Equal(t, "add", change.EventType)
		assert.Empty(t, change.OldReason)
		assert.Empty(t, change.NewReason)

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job-pod-1",
			Labels: map[string]string{
				"owner": "kretto",
			},
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(job, batchv1.SchemeGroupVersion.WithKind("Job")),
			},
			ResourceVersion: "1",
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name: "test-pod",
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{
							Reason:  "ContainerCreating",
							Message: "",
						},
					},
				},
			},
		},
	}
	podCreated, err := clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).Create(context.Background(), pod, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobPending, change.NewStatus)
		assert.Equal(t, "update", change.EventType)
		assert.Empty(t, change.OldReason)
		assert.Equal(t, "ContainerCreating", change.NewReason)

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}

	podCreated.ObjectMeta.ResourceVersion = "2"
	podCreated.Status.Phase = corev1.PodRunning
	podCreated.Status.ContainerStatuses = nil

	_, err = clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), podCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobRunning, change.NewStatus)
		assert.Equal(t, "update", change.EventType)
		assert.Equal(t, "ContainerCreating", change.OldReason)
		assert.Empty(t, change.NewReason)

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}

	jobCreated.ObjectMeta.ResourceVersion = "3"
	jobCreated.Status = batchv1.JobStatus{
		CompletionTime: &metav1.Time{
			Time: time.Now(),
		},
		StartTime: &metav1.Time{
			Time: time.Now().Add(-2 * time.Second),
		},
		Succeeded: 1,
		Conditions: []batchv1.JobCondition{
			{
				Type:   batchv1.JobComplete,
				Status: corev1.ConditionTrue,
			},
		},
	}

	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), jobCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobSucceeded, change.NewStatus)
		assert.Equal(t, "update", change.EventType)
		assert.Empty(t, change.OldReason)
		assert.Empty(t, change.NewReason)

		handler.HandleJobEvent(change)
		actualValue = promtest.ToFloat64(metrics.JobsSucceeded.WithLabelValues(change.JobType))
		assert.Equal(t, actualValue, float64(1))

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}

	jobCreated.ObjectMeta.ResourceVersion = "4"
	jobCreated.DeletionTimestamp = &metav1.Time{
		Time: time.Now().Add(-1 * time.Second),
	}

	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), jobCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobDeleted, change.NewStatus)
		assert.Equal(t, "delete", change.EventType)
		assert.Empty(t, change.OldReason)
		assert.Empty(t, change.NewReason)

		handler.HandleJobEvent(change)
		actualValue = promtest.ToFloat64(metrics.JobsSucceeded.WithLabelValues(change.JobType))
		assert.Equal(t, actualValue, float64(1))

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}
}

// TestControllerJob_FlowStartToDeletedWithInit checks the chain Created -> Pending -> Running -> Succeeded -> Deleted
func TestControllerJob_FlowStartToDeletedWithInit(t *testing.T) {
	_, _, _, mockHandlerJobs, _, clientset, _ := setupTestController(t, time.Now())

	var actualValue float64
	metrics := testutil_observability.NewTestMetrics(t)
	handler := NewJobStatusMetricsHandler(metrics)

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job",
			Labels: map[string]string{
				"job_type": "test",
			},
			CreationTimestamp: metav1.Now(),
			ResourceVersion:   "1",
		},
		Status: batchv1.JobStatus{
			Active: 1,
		},
		Spec: batchv1.JobSpec{
			TTLSecondsAfterFinished: ptr.To(int32(10)),
		},
	}

	jobCreated, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), job, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobCreated, change.NewStatus)
		assert.Equal(t, "add", change.EventType)
		assert.Empty(t, change.OldReason)
		assert.Empty(t, change.NewReason)

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job-pod-1",
			Labels: map[string]string{
				"owner": "kretto",
			},
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(job, batchv1.SchemeGroupVersion.WithKind("Job")),
			},
			ResourceVersion: "1",
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name: "test-pod",
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{
							Reason:  "ContainerCreating",
							Message: "",
						},
					},
				},
			},
		},
	}
	podCreated, err := clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).Create(context.Background(), pod, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobPending, change.NewStatus)
		assert.Equal(t, "update", change.EventType)
		assert.Empty(t, change.OldReason)
		assert.Equal(t, "ContainerCreating", change.NewReason)

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}

	podCreated.ObjectMeta.ResourceVersion = "2"
	podCreated.Status.Phase = corev1.PodRunning
	podCreated.Status.ContainerStatuses = nil

	_, err = clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), podCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobRunning, change.NewStatus)
		assert.Equal(t, "update", change.EventType)
		assert.Equal(t, "ContainerCreating", change.OldReason)
		assert.Empty(t, change.NewReason)

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}

	jobCreated.ObjectMeta.ResourceVersion = "3"
	jobCreated.Status = batchv1.JobStatus{
		CompletionTime: &metav1.Time{
			Time: time.Now(),
		},
		StartTime: &metav1.Time{
			Time: time.Now().Add(-2 * time.Second),
		},
		Succeeded: 1,
		Conditions: []batchv1.JobCondition{
			{
				Type:   batchv1.JobComplete,
				Status: corev1.ConditionTrue,
			},
		},
	}

	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), jobCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobSucceeded, change.NewStatus)
		assert.Equal(t, "update", change.EventType)
		assert.Empty(t, change.OldReason)
		assert.Empty(t, change.NewReason)

		handler.HandleJobEvent(change)
		actualValue = promtest.ToFloat64(metrics.JobsSucceeded.WithLabelValues(change.JobType))
		assert.Equal(t, actualValue, float64(1))

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}

	jobCreated.ObjectMeta.ResourceVersion = "4"
	jobCreated.DeletionTimestamp = &metav1.Time{
		Time: time.Now().Add(-1 * time.Second),
	}

	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), jobCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobDeleted, change.NewStatus)
		assert.Equal(t, "delete", change.EventType)
		assert.Empty(t, change.OldReason)
		assert.Empty(t, change.NewReason)

		handler.HandleJobEvent(change)
		actualValue = promtest.ToFloat64(metrics.JobsSucceeded.WithLabelValues(change.JobType))
		assert.Equal(t, actualValue, float64(1))

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event")
	}
}

// TestControllerJob_RetryWithPodController checks the retry cycle: Failed->Retrying->Pending->Running.
func TestControllerJob_RetryWithPodController(t *testing.T) {
	_, _, _, mockHandlerJobs, _, clientset, _ := setupTestController(t, time.Now())

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job-rp", Labels: map[string]string{"job_type": "test", "job_id": "rp1"},
			CreationTimestamp: metav1.Now(), ResourceVersion: "1",
		},
		Spec:   batchv1.JobSpec{BackoffLimit: ptr.To(int32(2))},
		Status: batchv1.JobStatus{Active: 1},
	}
	jobCreated, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), job, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobCreated, c.NewStatus)
	case <-time.After(2 * time.Second):
		t.Fatal("timeout")
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job-rp-pod", Labels: map[string]string{"owner": "kretto", "job_type": "test", "job_id": "rp1"},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(job, batchv1.SchemeGroupVersion.WithKind("Job"))},
			ResourceVersion: "1",
		},
		Status: corev1.PodStatus{
			Phase:             corev1.PodPending,
			ContainerStatuses: []corev1.ContainerStatus{{Name: "p", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}}},
		},
	}
	podCreated, err := clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).Create(context.Background(), pod, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobPending, c.NewStatus)
	case <-time.After(2 * time.Second):
		t.Fatal("timeout")
	}

	podCreated.ObjectMeta.ResourceVersion = "2"
	podCreated.Status.Phase = corev1.PodRunning
	podCreated.Status.ContainerStatuses = nil
	_, err = clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), podCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobRunning, c.NewStatus)
	case <-time.After(2 * time.Second):
		t.Fatal("timeout")
	}

	startTime := metav1.NewTime(time.Now().Add(-2 * time.Second))
	jobCreated.ObjectMeta.ResourceVersion = "2"
	jobCreated.Status = batchv1.JobStatus{
		Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}},
		StartTime:  &startTime, Failed: 1,
	}
	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), jobCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobFailed, c.NewStatus)
	case <-time.After(2 * time.Second):
		t.Fatal("timeout")
	}

	jobUpdated, _ := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Get(context.Background(), jobCreated.Name, metav1.GetOptions{})
	jobUpdated.ResourceVersion = "3"
	jobUpdated.Status = batchv1.JobStatus{StartTime: &startTime, Active: 1, Failed: 1}
	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Update(context.Background(), jobUpdated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobRetrying, c.NewStatus, "Failed->Running with Active>0 should be Retrying")
	case <-time.After(2 * time.Second):
		t.Fatal("timeout")
	}

	pod2 := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-job-rp-pod2", Labels: map[string]string{"owner": "kretto", "job_type": "test", "job_id": "rp1"},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(job, batchv1.SchemeGroupVersion.WithKind("Job"))},
			ResourceVersion: "1",
		},
		Status: corev1.PodStatus{
			Phase:             corev1.PodPending,
			ContainerStatuses: []corev1.ContainerStatus{{Name: "p", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}}},
		},
	}
	pod2Created, err := clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).Create(context.Background(), pod2, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobPending, c.NewStatus, "New retry pod -> Pending")
	case <-time.After(2 * time.Second):
		t.Fatal("timeout")
	}

	pod2Created.ObjectMeta.ResourceVersion = "2"
	pod2Created.Status.Phase = corev1.PodRunning
	pod2Created.Status.ContainerStatuses = nil
	_, err = clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), pod2Created, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobRunning, c.NewStatus)
	case <-time.After(2 * time.Second):
		t.Fatal("timeout")
	}
}

// TestControllerJob_RetryWithInitContainer checks the retry for an init container:
// Created -> RunningInit -> FailedInit -> Retrying -> RunningInit -> FailedInit -> Failed.
func TestControllerJob_RetryWithInitContainer(t *testing.T) {
	_, _, _, mockHandlerJobs, _, clientset, _ := setupTestController(t, time.Now())

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "test-job-init-retry",
			Labels:            map[string]string{"job_type": "test", "job_id": "init-retry-1"},
			CreationTimestamp: metav1.Now(),
			ResourceVersion:   "1",
		},
		Spec:   batchv1.JobSpec{BackoffLimit: ptr.To(int32(1))},
		Status: batchv1.JobStatus{Active: 1},
	}
	jobCreated, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), job, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobCreated, c.NewStatus)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Created")
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "test-job-init-retry-pod-1",
			Labels: map[string]string{"owner": "kretto", "job_type": "test", "job_id": "init-retry-1"},
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(job, batchv1.SchemeGroupVersion.WithKind("Job")),
			},
			ResourceVersion: "1",
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			InitContainerStatuses: []corev1.ContainerStatus{
				{Name: "init-container", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Now()}}, Started: ptr.To(true)},
			},
		},
	}
	podCreated, err := clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).Create(context.Background(), pod, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobRunningInit, c.NewStatus)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for RunningInit")
	}

	podCreated.ObjectMeta.ResourceVersion = "2"
	podCreated.Status.InitContainerStatuses = []corev1.ContainerStatus{
		{Name: "init-container", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}}, Started: ptr.To(false)},
	}
	_, err = clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), podCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobFailedInit, c.NewStatus)
		assert.Equal(t, kube.JobRunningInit, c.OldStatus)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for FailedInit")
	}

	startTime := metav1.NewTime(time.Now().Add(-2 * time.Second))
	jobCreated.ObjectMeta.ResourceVersion = "2"
	jobCreated.Status = batchv1.JobStatus{
		StartTime: &startTime,
		Active:    1,
		Failed:    1,
	}
	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), jobCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobRetrying, c.NewStatus)
		assert.Equal(t, kube.JobFailedInit, c.OldStatus)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Retrying")
	}

	pod2 := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "test-job-init-retry-pod-2",
			Labels: map[string]string{"owner": "kretto", "job_type": "test", "job_id": "init-retry-1"},
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(job, batchv1.SchemeGroupVersion.WithKind("Job")),
			},
			ResourceVersion: "1",
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			InitContainerStatuses: []corev1.ContainerStatus{
				{Name: "init-container", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Now()}}, Started: ptr.To(true)},
			},
		},
	}
	pod2Created, err := clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).Create(context.Background(), pod2, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobRunningInit, c.NewStatus)
		assert.Equal(t, kube.JobRetrying, c.OldStatus)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for RunningInit after Retrying")
	}

	pod2Created.ObjectMeta.ResourceVersion = "2"
	pod2Created.Status.InitContainerStatuses = []corev1.ContainerStatus{
		{Name: "init-container", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}}, Started: ptr.To(false)},
	}
	_, err = clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), pod2Created, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobFailedInit, c.NewStatus)
		assert.Equal(t, kube.JobRunningInit, c.OldStatus)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for second FailedInit")
	}

	jobCreated.ObjectMeta.ResourceVersion = "3"
	jobCreated.Status = batchv1.JobStatus{
		StartTime: &startTime,
		Active:    0,
		Failed:    2,
		Conditions: []batchv1.JobCondition{
			{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"},
		},
	}
	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), jobCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobFailed, c.NewStatus)
		assert.Equal(t, kube.JobFailedInit, c.OldStatus)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for final Failed")
	}
}

// TestControllerJob_SuspendResume checks the suspend/resume cycle:
// Created -> Pending -> Running -> Suspended -> Created -> Pending -> Running.
func TestControllerJob_SuspendResume(t *testing.T) {
	_, _, _, mockHandlerJobs, _, clientset, _ := setupTestController(t, time.Now())

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "test-job-suspend",
			Labels:            map[string]string{"job_type": "test", "job_id": "suspend-1"},
			CreationTimestamp: metav1.Now(),
			ResourceVersion:   "1",
		},
		Spec:   batchv1.JobSpec{BackoffLimit: ptr.To(int32(1))},
		Status: batchv1.JobStatus{Active: 1},
	}
	jobCreated, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), job, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobCreated, c.NewStatus)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Created")
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "test-job-suspend-pod-1",
			Labels: map[string]string{"owner": "kretto", "job_type": "test", "job_id": "suspend-1"},
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(job, batchv1.SchemeGroupVersion.WithKind("Job")),
			},
			ResourceVersion: "1",
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			ContainerStatuses: []corev1.ContainerStatus{
				{Name: "p", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}},
			},
		},
	}
	podCreated, err := clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).Create(context.Background(), pod, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobPending, c.NewStatus)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Pending")
	}

	podCreated.ObjectMeta.ResourceVersion = "2"
	podCreated.Status.Phase = corev1.PodRunning
	podCreated.Status.ContainerStatuses = nil
	_, err = clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), podCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobRunning, c.NewStatus)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Running")
	}

	// Suspend: condition Suspended=True.
	startTime := metav1.NewTime(time.Now().Add(-2 * time.Second))
	jobCreated.ObjectMeta.ResourceVersion = "2"
	jobCreated.Status = batchv1.JobStatus{
		StartTime: &startTime,
		Conditions: []batchv1.JobCondition{
			{Type: batchv1.JobSuspended, Status: corev1.ConditionTrue, Reason: "JobSuspended"},
		},
	}
	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), jobCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobSuspended, c.NewStatus)
		assert.Equal(t, kube.JobRunning, c.OldStatus)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Suspended")
	}

	// Resume: condition Suspended=False, Active=1 again, but Ready=0 → transient Created.
	jobCreated.ObjectMeta.ResourceVersion = "3"
	jobCreated.Status = batchv1.JobStatus{
		StartTime: &startTime,
		Active:    1,
		Conditions: []batchv1.JobCondition{
			{Type: batchv1.JobSuspended, Status: corev1.ConditionFalse, Reason: "JobResumed"},
		},
	}
	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), jobCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobCreated, c.NewStatus)
		assert.Equal(t, kube.JobSuspended, c.OldStatus)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Created after resume")
	}

	// A new pod after resume: Pending → Running must be tracked
	// (the Created → Pending transition is allowed, not rejected as Running → Pending).
	newPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "test-job-suspend-pod-2",
			Labels: map[string]string{"owner": "kretto", "job_type": "test", "job_id": "suspend-1"},
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(job, batchv1.SchemeGroupVersion.WithKind("Job")),
			},
			ResourceVersion: "1",
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			ContainerStatuses: []corev1.ContainerStatus{
				{Name: "p", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}},
			},
		},
	}
	newPodCreated, err := clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).Create(context.Background(), newPod, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobPending, c.NewStatus)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Pending after resume")
	}

	newPodCreated.ObjectMeta.ResourceVersion = "2"
	newPodCreated.Status.Phase = corev1.PodRunning
	newPodCreated.Status.ContainerStatuses = nil
	_, err = clientset.CoreV1().Pods(conf.Config.Kubernetes.Namespace).UpdateStatus(context.Background(), newPodCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case c := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobRunning, c.NewStatus)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Running after resume")
	}
}

// TestJobStatusMetricsHandler_FailedInit checks that the terminal FailedInit status
// counts as a failure: kretto_jobs_failed_total is incremented with the reason from the event.
// (The kretto_jobs{state} gauge moved to WorkloadMetricsCollector and is not checked here.)
//
// Route: Running -> FailedInit -> JobsFailed{action, reason} == 1
func TestJobStatusMetricsHandler_FailedInit(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(func() {
		config.Cleanup()
	})

	const jobType = "test-action"

	t.Run("counts failed with reason from event", func(t *testing.T) {
		metrics := testutil_observability.NewTestMetrics(t)
		handler := NewJobStatusMetricsHandler(metrics)

		handler.HandleJobEvent(&contracts.JobStatusChange{
			JobType:   jobType,
			OldStatus: kube.JobRunning,
			NewStatus: kube.JobFailedInit,
			NewReason: "CreateContainerConfigError",
		})

		assert.Equal(t, float64(1), promtest.ToFloat64(metrics.JobsFailed.WithLabelValues(jobType, "CreateContainerConfigError")), "FailedInit must increment jobs_failed with the reason from the event")
	})
}

// TestJobStatusMetricsHandler_DurationObservation checks that the duration histogram is observed
// only with a non-zero duration: for a failed job without a duration there are no false zero observations.
//
// Route: HandleJobEvent(Failed, duration=0 | >0) -> histogram series
func TestJobStatusMetricsHandler_DurationObservation(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(func() {
		config.Cleanup()
	})

	const jobType = "test-action"

	t.Run("zero duration is not observed", func(t *testing.T) {
		metrics := testutil_observability.NewTestMetrics(t)
		handler := NewJobStatusMetricsHandler(metrics)

		handler.HandleJobEvent(&contracts.JobStatusChange{
			JobType:    jobType,
			NewStatus:  kube.JobFailed,
			NewReason:  "Error",
			FailedPods: 1, BackoffLimit: 0,
			Duration: 0,
		})

		assert.Zero(t, promtest.CollectAndCount(metrics.JobsDurationSeconds), "a zero duration must not create histogram series")
	})

	t.Run("non-zero duration is observed", func(t *testing.T) {
		metrics := testutil_observability.NewTestMetrics(t)
		handler := NewJobStatusMetricsHandler(metrics)

		handler.HandleJobEvent(&contracts.JobStatusChange{
			JobType:    jobType,
			NewStatus:  kube.JobFailed,
			NewReason:  "Error",
			FailedPods: 1, BackoffLimit: 0,
			Duration: 30 * time.Second,
		})

		assert.Positive(t, promtest.CollectAndCount(metrics.JobsDurationSeconds), "a non-zero duration must be observed")
	})
}

// TestControllerJob_ReplacedAnnotationPropagated pins a deliberate divergence from the former
// implementation: the controller sets the "Job replaced on manual run" mark (concurrencyPolicy=Replace)
// for ALL observation types, not only for delete.
//
// Reason: worker.replaceActiveJobs marks the active Job and releases the limiter slot SYNCHRONOUSLY,
// so a repeated decrement on a status event is not allowed — including a terminal status
// that came via add (service restart) or update (the Job managed to fail while being replaced).
func TestControllerJob_ReplacedAnnotationPropagated(t *testing.T) {
	_, _, _, mockHandlerJobs, _, clientset, _ := setupTestController(t, time.Now())

	failedStatus := batchv1.JobStatus{
		StartTime: &metav1.Time{Time: time.Now().Add(-time.Minute)},
		Failed:    1,
		Conditions: []batchv1.JobCondition{
			{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"},
		},
	}

	// 1. Control: a Job without the mark — the flag must stay false.
	plain := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "test-job-plain",
			Labels:            map[string]string{"job_type": "test"},
			CreationTimestamp: metav1.Now(),
			ResourceVersion:   "1",
		},
		Status: failedStatus,
	}

	_, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), plain, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobFailed, change.NewStatus)
		assert.False(t, change.Replaced, "the replaced flag is not set without the annotation")

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event (plain)")
	}

	// 2. A terminal add of a marked Job (a common case after a service restart).
	replaced := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "test-job-replaced-add",
			Labels:            map[string]string{"job_type": "test"},
			Annotations:       map[string]string{kube.ReplaceByManualRunAnnotation: "true"},
			CreationTimestamp: metav1.Now(),
			ResourceVersion:   "1",
		},
		Status: failedStatus,
	}

	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), replaced, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobFailed, change.NewStatus)
		assert.True(t, change.Replaced, "an add of a marked Job must carry the replaced flag")

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event (replaced add)")
	}

	// 3. A terminal UPDATE of a marked Job: the Job managed to fail while being replaced.
	// The former implementation set Replaced only on delete and would release the limiter slot again here.
	running := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "test-job-replaced-update",
			Labels:            map[string]string{"job_type": "test"},
			CreationTimestamp: metav1.Now(),
			ResourceVersion:   "1",
		},
		Status: batchv1.JobStatus{
			StartTime: &metav1.Time{Time: time.Now().Add(-2 * time.Minute)},
			Active:    1,
			Ready:     ptr.To(int32(1)),
		},
	}

	runningCreated, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), running, metav1.CreateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobRunning, change.NewStatus)

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event (running)")
	}

	// Mark the Job and move it to a terminal status in a single patch.
	runningCreated.ResourceVersion = "2"
	runningCreated.Annotations = map[string]string{kube.ReplaceByManualRunAnnotation: "true"}
	runningCreated.Status = failedStatus

	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Update(context.Background(), runningCreated, metav1.UpdateOptions{})
	require.NoError(t, err)

	select {
	case change := <-mockHandlerJobs.Changes:
		assert.Equal(t, kube.JobFailed, change.NewStatus)
		assert.True(t, change.Replaced, "a terminal update of a marked Job must carry the replaced flag")

	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for job event (replaced update)")
	}
}

// TestJobStatusMetricsHandler_SkipsNoopChange checks that a change with old == new
// does not touch the counters — parity with the former defaultJobHandler.OnStatusChange, where metrics
// were called only inside `if change.OldStatus != change.NewStatus`.
//
// Route: HandleJobEvent(X → X) -> no job metric series created
func TestJobStatusMetricsHandler_SkipsNoopChange(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(func() {
		config.Cleanup()
	})

	const (
		jobType = "test-action"
		reason  = "ContainerCreating"
	)

	testCases := []struct {
		name   string
		status contracts.JobStatus
	}{
		{"succeeded", kube.JobSucceeded},
		{"failed", kube.JobFailed},
		{"failed init", kube.JobFailedInit},
		{"failed create", kube.JobFailedCreate},
		{"failed deadline", kube.JobFailedDeadline},
		{"suspended", kube.JobSuspended},
		{"pending", kube.JobPending},
		{"deleted", kube.JobDeleted},
		{"running", kube.JobRunning},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			metrics := testutil_observability.NewTestMetrics(t)
			handler := NewJobStatusMetricsHandler(metrics)

			handler.HandleJobEvent(&contracts.JobStatusChange{
				JobType:   jobType,
				OldStatus: tc.status,
				OldReason: reason,
				NewStatus: tc.status,
				NewReason: reason,
				Duration:  30 * time.Second,
			})

			assert.Zero(t, promtest.CollectAndCount(metrics.JobsSucceeded), "JobsSucceeded")
			assert.Zero(t, promtest.CollectAndCount(metrics.JobsFailed), "JobsFailed")
			assert.Zero(t, promtest.CollectAndCount(metrics.JobsDurationSeconds), "JobsDurationSeconds")
		})
	}
}

// newInformerTestJob creates a dispatcher Job with the given creation time (for the AddFunc check).
func newInformerTestJob(name string, creationTime time.Time) *batchv1.Job {
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:              name,
			Namespace:         conf.Config.Kubernetes.Namespace,
			CreationTimestamp: metav1.NewTime(creationTime),
			Labels: map[string]string{
				"owner":    "kretto",
				"job_type": "test",
			},
		},
	}
}

// watchListDisabledGates — a client-go feature gates stub that disables only watch-list.
// Needed by tests that run the production ListWatch (it is set via *WithContextFunc and otherwise
// takes the watch-list path): the fake client does not support watch-list and the informer never syncs.
type watchListDisabledGates struct {
	original clientfeatures.Gates
}

func (g watchListDisabledGates) Enabled(key clientfeatures.Feature) bool {
	if key == clientfeatures.WatchListClient {
		return false
	}

	return g.original.Enabled(key)
}

// TestControllerJob_InformerCountsCreatedJobs checks the created Jobs counter:
// it is incremented when a Job appears in k8s (Job informer AddFunc), so it counts
// Jobs created not by our worker too (a CronJob schedule, a manual run via kubectl),
// while Jobs created before the controller started are not counted.
//
// Route: production newJobEventHandler -> fake k8s Job -> kretto_tasks_created_total
func TestControllerJob_InformerCountsCreatedJobs(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()

	k8s := testutil_k8s.NewTestK8s(t)
	clientset := k8s.Client

	t.Cleanup(func() {
		k8s.Cleanup()
		config.Cleanup()
	})

	// the fake client does not support watch-list, and otherwise the production ListWatch takes exactly that path
	originalGates := clientfeatures.FeatureGates()
	clientfeatures.ReplaceFeatureGates(watchListDisabledGates{original: originalGates})
	t.Cleanup(func() {
		clientfeatures.ReplaceFeatureGates(originalGates)
	})

	startTime := time.Now()

	// A historical Job: created before the controller starts and gets into the informer's initial LIST
	historicalJob := newInformerTestJob("job-historical", startTime.Add(-time.Hour))

	_, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), historicalJob, metav1.CreateOptions{})
	require.NoError(t, err)

	metrics := testutil_observability.NewTestMetrics(t)
	mockHandler := testutil_k8s.NewMockJobHandler()

	// The status engine over a mock publisher: the TasksCreated counter is incremented in the informer
	// AddFunc and does not depend on the engine.
	engine := statusengine.NewEngine(mockHandler, testutil.NewTestLogger(t))

	controller := newJobEventHandler(clientset, conf.Config.Kubernetes.Namespace, "owner=kretto", engine, startTime, nil, metrics, testutil.NewTestLogger(t))

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		mockHandler.Cleanup()
	})

	go controller.informer.RunWithContext(ctx)

	require.Eventually(t, controller.informer.HasSynced, 5*time.Second, 20*time.Millisecond, "the informer must sync")

	// Let AddFunc process the initial LIST
	time.Sleep(200 * time.Millisecond)

	assert.Equal(t, float64(0), promtest.ToFloat64(metrics.TasksCreated), "a Job created before the controller starts must not be counted")

	// A Job that appeared after the start (in production — the worker, a CronJob schedule, or kubectl)
	newJob := newInformerTestJob("job-new", startTime.Add(time.Minute))

	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), newJob, metav1.CreateOptions{})
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		return promtest.ToFloat64(metrics.TasksCreated) == 1
	}, 5*time.Second, 20*time.Millisecond, "a Job created after the start must get into the counter")
}
