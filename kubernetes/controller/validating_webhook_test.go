package controller

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_k8s "github.com/kretto-io/kretto/internal/testutil/k8s"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/limiter"
	"github.com/kretto-io/kretto/system/hotvalue"
)

func setupValidatingWebhookTest(t *testing.T) (*validatingAdmissionWebhook, *fake.Clientset) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()

	k8s := testutil_k8s.NewTestK8s(t)
	clientSet := k8s.Client

	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "test-type",
			},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{
					Enabled: true,
					Limit:   2,
				},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "disabled-type",
			},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{
					Enabled: true,
					Limit:   1,
				},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "zero-limit-type",
			},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{
					Enabled: true,
					Limit:   0,
				},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cron-forbid-type",
			},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{
					Enabled:   true,
					Limit:     2,
					ManualRun: true,
				},
				Cron: &v1alpha1.CronConfig{
					Schedule:          "*/5 * * * *",
					ConcurrencyPolicy: v1alpha1.ConcurrencyPolicyForbid,
				},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cron-nomanual-type",
			},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{
					Enabled:   true,
					Limit:     2,
					ManualRun: false,
				},
				Cron: &v1alpha1.CronConfig{
					Schedule: "*/5 * * * *",
				},
			},
		},
	})

	// Create the actionProvider
	actionProvider := testutil.NewTestActionProvider(config, clientSet)

	limiter := limiter.NewTaskLimiter(0)
	err := limiter.Init(context.Background(), actionProvider)
	require.NoError(t, err)

	controllerWebhook := NewValidatingWebhook(hotvalue.New(limiter), actionProvider, nil, testutil_observability.NewTestMetrics(t), testutil.NewTestLogger(t))

	t.Cleanup(func() {
		k8s.Cleanup()
		config.Cleanup()
	})

	return controllerWebhook, clientSet
}

// createAdmissionReview creates a test AdmissionReview with the given job type
func createAdmissionReview(t *testing.T, jobName, jobType string, cronJob bool) admissionv1.AdmissionReview {
	t.Helper()

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: conf.Config.Kubernetes.Namespace,
			Labels: map[string]string{
				"owner": "kretto",
			},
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
	}

	if jobType != "" {
		job.ObjectMeta.Labels["job_type"] = jobType
	}

	if cronJob {
		ownerReference := []metav1.OwnerReference{
			{
				APIVersion: "batch/v1",
				Kind:       "CronJob",
				Name:       "test-cronjob",
			},
		}

		job.ObjectMeta.OwnerReferences = append(job.ObjectMeta.OwnerReferences, ownerReference...)
	}

	// Build the AdmissionReview via JSON
	jobBytes, err := json.Marshal(job)
	require.NoError(t, err)

	return admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{
			Kind:       "AdmissionReview",
			APIVersion: "admission.k8s.io/v1",
		},
		Request: &admissionv1.AdmissionRequest{
			UID:       types.UID("test-uid-1" + jobName),
			Operation: admissionv1.Create,
			Kind: metav1.GroupVersionKind{
				Group:   "batch",
				Version: "v1",
				Kind:    "Job",
			},
			Object: runtime.RawExtension{
				Raw: jobBytes,
			},
		},
	}
}

// TestAdmissionWebhook_ValidateJob_LimitReached checks that the webhook rejects a job when the limit for this action type is reached
func TestAdmissionWebhook_ValidateJob_LimitReached(t *testing.T) {
	webhook, _ := setupValidatingWebhookTest(t)

	require.True(t, testLimiter(t, webhook).Acquire("test-type", "test-type-1", 1))
	require.True(t, testLimiter(t, webhook).Acquire("test-type", "test-type-2", 1))
	require.False(t, testLimiter(t, webhook).CanAcquire("test-type", 1))

	admissionReview := createAdmissionReview(t, "test-job", "test-type", true)

	response := callValidate(t, webhook, admissionReview)

	assert.NotNil(t, response.Response)
	assert.False(t, response.Response.DeepCopy().Allowed)
	assert.NotNil(t, response.Response.Result)
	assert.Equal(t, metav1.StatusReasonForbidden, response.Response.Result.Reason)
	assert.Contains(t, response.Response.Result.Message, "test-type")
	// The rejection explains which limit is exhausted and how many pods are requested
	assert.Contains(t, response.Response.Result.Message, "pod limit")
	assert.Contains(t, response.Response.Result.Message, "2 of 2")
}

