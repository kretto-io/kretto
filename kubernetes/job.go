package k8s

import (
	"context"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/trace"
	v1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/utils/ptr"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/actionrules"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/system/observability"
)

const (
	// JobCreated indicates the job has been created.
	JobCreated contracts.JobStatus = contracts.JobCreated

	// JobPending indicates the job is pending.
	JobPending contracts.JobStatus = contracts.JobPending

	// JobPendingError indicates the job is pending with errors.
	JobPendingError contracts.JobStatus = contracts.JobPendingError

	// JobRunning indicates the job is currently running.
	JobRunning contracts.JobStatus = contracts.JobRunning

	// JobRunningInit indicates the job is running init containers.
	JobRunningInit contracts.JobStatus = contracts.JobRunningInit

	// JobSuspended indicates the job is suspending.
	JobSuspended contracts.JobStatus = contracts.JobSuspended

	// JobSucceeded indicates the job has completed successfully.
	JobSucceeded contracts.JobStatus = contracts.JobSucceeded

	// JobFailed indicates the job has failed.
	JobFailed contracts.JobStatus = contracts.JobFailed

	// JobFailedDeadline indicates the job failed due to deadline exceeded.
	JobFailedDeadline contracts.JobStatus = contracts.JobFailedDeadline

	// JobFailedInit indicates the job failed during init containers.
	JobFailedInit contracts.JobStatus = contracts.JobFailedInit

	// JobFailedCreate indicates the job failed because the pod could not be created
	JobFailedCreate contracts.JobStatus = contracts.JobFailedCreate

	// JobFailedInfra indicates the job did not start because of an infrastructure problem
	JobFailedInfra contracts.JobStatus = contracts.JobFailedInfra

	// JobDeleted indicates the job has been deleted.
	JobDeleted contracts.JobStatus = contracts.JobDeleted

	// JobDeletedTTL indicates the job was deleted after TTL expiration.
	JobDeletedTTL contracts.JobStatus = contracts.JobDeletedTTL

	// JobCompleting indicates the job is completing.
	JobCompleting contracts.JobStatus = contracts.JobCompleting

	// JobRetrying indicates the job is retrying after a failure (Failed > 0, Active > 0).
	JobRetrying contracts.JobStatus = contracts.JobRetrying
)

// AllowedJobTransitions defines the allowed transitions of the custom Job statuses.
// The empty string "" is the initial state (the job was not in the cache yet).
var AllowedJobTransitions = contracts.AllowedJobTransitions

// IsTransitionAllowed reports whether the transition from oldStatus to newStatus is allowed
func IsTransitionAllowed(oldStatus, newStatus contracts.JobStatus) bool {
	return contracts.IsTransitionAllowed(oldStatus, newStatus)
}

// IsTerminalJobStatus reports whether the given status is terminal
func IsTerminalJobStatus(s contracts.JobStatus) bool {
	return contracts.IsTerminalJobStatus(s)
}

// IsFinalJobResult reports a status that is the final execution result
func IsFinalJobResult(state contracts.JobStatus, failedCount, backoffLimit int32) bool {
	return contracts.IsFinalJobResult(state, failedCount, backoffLimit)
}

// BackoffLimitOf returns the Job retry budget (nil means 0)
func BackoffLimitOf(job *v1.Job) int32 {
	return contracts.BackoffLimitOf(job)
}

// JobFailedCount returns the number of attempts the Job already failed
func JobFailedCount(job *v1.Job) int32 {
	return contracts.JobFailedCount(job)
}

// IsMultipodJob reports a Job running more than one pod (parallelism/completions > 1)
func IsMultipodJob(job *v1.Job) bool {
	return contracts.IsMultipodJob(job)
}

// PrepareJob creates a Kubernetes Job resource based on the provided task, data, and metadata configuration.
func PrepareJob(ctx context.Context, task *contracts.JobTask, data, nameJob string, metadata actionv1.ActionSpec, spanHelper *observability.SpanHelper) (*v1.Job, error) {
	if len(metadata.Spec.Sidecars) > 0 && !conf.Config.SidecarsEnabled() {
		return nil, fmt.Errorf("sidecars are disabled: %s", conf.Config.SidecarsDisabledReason())
	}

	labels := prepareLabels(data, task, metadata.Params.ExtractFields)

	annotations := PrepareAnnotations(ctx, spanHelper, false)

	env := prepareEnv(data, metadata.Spec.Container.Env, metadata.Params.ExtractFields, annotations)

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

	app := metadata.Spec.Container.Name
	if app == "" {
		app = getApp(metadata.Spec.Container.Image)
	}

	payload, err := task.PayloadToString()
	if err != nil {
		return nil, fmt.Errorf("convert payload: %s", err)
	}

	args := []string{}
	if payload != "" {
		args = append(args, payload)
	} else {
		args = metadata.Spec.Container.Args
	}

	return &v1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:        nameJob,
			Labels:      labels,
			Annotations: annotations,
		},
		Spec: v1.JobSpec{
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
							Name:            app,
							Image:           metadata.Spec.Container.Image,
							Command:         metadata.Spec.Container.Command,
							Args:            args,
							Resources:       resources,
							Env:             env,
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
	}, nil
}

// GetJobStatus determines the current status of a Kubernetes Job based on its state and conditions.
func GetJobStatus(job *v1.Job, oldStatus contracts.JobStatus) contracts.JobStatus {
	return contracts.GetJobStatus(job, oldStatus)
}

