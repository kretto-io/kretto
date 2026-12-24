package cronjobimport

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

	"github.com/kretto-io/kretto/internal/actionrules"
	kube "github.com/kretto-io/kretto/kubernetes"
)

// validCronJob returns a minimally valid CronJob for tests.
func validCronJob() *batchv1.CronJob {
	return &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cronjob-report",
			Namespace: "dispatcher",
		},
		Spec: batchv1.CronJobSpec{
			Schedule: "*/5 * * * *",
			JobTemplate: batchv1.JobTemplateSpec{
				Spec: batchv1.JobSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							RestartPolicy: corev1.RestartPolicyNever,
							Containers: []corev1.Container{
								{Name: "main", Image: "alpine:3.20"},
							},
						},
					},
				},
			},
		},
	}
}

// TestCronJobToAction_FullMapping checks the full mapping of supported CronJob fields into an Action.
//
// All fields are checked at once: schedule/timeZone/concurrencyPolicy, suspend→enabled,
// backoffLimit/activeDeadlineSeconds/ttlSecondsAfterFinished, container, initContainers,
// imagePullSecrets, nodeSelector, volumes, name derivation from "cronjob-<name>", TypeMeta and Namespace.
func TestCronJobToAction_FullMapping(t *testing.T) {
	cj := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cronjob-report",
			Namespace: "dispatcher",
		},
		Spec: batchv1.CronJobSpec{
			Schedule:          "*/5 * * * *",
			TimeZone:          ptr.To("Europe/Moscow"),
			ConcurrencyPolicy: batchv1.ForbidConcurrent,
			Suspend:           ptr.To(true),
			JobTemplate: batchv1.JobTemplateSpec{
				Spec: batchv1.JobSpec{
					BackoffLimit:            ptr.To(int32(3)),
					ActiveDeadlineSeconds:   ptr.To(int64(600)),
					TTLSecondsAfterFinished: ptr.To(int32(120)),
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							RestartPolicy: corev1.RestartPolicyNever,
							InitContainers: []corev1.Container{
								{Name: "init", Image: "busybox:1.36"},
							},
							Containers: []corev1.Container{
								{
									Name:            "main",
									Image:           "alpine:3.20",
									Command:         []string{"/bin/sh"},
									Args:            []string{"-c", "echo hi"},
									ImagePullPolicy: corev1.PullIfNotPresent,
								},
							},
							ImagePullSecrets: []corev1.LocalObjectReference{{Name: "regcred"}},
							NodeSelector:     map[string]string{"disk": "ssd"},
							Volumes: []corev1.Volume{
								{Name: "data", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
							},
						},
					},
				},
			},
		},
	}

	action, loss, err := CronJobToAction(cj, Options{DefaultLimit: 5, ManualRun: true})
	require.NoError(t, err)
	require.NotNil(t, action)
	require.NotNil(t, loss)
	assert.True(t, loss.Empty())

	assert.Equal(t, "Action", action.Kind)
	assert.Equal(t, "kretto.io/v1alpha1", action.APIVersion)
	assert.Equal(t, "report", action.Name)
	assert.Equal(t, "dispatcher", action.Namespace)

	require.NotNil(t, action.Spec.Cron)
	assert.Equal(t, "*/5 * * * *", action.Spec.Cron.Schedule)
	assert.Equal(t, "Europe/Moscow", action.Spec.Cron.TimeZone)
	assert.Equal(t, string(batchv1.ForbidConcurrent), action.Spec.Cron.ConcurrencyPolicy)

	require.NotNil(t, action.Spec.Params)
	assert.False(t, action.Spec.Params.Enabled)
	assert.Equal(t, int32(5), action.Spec.Params.Limit)
	assert.True(t, action.Spec.Params.ManualRun)

	require.NotNil(t, action.Spec.Spec)
	assert.Equal(t, int32(3), *action.Spec.Spec.BackoffLimit)
	assert.Equal(t, int64(600), action.Spec.Spec.ActiveDeadlineSeconds)
	assert.Equal(t, int32(120), action.Spec.Spec.TTLSecondsAfterFinished)

	require.Len(t, action.Spec.Spec.InitContainers, 1)
	assert.Equal(t, "init", action.Spec.Spec.InitContainers[0].Name)
	assert.Equal(t, "busybox:1.36", action.Spec.Spec.InitContainers[0].Image)

	require.NotNil(t, action.Spec.Spec.Container)
	assert.Equal(t, "main", action.Spec.Spec.Container.Name)
	assert.Equal(t, "alpine:3.20", action.Spec.Spec.Container.Image)
	assert.Equal(t, []string{"/bin/sh"}, action.Spec.Spec.Container.Command)
	assert.Equal(t, []string{"-c", "echo hi"}, action.Spec.Spec.Container.Args)
	assert.Equal(t, corev1.PullIfNotPresent, action.Spec.Spec.Container.ImagePullPolicy)

	require.Len(t, action.Spec.Spec.ImagePullSecrets, 1)
	assert.Equal(t, "regcred", action.Spec.Spec.ImagePullSecrets[0].Name)
	assert.Equal(t, map[string]string{"disk": "ssd"}, action.Spec.Spec.NodeSelector)

	require.Len(t, action.Spec.Spec.Volumes, 1)
	assert.Equal(t, "data", action.Spec.Spec.Volumes[0].Name)
	assert.NotNil(t, action.Spec.Spec.Volumes[0].EmptyDir)
}