// TestAdmissionWebhook_ValidateJob_WithinLimit checks that the webhook allows creating a job within the configured limit
func TestAdmissionWebhook_ValidateJob_WithinLimit(t *testing.T) {
	webhook, _ := setupValidatingWebhookTest(t)

	require.True(t, testLimiter(t, webhook).Acquire("test-type", "test-type-4", 1))

	admissionReview := createAdmissionReview(t, "test-job", "test-type", true)

	response := callValidate(t, webhook, admissionReview)

	assert.NotNil(t, response.Response)
	assert.True(t, response.Response.Allowed)
	assert.Nil(t, response.Response.Result)
}

// TestAdmissionWebhook_ManualCronJob_ForbidBlocksRun checks that a kubectl-manual Job
// (annotation cronjob.kubernetes.io/instantiate=manual) with concurrencyPolicy=Forbid
// and an active Job is rejected.
func TestAdmissionWebhook_ManualCronJob_ForbidBlocksRun(t *testing.T) {
	webhook, _ := setupValidatingWebhookTest(t)

	// Emulate an active Job for cron-forbid-type.
	require.True(t, testLimiter(t, webhook).Acquire("cron-forbid-type", "cron-forbid-type-5", 1))

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "manual-forbid-job",
			Namespace: conf.Config.Kubernetes.Namespace,
			Labels: map[string]string{
				"owner":    "kretto",
				"job_type": "cron-forbid-type",
			},
			Annotations: map[string]string{
				"cronjob.kubernetes.io/instantiate": kube.CronJobInstantiateManual,
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "batch/v1",
					Kind:       "CronJob",
					Name:       "cronjob-cron-forbid-type",
				},
			},
		},
		Spec: batchv1.JobSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "test", Image: "test:latest"},
					},
					RestartPolicy: corev1.RestartPolicyNever,
				},
			},
		},
	}

	jobBytes, err := json.Marshal(job)
	require.NoError(t, err)

	admissionReview := admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{
			Kind:       "AdmissionReview",
			APIVersion: "admission.k8s.io/v1",
		},
		Request: &admissionv1.AdmissionRequest{
			UID:       types.UID("test-uid-manual-forbid"),
			Operation: admissionv1.Create,
			Kind: metav1.GroupVersionKind{
				Group:   "batch",
				Version: "v1",
				Kind:    "Job",
			},
			Object: runtime.RawExtension{Raw: jobBytes},
		},
	}

	response := callValidate(t, webhook, admissionReview)

	require.NotNil(t, response.Response)
	assert.False(t, response.Response.Allowed)
	require.NotNil(t, response.Response.Result)
	assert.Equal(t, metav1.StatusReasonForbidden, response.Response.Result.Reason)
	assert.Contains(t, response.Response.Result.Message, "already running")
}

// TestAdmissionWebhook_ManualCronJob_ManualRunDisabled checks that a kubectl-manual Job
// with manualRun=false is rejected.
func TestAdmissionWebhook_ManualCronJob_ManualRunDisabled(t *testing.T) {
	webhook, _ := setupValidatingWebhookTest(t)

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "manual-nomanual-job",
			Namespace: conf.Config.Kubernetes.Namespace,
			Labels: map[string]string{
				"owner":    "kretto",
				"job_type": "cron-nomanual-type",
			},
			Annotations: map[string]string{
				"cronjob.kubernetes.io/instantiate": kube.CronJobInstantiateManual,
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "batch/v1",
					Kind:       "CronJob",
					Name:       "cronjob-cron-nomanual-type",
				},
			},
		},
		Spec: batchv1.JobSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "test", Image: "test:latest"},
					},
					RestartPolicy: corev1.RestartPolicyNever,
				},
			},
		},
	}

	jobBytes, err := json.Marshal(job)
	require.NoError(t, err)

	admissionReview := admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{
			Kind:       "AdmissionReview",
			APIVersion: "admission.k8s.io/v1",
		},
		Request: &admissionv1.AdmissionRequest{
			UID:       types.UID("test-uid-manual-nomanual"),
			Operation: admissionv1.Create,
			Kind: metav1.GroupVersionKind{
				Group:   "batch",
				Version: "v1",
				Kind:    "Job",
			},
			Object: runtime.RawExtension{Raw: jobBytes},
		},
	}

	response := callValidate(t, webhook, admissionReview)

	require.NotNil(t, response.Response)
	assert.False(t, response.Response.Allowed)
	require.NotNil(t, response.Response.Result)
	assert.Equal(t, metav1.StatusReasonForbidden, response.Response.Result.Reason)
	assert.Contains(t, response.Response.Result.Message, "manual run is disabled")
}