// DurationJob calculates the duration of a Kubernetes Job based on its current state.
func DurationJob(job *v1.Job, state contracts.JobStatus) time.Duration {
	return contracts.DurationJob(job, state)
}

// CompletionTimeJob returns when the Job actually finished
func CompletionTimeJob(job *v1.Job) time.Time {
	return contracts.CompletionTimeJob(job)
}

/*func extractFieldFromJob(job *v1.Job, fieldName string, scope []string) (string, error) {
	if job == nil {
		return "", fmt.Errorf("job is nil")
	}

	if len(scope) == 0 {
		return "", fmt.Errorf("scope is empty")
	}

	for _, v := range scope {
		switch strings.ToLower(v) {
		case "env":
			// 1. First look in the env vars of every container
			if value := findInEnv(job.Spec.Template.Spec.Containers, fieldName); value != "" {
				return value, nil
			}

			// 2. Then in the init containers
			if value := findInEnv(job.Spec.Template.Spec.InitContainers, fieldName); value != "" {
				return value, nil
			}

		case "labels":
			// 1. Look in the Job labels
			if value, exists := job.Labels[fieldName]; exists && value != "" {
				return value, nil
			}

			// 2. Then in the pod template labels
			if value, exists := job.Spec.Template.Labels[fieldName]; exists && value != "" {
				return value, nil
			}

		case "args":
			// Look inside the args JSON

		}
	}

	return "", fmt.Errorf("field %s not found in env or labels", fieldName)
}*/

// PrepareJobFromCronJob creates a Kubernetes Job from a CronJob template with additional labels and annotations.
func PrepareJobFromCronJob(ctx context.Context, cronJob *v1.CronJob, task *contracts.JobTask, trigger string, spanHelper *observability.SpanHelper) (*v1.Job, error) {
	// Build the Job name
	jobName := task.ID

	// Add the labels
	labels := make(map[string]string, len(cronJob.Spec.JobTemplate.Labels)+4)
	for k, v := range cronJob.Spec.JobTemplate.Labels {
		labels[k] = v
	}

	for k, v := range prepareLabels("", task, nil) {
		labels[k] = v
	}

	labels["trigger-by"] = trigger

	annotations := PrepareAnnotations(ctx, spanHelper, true)
	if annotations == nil {
		annotations = make(map[string]string)
	}

	for k, v := range cronJob.Spec.JobTemplate.Annotations {
		annotations[k] = v
	}

	spec := cronJob.Spec.JobTemplate.Spec
	spec.Template.ObjectMeta.Labels = labels

	podAnnotations := make(map[string]string, len(cronJob.Spec.JobTemplate.Annotations))
	for k, v := range cronJob.Spec.JobTemplate.Annotations {
		podAnnotations[k] = v
	}

	spec.Template.ObjectMeta.Annotations = podAnnotations

	// Create the Job from the CronJob template
	job := &v1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:        jobName,
			Namespace:   cronJob.Namespace,
			Labels:      labels,
			Annotations: annotations,
		},
		Spec: spec,
	}

	// Set the ownerReference
	blockOwnerDeletion := true
	job.OwnerReferences = []metav1.OwnerReference{
		{
			APIVersion:         "batch/v1",
			Kind:               "CronJob",
			Name:               cronJob.Name,
			UID:                cronJob.UID,
			BlockOwnerDeletion: &blockOwnerDeletion,
		},
	}

	return job, nil
}

// GetJobFailureReason returns the Job failure reason from the terminal condition
func GetJobFailureReason(job *v1.Job) string {
	if condition := contracts.JobFailureCondition(job); condition != nil {
		return condition.Reason
	}

	return ""
}

// AttemptsJob returns the attempt the Job finished in (1-based)
func AttemptsJob(job *v1.Job, state contracts.JobStatus) int32 {
	return contracts.AttemptsJob(job, state)
}

// PrepareJobForAction builds the Job manifest from the Action configuration:
//   - a regular Action — from spec (PrepareJob);
//   - a cron Action — from the CronJob template `cronjob-<action>` in the namespace
//     (PrepareJobFromCronJob).
func PrepareJobForAction(ctx context.Context, client kubernetes.Interface, namespace string, task *contracts.JobTask, data string, spec actionv1.ActionSpec, spanHelper *observability.SpanHelper, span trace.Span) (*v1.Job, error) {
	if spec.Cron == nil || spec.Cron.Schedule == "" {
		job, err := PrepareJob(ctx, task, data, task.ID, spec, spanHelper)
		if err != nil {
			spanHelper.RecordError(span, err, "error when prepare job")

			return nil, fmt.Errorf("%w: %v", contracts.ErrJobManifestInvalid, err)
		}

		return job, nil
	}

	cronJobName := fmt.Sprintf("cronjob-%s", task.Type)

	cronJob, err := client.BatchV1().CronJobs(namespace).Get(ctx, cronJobName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to get cronjob %s: %w", cronJobName, err)
	}

	job, err := PrepareJobFromCronJob(ctx, cronJob, task, task.Trigger(), spanHelper)
	if err != nil {
		spanHelper.RecordError(span, err, "error when prepare job from CronJob")

		return nil, fmt.Errorf("%w: %v", contracts.ErrJobManifestInvalid, err)
	}

	return job, nil
}

// JobParallelism returns how many pods the Job holds at once
func JobParallelism(job *v1.Job) int32 {
	return contracts.JobParallelism(job)
}