// TestCronJobToAction_NameDerivation checks deriving the Action name from the CronJob name.
//
// Scenarios:
// 1. The "cronjob-" prefix is stripped
// 2. A name without the prefix stays as is
// 3. An explicitly set Options.ActionName has priority
func TestCronJobToAction_NameDerivation(t *testing.T) {
	tests := []struct {
		name     string
		cronName string
		optsName string
		wantName string
	}{
		{name: "strips cronjob prefix", cronName: "cronjob-report", wantName: "report"},
		{name: "no prefix kept as-is", cronName: "report", wantName: "report"},
		{name: "custom name wins", cronName: "cronjob-report", optsName: "custom", wantName: "custom"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cj := validCronJob()
			cj.Name = tt.cronName

			action, _, err := CronJobToAction(cj, Options{ActionName: tt.optsName})
			require.NoError(t, err)
			assert.Equal(t, tt.wantName, action.Name)
		})
	}
}

// TestCronJobToAction_Errors checks hard conversion errors.
//
// Scenarios:
// 1. nil cronjob
// 2. The Action name cannot be derived (the CronJob is named "cronjob-")
// 3. No containers in the template
func TestCronJobToAction_Errors(t *testing.T) {
	tests := []struct {
		name string
		cj   *batchv1.CronJob
	}{
		{name: "nil cronjob", cj: nil},
		{
			name: "empty derived name",
			cj: func() *batchv1.CronJob {
				cj := validCronJob()
				cj.Name = "cronjob-"
				return cj
			}(),
		},
		{
			name: "no containers",
			cj: func() *batchv1.CronJob {
				cj := validCronJob()
				cj.Spec.JobTemplate.Spec.Template.Spec.Containers = nil
				return cj
			}(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			action, loss, err := CronJobToAction(tt.cj, Options{})
			assert.Error(t, err)
			assert.Nil(t, action)
			assert.Nil(t, loss)
		})
	}
}