// TestAdmissionWebhook_RawJob_Rejected checks that a "bare" plain Job
// (owner + job_type, without an ownerReference to a CronJob and without trigger-by=api) is rejected.
func TestAdmissionWebhook_RawJob_Rejected(t *testing.T) {
	webhook, _ := setupValidatingWebhookTest(t)

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "raw-job",
			Namespace: conf.Config.Kubernetes.Namespace,
			Labels: map[string]string{
				"owner":    "kretto",
				"job_type": "test-type",
			},
		},
		Spec: batchv1.JobSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "test", Image: "test:latest"},
					},
					RestartPolicy: corev1.RestartPolicyNever,
				},
			},
		},
	}

	jobBytes, err := json.Marshal(job)
	require.NoError(t, err)

	admissionReview := admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{
			Kind:       "AdmissionReview",
			APIVersion: "admission.k8s.io/v1",
		},
		Request: &admissionv1.AdmissionRequest{
			UID:       types.UID("test-uid-raw-job"),
			Operation: admissionv1.Create,
			Kind: metav1.GroupVersionKind{
				Group:   "batch",
				Version: "v1",
				Kind:    "Job",
			},
			Object: runtime.RawExtension{Raw: jobBytes},
		},
	}

	response := callValidate(t, webhook, admissionReview)

	require.NotNil(t, response.Response)
	assert.False(t, response.Response.Allowed)
	require.NotNil(t, response.Response.Result)
	assert.Equal(t, metav1.StatusReasonForbidden, response.Response.Result.Reason)
	assert.Contains(t, response.Response.Result.Message, "API, Redis or CronJob")
}

// TestAdmissionWebhook_RedisJob_AllowedWithoutDoubleLimit checks that a Job
// created by the worker from direct Redis (trigger-by=redis) passes without
// a repeated limit check.
func TestAdmissionWebhook_RedisJob_AllowedWithoutDoubleLimit(t *testing.T) {
	webhook, _ := setupValidatingWebhookTest(t)

	// Fill the test-type limit so CanAcquire returns false.
	require.True(t, testLimiter(t, webhook).Acquire("test-type", "test-type-6", 1))
	require.True(t, testLimiter(t, webhook).Acquire("test-type", "test-type-7", 1))
	require.False(t, testLimiter(t, webhook).CanAcquire("test-type", 1))

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "redis-job",
			Namespace: conf.Config.Kubernetes.Namespace,
			Labels: map[string]string{
				"owner":      "kretto",
				"job_type":   "test-type",
				"trigger-by": contracts.TriggerRedis,
			},
		},
		Spec: batchv1.JobSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "test", Image: "test:latest"},
					},
					RestartPolicy: corev1.RestartPolicyNever,
				},
			},
		},
	}

	jobBytes, err := json.Marshal(job)
	require.NoError(t, err)

	admissionReview := admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{
			Kind:       "AdmissionReview",
			APIVersion: "admission.k8s.io/v1",
		},
		Request: &admissionv1.AdmissionRequest{
			UID:       types.UID("test-uid-redis-job"),
			Operation: admissionv1.Create,
			Kind: metav1.GroupVersionKind{
				Group:   "batch",
				Version: "v1",
				Kind:    "Job",
			},
			Object: runtime.RawExtension{Raw: jobBytes},
		},
	}

	response := callValidate(t, webhook, admissionReview)

	require.NotNil(t, response.Response)
	assert.True(t, response.Response.Allowed, "a redis Job must not be re-checked against the limit")
	assert.Nil(t, response.Response.Result)
}

