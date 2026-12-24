package k8s

import (
	"context"
	"fmt"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/actionrules"
	"github.com/kretto-io/kretto/internal/contracts"
)

// PrepareCronJob creates a CronJob resource based on the provided action and metadata configuration.
func PrepareCronJob(ctx context.Context, action string, metadata actionv1.ActionSpec, ownerReference metav1.OwnerReference) (*batchv1.CronJob, error) {
	if len(metadata.Spec.Sidecars) > 0 && !conf.Config.SidecarsEnabled() {
		return nil, fmt.Errorf("sidecars are disabled: %s", conf.Config.SidecarsDisabledReason())
	}

	envFrom := metadata.Spec.Container.EnvFrom

	var resources corev1.ResourceRequirements
	if metadata.Spec.Container.Resources != nil {
		resources = *metadata.Spec.Container.Resources
	}

	volumes, err := convertToCoreVolumes(metadata.Spec.Volumes)
	if err != nil {
		return nil, err
	}

	var initContainers []corev1.Container
	if len(metadata.Spec.InitContainers) > 0 {
		for _, ic := range metadata.Spec.InitContainers {
			initContainer := ic.ConvertToCore()
			initContainers = append(initContainers, initContainer)
		}
	}

	for _, sc := range metadata.Spec.Sidecars {
		sidecar := sc.ConvertToCore()
		sidecar.RestartPolicy = ptr.To(corev1.ContainerRestartPolicyAlways)
		initContainers = append(initContainers, sidecar)
	}

	var imagePullSecrets []corev1.LocalObjectReference
	for _, secret := range metadata.Spec.ImagePullSecrets {
		imagePullSecrets = append(imagePullSecrets, corev1.LocalObjectReference{
			Name: secret.Name,
		})
	}

	labels := make(map[string]string)
	labels[OwnerLabelKey] = OwnerLabelValue
	labels["job_type"] = sanitizeLabelValue(action)
	labels["trigger-by"] = contracts.TriggerSchedule

	annotations := make(map[string]string)
	annotations["github.com/kretto-io/kretto/parent"] = "cronJob"

	var ownerReferences []metav1.OwnerReference
	if ownerReference.UID != "" {
		ownerReferences = []metav1.OwnerReference{ownerReference}
	}

	cronJob := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{
			Labels:          labels,
			OwnerReferences: ownerReferences,
		},
		Spec: batchv1.CronJobSpec{
			Schedule: metadata.Cron.Schedule,
			Suspend:  ptr.To(!metadata.Params.Enabled),
			JobTemplate: batchv1.JobTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      labels,
					Annotations: annotations,
				},
				Spec: batchv1.JobSpec{
					TTLSecondsAfterFinished: ptr.To(int32(metadata.Spec.TTLSecondsAfterFinished)),
					BackoffLimit:            actionrules.BackoffLimitOrDefault(metadata.Spec.BackoffLimit),
					Parallelism:             actionrules.ParallelismOrDefault(metadata.Spec.Parallelism),
					Completions:             actionrules.CompletionsOrDefault(metadata.Spec.Parallelism, metadata.Spec.Completions),
					ActiveDeadlineSeconds:   ptr.To(int64(metadata.Spec.ActiveDeadlineSeconds)),
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{
							Labels:      labels,
							Annotations: annotations,
						},
						Spec: corev1.PodSpec{
							RestartPolicy:                 corev1.RestartPolicyNever,
							ServiceAccountName:            metadata.Spec.ServiceAccountName,
							DNSConfig:                     metadata.Spec.DNSConfig,
							TerminationGracePeriodSeconds: metadata.Spec.TerminationGracePeriodSeconds,
							InitContainers:                initContainers,
							Containers: []corev1.Container{
								{
									Name:            metadata.Spec.Container.Name,
									Image:           metadata.Spec.Container.Image,
									Command:         metadata.Spec.Container.Command,
									Args:            metadata.Spec.Container.Args,
									Resources:       resources,
									Env:             metadata.Spec.Container.Env,
									EnvFrom:         envFrom,
									ImagePullPolicy: metadata.Spec.Container.ImagePullPolicy,
									VolumeMounts:    metadata.Spec.Container.VolumeMounts,
								},
							},
							ImagePullSecrets: imagePullSecrets,
							NodeSelector:     metadata.Spec.NodeSelector,
							Volumes:          volumes,
						},
					},
				},
			},
		},
	}

	if metadata.Cron.TimeZone != "" {
		cronJob.Spec.TimeZone = ptr.To(metadata.Cron.TimeZone)
	}

	if metadata.Cron.ConcurrencyPolicy != "" {
		cronJob.Spec.ConcurrencyPolicy = batchv1.ConcurrencyPolicy(metadata.Cron.ConcurrencyPolicy)
	}

	return cronJob, nil
}
