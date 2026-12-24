package k8s

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

func baseCronActionSpec(concurrencyPolicy string) actionv1.ActionSpec {
	return actionv1.ActionSpec{
		Params: &actionv1.ParamsConfig{
			Enabled: true,
		},
		Cron: &actionv1.CronConfig{
			Schedule:          "*/5 * * * *",
			TimeZone:          "UTC",
			ConcurrencyPolicy: concurrencyPolicy,
		},
		Spec: &actionv1.SpecConfig{
			Container: &actionv1.Container{
				Name:  "main-container",
				Image: "example/image:latest",
			},
		},
	}
}

// TestPrepareCronJob_ConcurrencyPolicy checks the mapping of the Action concurrencyPolicy to the
// Kubernetes CronJob policy (Allow/Forbid/Replace); an empty value is left to the Kubernetes
// default.
func TestPrepareCronJob_ConcurrencyPolicy(t *testing.T) {
	tests := []struct {
		name              string
		concurrencyPolicy string
		expected          batchv1.ConcurrencyPolicy
	}{
		{
			name:              "empty policy leaves default",
			concurrencyPolicy: "",
			expected:          "",
		},
		{
			name:              "Allow policy",
			concurrencyPolicy: v1alpha1.ConcurrencyPolicyAllow,
			expected:          batchv1.AllowConcurrent,
		},
		{
			name:              "Forbid policy",
			concurrencyPolicy: v1alpha1.ConcurrencyPolicyForbid,
			expected:          batchv1.ForbidConcurrent,
		},
		{
			name:              "Replace policy",
			concurrencyPolicy: v1alpha1.ConcurrencyPolicyReplace,
			expected:          batchv1.ReplaceConcurrent,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ownerRef := metav1.OwnerReference{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "kretto",
				UID:        "test-uid",
			}

			cronJob, err := PrepareCronJob(
				context.Background(),
				"test-action",
				baseCronActionSpec(tt.concurrencyPolicy),
				ownerRef,
			)
			require.NoError(t, err)

			assert.Equal(t, tt.expected, cronJob.Spec.ConcurrencyPolicy)
		})
	}
}

// TestPrepareCronJob_Timezone checks that the CronJob is pinned to UTC and the Job pods use
// RestartPolicy=Never, so a schedule means the same instant regardless of the cluster zone.
func TestPrepareCronJob_Timezone(t *testing.T) {
	ownerRef := metav1.OwnerReference{
		APIVersion: "apps/v1",
		Kind:       "Deployment",
		Name:       "kretto",
		UID:        "test-uid",
	}

	cronJob, err := PrepareCronJob(context.Background(), "test-action", baseCronActionSpec(""), ownerRef)
	require.NoError(t, err)

	require.NotNil(t, cronJob.Spec.TimeZone)
	assert.Equal(t, "UTC", *cronJob.Spec.TimeZone)
	assert.Equal(t, corev1.RestartPolicyNever, cronJob.Spec.JobTemplate.Spec.Template.Spec.RestartPolicy)
}

// TestPrepareCronJob_Sidecars checks that sidecars render into init containers
// with restartPolicy Always (after regular init containers), and terminationGracePeriodSeconds
// is passed into the pod spec.
func TestPrepareCronJob_Sidecars(t *testing.T) {
	setSidecarsEnabled(t, 29, nil)

	grace := int64(10)
	spec := baseCronActionSpec("")
	spec.Spec.InitContainers = []actionv1.Container{
		{Name: "init", Image: "example/init:latest"},
	}
	spec.Spec.Sidecars = []actionv1.Container{
		{Name: "watcher", Image: "example/watcher:latest"},
	}
	spec.Spec.TerminationGracePeriodSeconds = &grace

	ownerRef := metav1.OwnerReference{
		APIVersion: "apps/v1",
		Kind:       "Deployment",
		Name:       "kretto",
		UID:        "test-uid",
	}

	cronJob, err := PrepareCronJob(context.Background(), "test-action", spec, ownerRef)
	require.NoError(t, err)
	require.NotNil(t, cronJob)

	podSpec := cronJob.Spec.JobTemplate.Spec.Template.Spec

	// A regular init container goes first, without restartPolicy.
	require.Len(t, podSpec.InitContainers, 2)
	assert.Equal(t, "init", podSpec.InitContainers[0].Name)
	assert.Nil(t, podSpec.InitContainers[0].RestartPolicy)

	// The sidecar goes after the init container and has restartPolicy Always.
	assert.Equal(t, "watcher", podSpec.InitContainers[1].Name)
	require.NotNil(t, podSpec.InitContainers[1].RestartPolicy)
	assert.Equal(t, corev1.ContainerRestartPolicyAlways, *podSpec.InitContainers[1].RestartPolicy)

	// terminationGracePeriodSeconds.
	require.NotNil(t, podSpec.TerminationGracePeriodSeconds)
	assert.Equal(t, int64(10), *podSpec.TerminationGracePeriodSeconds)
}