// TestAdmissionWebhook_ApiJob_AllowedWithoutDoubleLimit checks that a Job
// created by our worker (trigger-by=api) passes without a repeated limit check.
func TestAdmissionWebhook_ApiJob_AllowedWithoutDoubleLimit(t *testing.T) {
	webhook, _ := setupValidatingWebhookTest(t)

	// Fill the test-type limit so CanAcquire returns false.
	require.True(t, testLimiter(t, webhook).Acquire("test-type", "test-type-9", 1))
	require.True(t, testLimiter(t, webhook).Acquire("test-type", "test-type-10", 1))
	require.False(t, testLimiter(t, webhook).CanAcquire("test-type", 1))

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "api-job",
			Namespace: conf.Config.Kubernetes.Namespace,
			Labels: map[string]string{
				"owner":      "kretto",
				"job_type":   "test-type",
				"trigger-by": contracts.TriggerAPI,
			},
		},
		Spec: batchv1.JobSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "test", Image: "test:latest"},
					},
					RestartPolicy: corev1.RestartPolicyNever,
				},
			},
		},
	}

	jobBytes, err := json.Marshal(job)
	require.NoError(t, err)

	admissionReview := admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{
			Kind:       "AdmissionReview",
			APIVersion: "admission.k8s.io/v1",
		},
		Request: &admissionv1.AdmissionRequest{
			UID:       types.UID("test-uid-api-job"),
			Operation: admissionv1.Create,
			Kind: metav1.GroupVersionKind{
				Group:   "batch",
				Version: "v1",
				Kind:    "Job",
			},
			Object: runtime.RawExtension{Raw: jobBytes},
		},
	}

	response := callValidate(t, webhook, admissionReview)

	require.NotNil(t, response.Response)
	assert.True(t, response.Response.Allowed, "an api Job must not be re-checked against the limit")
	assert.Nil(t, response.Response.Result)
}

// TestAdmissionWebhook_ManualRunCronJob_AllowedWithoutDoubleLimit checks that a Job
// from a manual CronJob run (trigger-by=api + ownerReference to a CronJob) passes
// without a repeated limit check — the worker already reserved the slot via Acquire.
func TestAdmissionWebhook_ManualRunCronJob_AllowedWithoutDoubleLimit(t *testing.T) {
	webhook, _ := setupValidatingWebhookTest(t)

	// Fill the test-type limit so CanAcquire returns false.
	require.True(t, testLimiter(t, webhook).Acquire("test-type", "test-type-12", 1))
	require.True(t, testLimiter(t, webhook).Acquire("test-type", "test-type-13", 1))
	require.False(t, testLimiter(t, webhook).CanAcquire("test-type", 1))

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cronjob-manual-run-job",
			Namespace: conf.Config.Kubernetes.Namespace,
			Labels: map[string]string{
				"owner":      "kretto",
				"job_type":   "test-type",
				"trigger-by": contracts.TriggerAPI,
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "batch/v1",
					Kind:       "CronJob",
					Name:       "cronjob-test-type",
					UID:        types.UID("test-uid-cronjob-owner"),
				},
			},
		},
		Spec: batchv1.JobSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "test", Image: "test:latest"},
					},
					RestartPolicy: corev1.RestartPolicyNever,
				},
			},
		},
	}

	jobBytes, err := json.Marshal(job)
	require.NoError(t, err)

	admissionReview := admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{
			Kind:       "AdmissionReview",
			APIVersion: "admission.k8s.io/v1",
		},
		Request: &admissionv1.AdmissionRequest{
			UID:       types.UID("test-uid-cronjob-manual-run"),
			Operation: admissionv1.Create,
			Kind: metav1.GroupVersionKind{
				Group:   "batch",
				Version: "v1",
				Kind:    "Job",
			},
			Object: runtime.RawExtension{Raw: jobBytes},
		},
	}

	response := callValidate(t, webhook, admissionReview)

	require.NotNil(t, response.Response)
	assert.True(t, response.Response.Allowed, "a manual CronJob Job (trigger-by=api + ownerReference) must not be re-checked against the limit")
	assert.Nil(t, response.Response.Result)
}

