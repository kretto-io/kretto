package controller

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_k8s "github.com/kretto-io/kretto/internal/testutil/k8s"
	"github.com/kretto-io/kretto/system/health"
)

func setupCronJobTestController(t *testing.T) (*testutil.TestConfig, *CronJobReconciler, *fake.Clientset, context.CancelFunc) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()

	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "test-action",
			},
			Spec: v1alpha1.ActionSpec{
				Cron: &v1alpha1.CronConfig{
					Schedule: "",
				},
				Spec: &v1alpha1.SpecConfig{
					TTLSecondsAfterFinished: 60,
					BackoffLimit:            ptr.To(int32(3)),
					ActiveDeadlineSeconds:   300,
					Container: &v1alpha1.Container{
						Name:            "test-container",
						Image:           "test-image:latest",
						Command:         []string{"/bin/sh", "-c", "echo test"},
						ImagePullPolicy: corev1.PullIfNotPresent,
					},
				},
				Params: &v1alpha1.ParamsConfig{
					Enabled: true,
					Limit:   1,
				},
			},
		},
	})

	k8s := testutil_k8s.NewTestK8s(t)
	clientset := k8s.Client

	// Create a deployment for the ownerReference
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: conf.DefaultInstanceName,
			UID:  "test-deployment-uid",
		},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{
				MatchLabels: map[string]string{
					"app": conf.DefaultInstanceName,
				},
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						"app": conf.DefaultInstanceName,
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "dispatcher",
							Image: "busybox:latest",
						},
					},
				},
			},
		},
	}

	_, err := clientset.AppsV1().Deployments(conf.Config.Kubernetes.Namespace).Create(context.Background(), deployment, metav1.CreateOptions{})
	require.NoError(t, err)

	actionProvider := testutil.NewTestActionProvider(config, clientset)

	health.InitHealthManager()

	controller := newCronJobEventHandlerTest(t, clientset, actionProvider)

	t.Cleanup(func() {
		k8s.Cleanup()
		config.Cleanup()
	})

	return config, controller, clientset, func() {}
}

// newCronJobEventHandlerTest builds the CronJob reconciler over a fake clientset.
func newCronJobEventHandlerTest(t *testing.T, clientset kubernetes.Interface, actionReader contracts.ActionReader) *CronJobReconciler {
	t.Helper()

	return newCronJobReconciler(t, clientset, actionReader)
}

// newCronJobReconciler builds the CronJob reconciler over a fake clientset:
// there is no separate reconcile pass, so the controller does not need a cache client.
func newCronJobReconciler(t *testing.T, clientset kubernetes.Interface, actionReader contracts.ActionReader) *CronJobReconciler {
	t.Helper()

	return NewCronJobReconciler(
		clientset,
		actionReader,
		nil,
		testutil.NewTestLogger(t),
	)
}

// TestControllerCronJob_CreateNewCronJob checks creating a new CronJob
func TestControllerCronJob_CreateNewCronJob(t *testing.T) {
	config, controller, clientset, _ := setupCronJobTestController(t)

	config.WithCronSchedule("test-action", "*/5 * * * *")
	key := conf.Config.Kubernetes.Namespace + "/cronjob-test-action"

	err := controller.ensureCronJob(context.Background(), key)
	require.NoError(t, err)

	// Check that the CronJob was created
	cronJob, err := clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Get(
		context.Background(), "cronjob-test-action", metav1.GetOptions{},
	)
	require.NoError(t, err)

	assert.Equal(t, "cronjob-test-action", cronJob.Name)
	assert.Equal(t, "*/5 * * * *", cronJob.Spec.Schedule)

	// The ownerReference is taken from the operator (Deployment) so the CronJob goes away in cascade when the release is removed
	require.Len(t, cronJob.OwnerReferences, 1)
	assert.Equal(t, "Deployment", cronJob.OwnerReferences[0].Kind)
	assert.Equal(t, conf.DefaultInstanceName, cronJob.OwnerReferences[0].Name)
}

