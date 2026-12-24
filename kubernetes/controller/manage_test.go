package controller

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_k8s "github.com/kretto-io/kretto/internal/testutil/k8s"
	"github.com/kretto-io/kretto/system/files"
	"github.com/kretto-io/kretto/system/observability"
)

func NewKubernetesControllerTest(t *testing.T, clientset kubernetes.Interface, namespace string, jobController *controllerJob) *KubernetesController {
	return &KubernetesController{
		clientset:     clientset,
		namespace:     namespace,
		jobController: jobController,
		logger:        testutil.NewTestLogger(t),
	}
}

func setupSimpleTestController(t *testing.T, timeStart time.Time) (*controllerJob, *controllerPod, *testutil_k8s.MockJobHandler, *testutil_k8s.MockPodHandler, *fake.Clientset) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()

	// Create the fake clientset
	k8s := testutil_k8s.NewTestK8s(t)
	clientset := k8s.Client

	fm := files.NewFileManager()
	tracingService, err := observability.NewTracingService(context.Background(), fm, testutil.NewTestLogger(t), observability.NewMetricsManager())
	require.NoError(t, err)

	// Create the mock handler
	mockHandlerJobs := testutil_k8s.NewMockJobHandler()
	controllerJobs := newJobEventHandlerTest(t, clientset, mockHandlerJobs, timeStart, tracingService)

	mockHandlerPods := testutil_k8s.NewMockPodHandler()
	controllerPods := newPodEventHandlerTest(t, clientset, mockHandlerPods, controllerJobs.engine)

	t.Cleanup(func() {
		mockHandlerJobs.Cleanup()
		mockHandlerPods.Cleanup()
		k8s.Cleanup()

		config.Cleanup()
	})

	return controllerJobs, controllerPods, mockHandlerJobs, mockHandlerPods, clientset
}