// TestPrepareCronJob_ContainerFields checks that the main container's command, args, env, and volumeMounts
// are passed into the CronJob JobTemplate.
func TestPrepareCronJob_ContainerFields(t *testing.T) {
	spec := baseCronActionSpec("")
	spec.Spec.Container.Command = []string{"/bin/sh", "-c"}
	spec.Spec.Container.Args = []string{"echo hi"}
	spec.Spec.Container.Env = []corev1.EnvVar{{Name: "MODE", Value: "prod"}}
	spec.Spec.Container.VolumeMounts = []corev1.VolumeMount{{Name: "shared", MountPath: "/data"}}
	spec.Spec.Volumes = []actionv1.Volume{
		{Name: "shared", VolumeSource: actionv1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
	}

	ownerRef := metav1.OwnerReference{
		APIVersion: "apps/v1",
		Kind:       "Deployment",
		Name:       "kretto",
		UID:        "test-uid",
	}

	cronJob, err := PrepareCronJob(context.Background(), "test-action", spec, ownerRef)
	require.NoError(t, err)
	require.NotNil(t, cronJob)

	containers := cronJob.Spec.JobTemplate.Spec.Template.Spec.Containers
	require.Len(t, containers, 1)
	assert.Equal(t, []string{"/bin/sh", "-c"}, containers[0].Command)
	assert.Equal(t, []string{"echo hi"}, containers[0].Args)
	assert.Equal(t, []corev1.EnvVar{{Name: "MODE", Value: "prod"}}, containers[0].Env)
	assert.Equal(t, []corev1.VolumeMount{{Name: "shared", MountPath: "/data"}}, containers[0].VolumeMounts)
}

// TestPrepareCronJob_SidecarsDisabled checks that with sidecar support disabled
// PrepareCronJob returns an error if the spec has sidecars.
func TestPrepareCronJob_SidecarsDisabled(t *testing.T) {
	setSidecarsEnabled(t, 28, nil)

	spec := baseCronActionSpec("")
	spec.Spec.Sidecars = []actionv1.Container{{Name: "watcher", Image: "example/watcher:latest"}}

	ownerRef := metav1.OwnerReference{
		APIVersion: "apps/v1",
		Kind:       "Deployment",
		Name:       "kretto",
		UID:        "test-uid",
	}

	_, err := PrepareCronJob(context.Background(), "test-action", spec, ownerRef)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "sidecars are disabled")
}

// TestPrepareCronJob_ServiceAccountName checks that serviceAccountName
// is passed into the CronJob JobTemplate pod spec.
func TestPrepareCronJob_ServiceAccountName(t *testing.T) {
	spec := baseCronActionSpec("")
	spec.Spec.ServiceAccountName = "report-sa"

	ownerRef := metav1.OwnerReference{
		APIVersion: "apps/v1",
		Kind:       "Deployment",
		Name:       "kretto",
		UID:        "test-uid",
	}

	cronJob, err := PrepareCronJob(context.Background(), "test-action", spec, ownerRef)
	require.NoError(t, err)
	require.NotNil(t, cronJob)

	assert.Equal(t, "report-sa", cronJob.Spec.JobTemplate.Spec.Template.Spec.ServiceAccountName)
}

// TestPrepareCronJob_DNSConfig checks that dnsConfig is passed
// into the CronJob JobTemplate pod spec.
func TestPrepareCronJob_DNSConfig(t *testing.T) {
	spec := baseCronActionSpec("")
	spec.Spec.DNSConfig = &corev1.PodDNSConfig{
		Nameservers: []string{"8.8.8.8"},
		Searches:    []string{"svc.cluster.local"},
	}

	ownerRef := metav1.OwnerReference{
		APIVersion: "apps/v1",
		Kind:       "Deployment",
		Name:       "kretto",
		UID:        "test-uid",
	}

	cronJob, err := PrepareCronJob(context.Background(), "test-action", spec, ownerRef)
	require.NoError(t, err)
	require.NotNil(t, cronJob)

	dns := cronJob.Spec.JobTemplate.Spec.Template.Spec.DNSConfig
	require.NotNil(t, dns)
	assert.Equal(t, []string{"8.8.8.8"}, dns.Nameservers)
	assert.Equal(t, []string{"svc.cluster.local"}, dns.Searches)
}

// TestPrepareCronJob_JobTypeLabelIsSanitized checks that the job_type label on the CronJob,
// its JobTemplate, and PodTemplate is a valid label value (≤63 characters) even for an Action
// name longer than the limit: otherwise the apiserver rejects the CronJob, and the NetworkPolicy selector
// (which normalizes the name the same way) would not match the label on the pods.
func TestPrepareCronJob_JobTypeLabelIsSanitized(t *testing.T) {
	longAction := strings.Repeat("a", validation.LabelValueMaxLength) + "-tail"
	wantLabelValue := strings.Repeat("a", validation.LabelValueMaxLength)

	cronJob, err := PrepareCronJob(context.Background(), longAction, baseCronActionSpec(""), metav1.OwnerReference{})
	require.NoError(t, err)
	require.NotNil(t, cronJob)

	labels := map[string]string{
		"CronJob":     cronJob.Labels["job_type"],
		"JobTemplate": cronJob.Spec.JobTemplate.Labels["job_type"],
		"PodTemplate": cronJob.Spec.JobTemplate.Spec.Template.Labels["job_type"],
	}

	for where, value := range labels {
		assert.Equal(t, wantLabelValue, value, "%s: the job_type label must be truncated to a label value", where)
		assert.Empty(t, validation.IsValidLabelValue(value), "%s: the job_type label must be a valid value", where)
	}
}

// TestPrepareCronJob_ShortJobTypeLabelUnchanged — control: an Action name within 63 characters
// gets into the label unchanged (after webhook validation the label matches the name, and
// parsing the label back into an Action works).
func TestPrepareCronJob_ShortJobTypeLabelUnchanged(t *testing.T) {
	cronJob, err := PrepareCronJob(context.Background(), "test-action", baseCronActionSpec(""), metav1.OwnerReference{})
	require.NoError(t, err)
	require.NotNil(t, cronJob)

	assert.Equal(t, "test-action", cronJob.Labels["job_type"])
	assert.Equal(t, "test-action", cronJob.Spec.JobTemplate.Spec.Template.Labels["job_type"])
}