// TestControllerCronJob_DeleteCronJob checks deleting a CronJob when the action is removed from the config
func TestControllerCronJob_DeleteCronJob(t *testing.T) {
	config, controller, clientset, _ := setupCronJobTestController(t)

	// Create a CronJob in the cluster
	cronJob := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cronjob-test-action",
			Namespace: conf.Config.Kubernetes.Namespace,
			Labels: map[string]string{
				"owner": "kretto",
			},
		},
		Spec: batchv1.CronJobSpec{
			Schedule: "*/5 * * * *",
			JobTemplate: batchv1.JobTemplateSpec{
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
			},
		},
	}

	_, err := clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Create(
		context.Background(), cronJob, metav1.CreateOptions{},
	)
	require.NoError(t, err)

	// Set empty data (the action is removed)
	config.WithActions([]v1alpha1.Action{})

	key := conf.Config.Kubernetes.Namespace + "/cronjob-test-action"
	err = controller.ensureCronJob(context.Background(), key)
	require.NoError(t, err)

	_, err = clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Get(
		context.Background(), "cronjob-test-action", metav1.GetOptions{},
	)
	assert.Error(t, err)
}

// TestControllerCronJob_UpdateCronJob checks updating an existing CronJob when the config changes
func TestControllerCronJob_UpdateCronJob(t *testing.T) {
	config, controller, clientset, _ := setupCronJobTestController(t)

	// Create a CronJob in the cluster
	cronJob := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cronjob-test-action",
			Namespace: conf.Config.Kubernetes.Namespace,
			Labels: map[string]string{
				"owner": "kretto",
			},
		},
		Spec: batchv1.CronJobSpec{
			Schedule: "*/10 * * * *",
			JobTemplate: batchv1.JobTemplateSpec{
				Spec: batchv1.JobSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:  "test",
									Image: "test:v1",
								},
							},
							RestartPolicy: corev1.RestartPolicyNever,
						},
					},
				},
			},
		},
	}

	_, err := clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Create(
		context.Background(), cronJob, metav1.CreateOptions{},
	)
	require.NoError(t, err)

	// Update the config with a new schedule
	config.WithCronSchedule("test-action", "*/15 * * * *")

	key := conf.Config.Kubernetes.Namespace + "/cronjob-test-action"
	err = controller.ensureCronJob(context.Background(), key)
	require.NoError(t, err)

	updatedCronJob, err := clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Get(
		context.Background(), "cronjob-test-action", metav1.GetOptions{},
	)
	require.NoError(t, err)
	assert.Equal(t, "*/15 * * * *", updatedCronJob.Spec.Schedule)
}

// TestControllerCronJob_NoActionConfig checks that without a config the CronJob is deleted
func TestControllerCronJob_NoActionConfig(t *testing.T) {
	_, controller, clientset, _ := setupCronJobTestController(t)

	// Create a CronJob in the cluster
	cronJob := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cronjob-old-action",
			Namespace: conf.Config.Kubernetes.Namespace,
			Labels: map[string]string{
				"owner": "kretto",
			},
		},
		Spec: batchv1.CronJobSpec{
			Schedule: "*/5 * * * *",
			JobTemplate: batchv1.JobTemplateSpec{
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
			},
		},
	}

	_, err := clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Create(
		context.Background(), cronJob, metav1.CreateOptions{},
	)
	require.NoError(t, err)

	key := conf.Config.Kubernetes.Namespace + "/cronjob-old-action"
	err = controller.ensureCronJob(context.Background(), key)
	require.NoError(t, err)

	_, err = clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Get(
		context.Background(), "cronjob-old-action", metav1.GetOptions{},
	)
	assert.Error(t, err)
}