// TestKubernetesController_CleanupStaleFinalizers checks the startup cleanup policy: the
// finalizer is removed from completed, failed, deadline-exceeded and deleting Jobs, and kept on
// active Jobs.
func TestKubernetesController_CleanupStaleFinalizers(t *testing.T) {
	controllerJobs, _, _, _, clientset := setupSimpleTestController(t, time.Now())

	controller := NewKubernetesControllerTest(t, clientset, conf.Config.Kubernetes.Namespace, controllerJobs)

	testCases := []struct {
		name           string
		jobName        string
		jobStatus      batchv1.JobStatus
		deletionTs     *metav1.Time
		hasFinalizer   bool
		shouldCleanup  bool
		expectedStatus string
	}{
		{
			name:    "Completed job with finalizer - should cleanup",
			jobName: "job-completed",
			jobStatus: batchv1.JobStatus{
				Conditions: []batchv1.JobCondition{
					{
						Type:   batchv1.JobComplete,
						Status: corev1.ConditionTrue,
					},
				},
				StartTime: &metav1.Time{Time: time.Now().Add(-5 + time.Minute)},
			},
			hasFinalizer:   true,
			shouldCleanup:  true,
			expectedStatus: "cleanup",
		},
		{
			name:    "Failed job with finalizer - should cleanup",
			jobName: "job-failed",
			jobStatus: batchv1.JobStatus{
				Conditions: []batchv1.JobCondition{
					{
						Type:   batchv1.JobFailed,
						Status: corev1.ConditionTrue,
					},
				},
				StartTime: &metav1.Time{Time: time.Now().Add(-5 + time.Minute)},
			},
			hasFinalizer:   true,
			shouldCleanup:  true,
			expectedStatus: "cleanup",
		},
		{
			name:    "FailedDeadline job with finalizer - should cleanup",
			jobName: "job-failed-deadline",
			jobStatus: batchv1.JobStatus{
				Conditions: []batchv1.JobCondition{
					{
						Type:   batchv1.JobFailed,
						Status: corev1.ConditionTrue,
						Reason: "DeadlineExceeded",
					},
				},
				StartTime: &metav1.Time{Time: time.Now().Add(-5 + time.Minute)},
			},
			hasFinalizer:   true,
			shouldCleanup:  true,
			expectedStatus: "cleanup",
		},
		{
			name:    "Job being deleted with finalizer - should cleanup",
			jobName: "job-being-deleted",
			jobStatus: batchv1.JobStatus{
				Active: 1,
			},
			deletionTs:     &metav1.Time{Time: time.Now()},
			hasFinalizer:   true,
			shouldCleanup:  true,
			expectedStatus: "cleanup",
		},
		{
			name:    "Active job with finalizer - should keep",
			jobName: "job-active",
			jobStatus: batchv1.JobStatus{
				Active: 1,
			},
			hasFinalizer:   true,
			shouldCleanup:  false,
			expectedStatus: "keep",
		},
		{
			name:    "Active job without finalizer - should keep",
			jobName: "job-active-no-finalizer",
			jobStatus: batchv1.JobStatus{
				Active: 1,
			},
			hasFinalizer:   false,
			shouldCleanup:  false,
			expectedStatus: "keep",
		},
		{
			name:    "Cpmpleted job without finalizer - should keep",
			jobName: "job-completed-no-finalizer",
			jobStatus: batchv1.JobStatus{
				Conditions: []batchv1.JobCondition{
					{
						Type:   batchv1.JobComplete,
						Status: corev1.ConditionTrue,
					},
				},
			},
			hasFinalizer:   false,
			shouldCleanup:  false,
			expectedStatus: "keep",
		},
	}

	for i, tc := range testCases {
		job := &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{
				Name: tc.jobName,
				Labels: map[string]string{
					"owner":    "kretto",
					"job_type": "test",
				},
				CreationTimestamp: metav1.Now(),
				ResourceVersion:   fmt.Sprintf("%d", i+1),
			},
			Spec: batchv1.JobSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name:  "test",
								Image: "test:latest",
							},
						},
						RestartPolicy: corev1.RestartPolicyNever,
					},
				},
			},
			Status: tc.jobStatus,
		}

		if tc.deletionTs != nil {
			job.DeletionTimestamp = tc.deletionTs
		}

		if tc.hasFinalizer {
			job.Finalizers = []string{jobFinalizer}
		}

		_, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), job, metav1.CreateOptions{})
		require.NoError(t, err)
	}

	err := controller.cleanupStaleFinalizers(context.Background())
	require.NoError(t, err)

	for _, tc := range testCases {
		job, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Get(context.Background(), tc.jobName, metav1.GetOptions{})
		require.NoError(t, err)

		hasFinalizer := false
		for _, f := range job.Finalizers {
			if f == jobFinalizer {
				hasFinalizer = true
				break
			}
		}

		switch {
		case tc.shouldCleanup:
			assert.False(t, hasFinalizer, "Job %s should NOT have finalizer after cleanup", tc.jobName)

		case tc.hasFinalizer:
			assert.True(t, hasFinalizer, "Job %s should still have finalizer after cleanup", tc.jobName)

		default:
			assert.False(t, hasFinalizer, "Job %s should not have finalizer", tc.jobName)
		}
	}
}