// TestAdmissionWebhook_ManualTriggerCronJob_AllowedWithoutDoubleLimit checks that a Job
// from a manual CronJob run, created by the worker (trigger-by=manual + ownerReference to a CronJob,
// without the cronjob.kubernetes.io/instantiate annotation), passes without a repeated limit check —
// the worker already reserved the slot via Acquire.
func TestAdmissionWebhook_ManualTriggerCronJob_AllowedWithoutDoubleLimit(t *testing.T) {
	webhook, _ := setupValidatingWebhookTest(t)

	// Fill the test-type limit so CanAcquire returns false.
	require.True(t, testLimiter(t, webhook).Acquire("test-type", "test-type-15", 1))
	require.True(t, testLimiter(t, webhook).Acquire("test-type", "test-type-16", 1))
	require.False(t, testLimiter(t, webhook).CanAcquire("test-type", 1))

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cronjob-manual-trigger-job",
			Namespace: conf.Config.Kubernetes.Namespace,
			Labels: map[string]string{
				"owner":      "kretto",
				"job_type":   "test-type",
				"trigger-by": contracts.TriggerManual,
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "batch/v1",
					Kind:       "CronJob",
					Name:       "cronjob-test-type",
					UID:        types.UID("test-uid-cronjob-manual-trigger"),
				},
			},
		},
		Spec: batchv1.JobSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "test", Image: "test:latest"},
					},
					RestartPolicy: corev1.RestartPolicyNever,
				},
			},
		},
	}

	jobBytes, err := json.Marshal(job)
	require.NoError(t, err)

	admissionReview := admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{
			Kind:       "AdmissionReview",
			APIVersion: "admission.k8s.io/v1",
		},
		Request: &admissionv1.AdmissionRequest{
			UID:       types.UID("test-uid-cronjob-manual-trigger-review"),
			Operation: admissionv1.Create,
			Kind: metav1.GroupVersionKind{
				Group:   "batch",
				Version: "v1",
				Kind:    "Job",
			},
			Object: runtime.RawExtension{Raw: jobBytes},
		},
	}

	response := callValidate(t, webhook, admissionReview)

	require.NotNil(t, response.Response)
	assert.True(t, response.Response.Allowed, "a manual CronJob Job (trigger-by=manual + ownerReference) must not be re-checked against the limit")
	assert.Nil(t, response.Response.Result)
}

// TestAdmissionWebhook_ValidateJob_NoJobTypeLabel checks that the webhook rejects a job without the job_type label
func TestAdmissionWebhook_ValidateJob_NoJobTypeLabel(t *testing.T) {
	webhook, _ := setupValidatingWebhookTest(t)

	admissionReview := createAdmissionReview(t, "test-job-no-type", "", true)

	response := callValidate(t, webhook, admissionReview)

	assert.NotNil(t, response.Response)
	assert.False(t, response.Response.Allowed)
}

// TestAdmissionWebhook_ValidateJob_ApiJobWithoutCronJobOwner allows a Job
// created via the API (trigger-by=api) without an ownerReference to a CronJob.
func TestAdmissionWebhook_ValidateJob_ApiJobWithoutCronJobOwner(t *testing.T) {
	webhook, _ := setupValidatingWebhookTest(t)

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "api-job-no-cronowner",
			Namespace: conf.Config.Kubernetes.Namespace,
			Labels: map[string]string{
				"owner":      "kretto",
				"job_type":   "test-type",
				"trigger-by": contracts.TriggerAPI,
			},
		},
		Spec: batchv1.JobSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "test", Image: "test:latest"},
					},
					RestartPolicy: corev1.RestartPolicyNever,
				},
			},
		},
	}

	jobBytes, err := json.Marshal(job)
	require.NoError(t, err)

	admissionReview := admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{
			Kind:       "AdmissionReview",
			APIVersion: "admission.k8s.io/v1",
		},
		Request: &admissionv1.AdmissionRequest{
			UID:       types.UID("test-uid-api-no-cronowner"),
			Operation: admissionv1.Create,
			Kind: metav1.GroupVersionKind{
				Group:   "batch",
				Version: "v1",
				Kind:    "Job",
			},
			Object: runtime.RawExtension{Raw: jobBytes},
		},
	}

	response := callValidate(t, webhook, admissionReview)

	assert.NotNil(t, response.Response)
	assert.True(t, response.Response.Allowed)
}