// TestControllerCronJob_ReconcileAll checks that the initial set of objects is brought
// to the reference state by an ordinary reconcile (there is no separate reconcile pass): the desired CronJob is created,
// and a CronJob without an Action is deleted.
//
// Route: Reconcile(cronjob-<action>) -> ensureCronJob -> create | deleteCronJob
func TestControllerCronJob_ReconcileAll(t *testing.T) {
	config, _, clientset, _ := setupCronJobTestController(t)

	config.WithCronSchedule("test-action", "*/5 * * * *")

	// Create several CronJobs in the cluster, including ones not in the config
	existingJobs := []*batchv1.CronJob{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "cronjob-test-action",
				Namespace: conf.Config.Kubernetes.Namespace,
				Labels: map[string]string{
					"owner": "kretto",
				},
			},
			Spec: batchv1.CronJobSpec{
				Schedule: "*/5 * * * *",
				JobTemplate: batchv1.JobTemplateSpec{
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
				},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "cronjob-remove-action",
				Namespace: conf.Config.Kubernetes.Namespace,
				Labels: map[string]string{
					"owner": "kretto",
				},
			},
			Spec: batchv1.CronJobSpec{
				Schedule: "*/5 * * * *",
				JobTemplate: batchv1.JobTemplateSpec{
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
				},
			},
		},
	}

	for _, job := range existingJobs {
		_, err := clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Create(
			context.Background(), job, metav1.CreateOptions{},
		)
		require.NoError(t, err)
	}

	reconciler := newCronJobReconciler(t, clientset, testutil.NewTestActionProvider(config, clientset))

	for _, name := range []string{"cronjob-test-action", "cronjob-remove-action"} {
		_, err := reconciler.Reconcile(context.Background(), reconcile.Request{
			NamespacedName: types.NamespacedName{
				Namespace: conf.Config.Kubernetes.Namespace,
				Name:      name,
			},
		})
		require.NoError(t, err)
	}

	// Check that the needed CronJob remains
	_, err := clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Get(
		context.Background(), "cronjob-test-action", metav1.GetOptions{},
	)
	assert.NoError(t, err, "CronJob test-action should exist")

	// Check that the extra CronJob is deleted
	_, err = clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Get(
		context.Background(), "cronjob-remove-action", metav1.GetOptions{},
	)
	assert.Error(t, err, "CronJob remove-action should be deleted")
}

// TestControllerCronJob_GetDesiredCronJob checks getting the desired config
func TestControllerCronJob_GetDesiredCronJob(t *testing.T) {
	config, controller, _, _ := setupCronJobTestController(t)

	config.WithCronSchedule("test-action", "*/5 * * * *")

	// Get the reference config
	desired, err := controller.getDesiredCronJob(context.Background(), "cronjob-test-action")
	require.NoError(t, err)
	assert.NotNil(t, desired)
	assert.Equal(t, "*/5 * * * *", desired.Spec.Schedule)

	// Check for a non-existent action
	desired, err = controller.getDesiredCronJob(context.Background(), "cronjob-non-existent")
	require.NoError(t, err)
	assert.Nil(t, desired)
}

// TestControllerCronJob_CreatedWithoutFinalizer checks that a created CronJob does not get our finalizer:
// otherwise any external deletion (kubectl delete cronjob, helm uninstall, owner teardown)
// gets stuck in Terminating forever and blocks namespace finalization
func TestControllerCronJob_CreatedWithoutFinalizer(t *testing.T) {
	config, controller, clientset, _ := setupCronJobTestController(t)

	config.WithCronSchedule("test-action", "*/5 * * * *")

	key := conf.Config.Kubernetes.Namespace + "/cronjob-test-action"
	require.NoError(t, controller.ensureCronJob(context.Background(), key))

	cronJob, err := clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Get(
		context.Background(), "cronjob-test-action", metav1.GetOptions{},
	)
	require.NoError(t, err)

	assert.Empty(t, cronJob.Finalizers, "the CronJob must not get a finalizer")
	assert.NotContains(t, cronJob.Finalizers, cronJobFinalizer)
}

// TestActionToCronJob_MapsAction checks the replacement of manual enqueueCronJob: any Action
// event turns into a reconcile request for its CronJob (cronjob-<action>), while objects
// of other types produce no requests.
func TestActionToCronJob_MapsAction(t *testing.T) {
	requests := actionToCronJob(context.Background(), &v1alpha1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "test-action", Namespace: "default"},
	})

	require.Len(t, requests, 1)
	assert.Equal(t, "default", requests[0].NamespacedName.Namespace)
	assert.Equal(t, "cronjob-test-action", requests[0].NamespacedName.Name)

	assert.Empty(t, actionToCronJob(context.Background(), &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "job"},
	}), "non-Action objects produce no requests")
}