// TestKubernetesController_CleanupStaleFinalizers_MultipleJobs checks that one cleanup pass
// over several Jobs removes the finalizer from the completed and failed ones and keeps it on
// the active one.
func TestKubernetesController_CleanupStaleFinalizers_MultipleJobs(t *testing.T) {
	controllerJobs, _, _, _, clientset := setupSimpleTestController(t, time.Now())

	controller := NewKubernetesControllerTest(t, clientset, conf.Config.Kubernetes.Namespace, controllerJobs)

	// Create several jobs
	completedJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "completed-job",
			Labels: map[string]string{
				"owner":    "kretto",
				"job_type": "test",
			},
			CreationTimestamp: metav1.Now(),
			ResourceVersion:   "1",
			Finalizers:        []string{jobFinalizer},
		},
		Status: batchv1.JobStatus{
			Conditions: []batchv1.JobCondition{
				{
					Type:   batchv1.JobComplete,
					Status: corev1.ConditionTrue,
				},
			},
			StartTime: &metav1.Time{Time: time.Now().Add(-5 + time.Minute)},
		},
	}

	failedJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "failed-job",
			Labels: map[string]string{
				"owner":    "kretto",
				"job_type": "test",
			},
			CreationTimestamp: metav1.Now(),
			ResourceVersion:   "1",
			Finalizers:        []string{jobFinalizer},
		},
		Status: batchv1.JobStatus{
			Conditions: []batchv1.JobCondition{
				{
					Type:   batchv1.JobFailed,
					Status: corev1.ConditionTrue,
				},
			},
			StartTime: &metav1.Time{Time: time.Now().Add(-5 + time.Minute)},
		},
	}

	activeJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "active-job",
			Labels: map[string]string{
				"owner":    "kretto",
				"job_type": "test",
			},
			CreationTimestamp: metav1.Now(),
			ResourceVersion:   "1",
			Finalizers:        []string{jobFinalizer},
		},
		Status: batchv1.JobStatus{
			Active: 1,
		},
	}

	// Create the jobs
	_, err := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), completedJob, metav1.CreateOptions{})
	require.NoError(t, err)

	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), failedJob, metav1.CreateOptions{})
	require.NoError(t, err)

	_, err = clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), activeJob, metav1.CreateOptions{})
	require.NoError(t, err)

	// Run the cleanup
	err = controller.cleanupStaleFinalizers(context.Background())
	require.NoError(t, err)

	// Check the results
	completed, _ := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Get(context.Background(), "completed-job", metav1.GetOptions{})
	assert.NotContains(t, completed.Finalizers, jobFinalizer, "Completed job should be cleaned")

	failed, _ := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Get(context.Background(), "failed-job", metav1.GetOptions{})
	assert.NotContains(t, failed.Finalizers, jobFinalizer, "Failed job should be cleaned")

	active, _ := clientset.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).Get(context.Background(), "active-job", metav1.GetOptions{})
	assert.Contains(t, active.Finalizers, jobFinalizer, "Active job should keep finalizer")
}

// TestKubernetesController_CleanupStaleFinalizers_CronJobs checks that the cleanup removes our finalizer
// from CronJobs (including ones "stuck" from previous versions) without touching foreign finalizers or foreign objects
func TestKubernetesController_CleanupStaleFinalizers_CronJobs(t *testing.T) {
	controllerJobs, _, _, _, clientset := setupSimpleTestController(t, time.Now())

	controller := NewKubernetesControllerTest(t, clientset, conf.Config.Kubernetes.Namespace, controllerJobs)

	namespace := conf.Config.Kubernetes.Namespace

	cronJobs := []*batchv1.CronJob{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:       "cronjob-stuck",
				Namespace:  namespace,
				Labels:     map[string]string{"owner": "kretto"},
				Finalizers: []string{cronJobFinalizer, "example.com/keep-me"},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "cronjob-clean",
				Namespace: namespace,
				Labels:    map[string]string{"owner": "kretto"},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:       "cronjob-foreign",
				Namespace:  namespace,
				Labels:     map[string]string{"owner": "someone-else"},
				Finalizers: []string{cronJobFinalizer},
			},
		},
	}

	for _, cronJob := range cronJobs {
		_, err := clientset.BatchV1().CronJobs(namespace).Create(context.Background(), cronJob, metav1.CreateOptions{})
		require.NoError(t, err)
	}

	require.NoError(t, controller.cleanupStaleFinalizers(context.Background()))

	stuck, err := clientset.BatchV1().CronJobs(namespace).Get(context.Background(), "cronjob-stuck", metav1.GetOptions{})
	require.NoError(t, err)
	assert.NotContains(t, stuck.Finalizers, cronJobFinalizer, "our finalizer must be removed")
	assert.Contains(t, stuck.Finalizers, "example.com/keep-me", "foreign finalizers are not touched")

	clean, err := clientset.BatchV1().CronJobs(namespace).Get(context.Background(), "cronjob-clean", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Empty(t, clean.Finalizers)

	foreign, err := clientset.BatchV1().CronJobs(namespace).Get(context.Background(), "cronjob-foreign", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Contains(t, foreign.Finalizers, cronJobFinalizer, "objects under foreign control are not touched")
}