// TestCronJobToAction_LossReport checks that unsupported fields get into the LossReport.
//
// Scenarios (one CronJob with all "losses" at once):
// startingDeadlineSeconds, history limits, completionMode: Indexed,
// restartPolicy=OnFailure, an extra container, the container workingDir, a CSI volume.
// parallelism/completions are no longer considered losses — they are transferred into the Action.
func TestCronJobToAction_LossReport(t *testing.T) {
	indexedMode := batchv1.IndexedCompletion

	cj := validCronJob()
	cj.Spec.StartingDeadlineSeconds = ptr.To(int64(300))
	cj.Spec.SuccessfulJobsHistoryLimit = ptr.To(int32(5))
	cj.Spec.FailedJobsHistoryLimit = ptr.To(int32(3))
	cj.Spec.JobTemplate.Spec.Parallelism = ptr.To(int32(2))
	cj.Spec.JobTemplate.Spec.Completions = ptr.To(int32(3))
	cj.Spec.JobTemplate.Spec.CompletionMode = &indexedMode
	cj.Spec.JobTemplate.Spec.Template.Spec.RestartPolicy = corev1.RestartPolicyOnFailure
	cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].WorkingDir = "/work"
	cj.Spec.JobTemplate.Spec.Template.Spec.Containers = append(
		cj.Spec.JobTemplate.Spec.Template.Spec.Containers,
		corev1.Container{Name: "sidecar", Image: "busybox"},
	)
	cj.Spec.JobTemplate.Spec.Template.Spec.Volumes = []corev1.Volume{
		{Name: "v-csi", VolumeSource: corev1.VolumeSource{CSI: &corev1.CSIVolumeSource{Driver: "secrets.example.com"}}},
	}

	_, loss, err := CronJobToAction(cj, Options{})
	require.NoError(t, err)
	require.NotNil(t, loss)
	assert.False(t, loss.Empty())

	expected := []string{
		`container "main": unsupported fields dropped: workingDir`,
		`cronjob "cronjob-report": 1 extra containers dropped (Action supports a single container)`,
		`cronjob "cronjob-report": volume "v-csi": unsupported volume sources: csi`,
		`cronjob "cronjob-report": startingDeadlineSeconds not supported`,
		`cronjob "cronjob-report": successfulJobsHistoryLimit not supported`,
		`cronjob "cronjob-report": failedJobsHistoryLimit not supported`,
		`cronjob "cronjob-report": completionMode "Indexed" not supported`,
		`cronjob "cronjob-report": restartPolicy "OnFailure" not supported (Action always uses Never)`,
	}

	assert.ElementsMatch(t, expected, loss.Messages())
}

// TestCronJobToAction_RoundTrip checks the consistency of CronJobToAction and PrepareCronJob:
// the key CronJob fields are preserved after the forward and reverse conversion.
func TestCronJobToAction_RoundTrip(t *testing.T) {
	cj := validCronJob()
	cj.Spec.Schedule = "0 2 * * *"
	cj.Spec.JobTemplate.Spec.BackoffLimit = ptr.To(int32(4))
	cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Image = "busybox:1.36"
	cj.Spec.JobTemplate.Spec.Template.Spec.ServiceAccountName = "report-sa"

	action, _, err := CronJobToAction(cj, Options{DefaultLimit: 7})
	require.NoError(t, err)

	ownerRef := metav1.OwnerReference{APIVersion: "apps/v1", Kind: "Deployment", Name: "kretto", UID: "uid-123"}
	roundTripped, err := kube.PrepareCronJob(context.Background(), action.Name, action.Spec, ownerRef)
	require.NoError(t, err)
	require.NotNil(t, roundTripped)

	assert.Equal(t, "0 2 * * *", roundTripped.Spec.Schedule)
	require.NotNil(t, roundTripped.Spec.JobTemplate.Spec.BackoffLimit)
	assert.Equal(t, int32(4), *roundTripped.Spec.JobTemplate.Spec.BackoffLimit)
	assert.Equal(t, "report-sa", roundTripped.Spec.JobTemplate.Spec.Template.Spec.ServiceAccountName)

	containers := roundTripped.Spec.JobTemplate.Spec.Template.Spec.Containers
	require.Len(t, containers, 1)
	assert.Equal(t, "main", containers[0].Name)
	assert.Equal(t, "busybox:1.36", containers[0].Image)
}

// TestCronJobToAction_ServiceAccountName checks that serviceAccountName
// from the CronJob pod spec is transferred into the Action.
func TestCronJobToAction_ServiceAccountName(t *testing.T) {
	cj := validCronJob()
	cj.Spec.JobTemplate.Spec.Template.Spec.ServiceAccountName = "report-sa"

	action, loss, err := CronJobToAction(cj, Options{})
	require.NoError(t, err)
	require.NotNil(t, action)
	require.NotNil(t, loss)
	assert.True(t, loss.Empty())

	require.NotNil(t, action.Spec.Spec)
	assert.Equal(t, "report-sa", action.Spec.Spec.ServiceAccountName)
}