// TestAdmissionWebhook_NonJobKind_Allowed checks that the handler lets non-Job objects
// through: validation concerns only Jobs, and the webhook configuration may expand.
// (One thing the handler no longer checks is the absence of the request field: an empty
// AdmissionReview is rejected by the controller-runtime decoder before Handle is called.)
func TestAdmissionWebhook_NonJobKind_Allowed(t *testing.T) {
	webhook, _ := setupValidatingWebhookTest(t)

	response := callValidate(t, webhook, admissionv1.AdmissionReview{
		Request: &admissionv1.AdmissionRequest{
			UID:       types.UID("test-uid-non-job"),
			Operation: admissionv1.Create,
			Kind:      metav1.GroupVersionKind{Group: "batch", Version: "v1", Kind: "CronJob"},
		},
	})

	require.NotNil(t, response.Response)
	assert.True(t, response.Response.Allowed)
	assert.Equal(t, types.UID("test-uid-non-job"), response.Response.UID)
	assert.Nil(t, response.Response.Result, "an Allowed response carries no Result — same as the former HTTP handler")
}

// TestAdmissionWebhook_ValidateJobLimits_CronJobNilParams checks that an action
// with a Cron config and nil Params (no params section) does not panic
// on a manual run via kubectl.
func TestAdmissionWebhook_ValidateJobLimits_CronJobNilParams(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "cron-nil-params-type"},
			Spec: v1alpha1.ActionSpec{
				Cron: &v1alpha1.CronConfig{Schedule: "*/5 * * * *"},
			},
		},
	})

	k8s := testutil_k8s.NewTestK8s(t)
	clientSet := k8s.Client
	actionProvider := testutil.NewTestActionProvider(config, clientSet)

	limiter := limiter.NewTaskLimiter(0)
	// Do not call limiter.Init because it accesses Params.Limit of an action
	// with nil Params. Register the action manually.
	limiter.AddAction("cron-nil-params-type")

	webhook := NewValidatingWebhook(hotvalue.New(limiter), actionProvider, nil, testutil_observability.NewTestMetrics(t), testutil.NewTestLogger(t))

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cron-nil-params-job",
			Namespace: conf.Config.Kubernetes.Namespace,
			Labels: map[string]string{
				"job_type": "cron-nil-params-type",
			},
			Annotations: map[string]string{
				"cronjob.kubernetes.io/instantiate": kube.CronJobInstantiateManual,
			},
		},
	}

	allowed, _, _ := webhook.validateJobLimits(job)
	assert.True(t, allowed, "an action with Cron and nil Params must not panic")

	t.Cleanup(func() {
		k8s.Cleanup()
		config.Cleanup()
	})
}

// callValidate runs one admission request through the handler and returns the response
// as an AdmissionReview — this way the test asserts stay the same although the HTTP wrapper
// (AdmissionReview in the body, response codes) is gone from the handler.
func callValidate(t *testing.T, handler *validatingAdmissionWebhook, review admissionv1.AdmissionReview) admissionv1.AdmissionReview {
	t.Helper()

	require.NotNil(t, review.Request, "the test AdmissionReview must have a Request")

	resp := handler.Handle(context.Background(), admission.Request{AdmissionRequest: *review.Request})

	return admissionv1.AdmissionReview{Response: &resp.AdmissionResponse}
}

// testLimiter returns the limiter from the hotvalue of the test handler.
func testLimiter(t *testing.T, handler *validatingAdmissionWebhook) *limiter.Limiter {
	t.Helper()

	value, ok := handler.limiter.Get()
	require.True(t, ok, "in tests the limiter must already be applied")

	return value
}

// createCronJobOwnedReview builds an AdmissionReview for a Job owned by a CronJob
// (ownerReference) — only such input reaches the limit checks.
func createCronJobOwnedReview(t *testing.T, jobName, jobType string, manual bool) admissionv1.AdmissionReview {
	t.Helper()

	annotations := map[string]string{}
	if manual {
		annotations["cronjob.kubernetes.io/instantiate"] = kube.CronJobInstantiateManual
	}

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:        jobName,
			Namespace:   conf.Config.Kubernetes.Namespace,
			Labels:      map[string]string{"owner": "kretto", "job_type": jobType},
			Annotations: annotations,
			OwnerReferences: []metav1.OwnerReference{
				{APIVersion: "batch/v1", Kind: "CronJob", Name: "test-cronjob"},
			},
		},
		Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers:    []corev1.Container{{Name: "test", Image: "test:latest"}},
			RestartPolicy: corev1.RestartPolicyNever,
		}}},
	}

	jobBytes, err := json.Marshal(job)
	require.NoError(t, err)

	return admissionv1.AdmissionReview{Request: &admissionv1.AdmissionRequest{
		UID:       types.UID("test-uid-" + jobName),
		Operation: admissionv1.Create,
		Kind:      metav1.GroupVersionKind{Group: "batch", Version: "v1", Kind: "Job"},
		Object:    runtime.RawExtension{Raw: jobBytes},
	}}
}

// TestAdmissionWebhook_NotReadyDenies — a guard for the fail-closed behavior: while the late-binding
// dependency (limiter) is not applied, a Job is NOT let through "blindly".
// The control case with a filled value proves the test does not fail from "deny everything".
//
// Route: empty limiter hotvalue -> deny "dispatcher is not ready yet"; applied -> allow
func TestAdmissionWebhook_NotReadyDenies(t *testing.T) {
	base, _ := setupValidatingWebhookTest(t) // config + initialized limiter

	metrics := testutil_observability.NewTestMetrics(t)
	logger := testutil.NewTestLogger(t)

	t.Run("limiter is not loaded", func(t *testing.T) {
		webhook := NewValidatingWebhook(
			hotvalue.NewEmpty[*limiter.Limiter](),
			base.actions,
			nil, metrics, logger,
		)

		response := callValidate(t, webhook, createCronJobOwnedReview(t, "test-job-no-limiter", "test-type", false))

		require.NotNil(t, response.Response)
		assert.False(t, response.Response.Allowed)
		require.NotNil(t, response.Response.Result)
		assert.Contains(t, response.Response.Result.Message, "dispatcher is not ready yet")
	})

	t.Run("control: dependencies loaded", func(t *testing.T) {
		response := callValidate(t, base, createCronJobOwnedReview(t, "test-job-ready", "test-type", true))

		require.NotNil(t, response.Response)
		assert.True(t, response.Response.Allowed, "with filled dependencies the Job passes — the deny above is not a blanket deny")
	})
}

// TestAdmissionWebhook_ValidateJob_GlobalBudgetReached — with the platform pod ceiling exhausted,
// the webhook rejects the Job and explains why: the global budget, not the Action limit.
func TestAdmissionWebhook_ValidateJob_GlobalBudgetReached(t *testing.T) {
	webhook, _ := setupValidatingWebhookTest(t)

	capped := limiter.NewTaskLimiter(3)
	capped.UpdateActionCache("test-type", ptr.To(int32(2)))
	capped.UpdateActionCache("zero-limit-type", ptr.To(int32(0)))
	webhook.limiter.Store(capped)

	// test-type (limit=2) takes 2 pods, zero-limit-type (limit=0) takes 1 more: budget 3 is exhausted
	require.True(t, capped.Acquire("test-type", "job-a", 2))
	require.True(t, capped.Acquire("zero-limit-type", "job-b", 1))
	require.Equal(t, contracts.LimitRejectionGlobalLimit, capped.AcquireRejection("zero-limit-type", 1).Reason)

	admissionReview := createAdmissionReview(t, "test-job", "zero-limit-type", true)

	response := callValidate(t, webhook, admissionReview)

	require.NotNil(t, response.Response)
	assert.False(t, response.Response.DeepCopy().Allowed)
	require.NotNil(t, response.Response.Result)
	assert.Contains(t, response.Response.Result.Message, "platform pod budget is exhausted")
	assert.Contains(t, response.Response.Result.Message, "3 of 3")
}