// TestCronJobToAction_AppliesDefaults checks that the manifest already contains
// the values that CRD/defaulting would otherwise add.
func TestCronJobToAction_AppliesDefaults(t *testing.T) {
	action, loss, err := CronJobToAction(validCronJob(), Options{})
	require.NoError(t, err)
	require.NotNil(t, action)
	require.NotNil(t, loss)
	assert.True(t, loss.Empty())

	require.NotNil(t, action.Spec.Params)
	assert.Equal(t, actionrules.ParamsLimit, action.Spec.Params.Limit)
	assert.Equal(t, actionrules.TTLMaxAge, action.Spec.Params.TTL.MaxAge.Duration)
	assert.Equal(t, actionrules.TTLMaxItems, action.Spec.Params.TTL.MaxItems)

	require.NotNil(t, action.Spec.Cron)
	assert.Equal(t, actionrules.CronConcurrencyPolicy, action.Spec.Cron.ConcurrencyPolicy)

	require.NotNil(t, action.Spec.Spec)
	assert.Equal(t, actionrules.ActiveDeadlineSeconds, action.Spec.Spec.ActiveDeadlineSeconds)
	// backoffLimit gets into the manifest explicitly: "not set in the CronJob" = Kubernetes default 6.
	require.NotNil(t, action.Spec.Spec.BackoffLimit)
	assert.Equal(t, actionrules.BackoffLimit, *action.Spec.Spec.BackoffLimit)
	assert.Equal(t, actionrules.TTLSecondsAfterFinished, action.Spec.Spec.TTLSecondsAfterFinished)
	require.NotNil(t, action.Spec.Spec.Container)
	assert.Equal(t, actionrules.ImagePullPolicy, action.Spec.Spec.Container.ImagePullPolicy)
}

// TestCronJobToAction_KeepsExplicitZeroBackoffLimit — an explicit backoffLimit: 0
// in the CronJob ("no retries") is transferred into the Action as zero, not as default 6.
func TestCronJobToAction_KeepsExplicitZeroBackoffLimit(t *testing.T) {
	cj := validCronJob()
	cj.Spec.JobTemplate.Spec.BackoffLimit = ptr.To(int32(0))

	action, loss, err := CronJobToAction(cj, Options{})
	require.NoError(t, err)
	require.NotNil(t, action)
	require.NotNil(t, loss)

	require.NotNil(t, action.Spec.Spec)
	require.NotNil(t, action.Spec.Spec.BackoffLimit)
	assert.Equal(t, int32(0), *action.Spec.Spec.BackoffLimit)
}

// TestCronJobToAction_RejectsInvalidTTLDefaults checks that invalid TTL import defaults fail the
// conversion instead of being clamped or silently dropped.
func TestCronJobToAction_RejectsInvalidTTLDefaults(t *testing.T) {
	tests := []struct {
		name string
		opts Options
	}{
		{
			name: "negative max age",
			opts: Options{TTLMaxAge: -time.Second},
		},
		{
			name: "max age over limit",
			opts: Options{TTLMaxAge: actionrules.MaxTTLMaxAge + time.Second},
		},
		{
			name: "negative max items",
			opts: Options{TTLMaxItems: -1},
		},
		{
			name: "max items over limit",
			opts: Options{TTLMaxItems: actionrules.MaxTTLMaxItems + 1},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := CronJobToAction(validCronJob(), tt.opts)
			require.Error(t, err)
		})
	}
}

// TestDeref checks dereferencing a pointer with a zero value for nil.
func TestDeref(t *testing.T) {
	assert.Equal(t, int32(0), deref[int32](nil))
	assert.Equal(t, int32(5), deref(ptr.To(int32(5))))
	assert.Equal(t, "", deref[string](nil))
	assert.Equal(t, "x", deref(ptr.To("x")))
}
