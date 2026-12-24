package actionrules

import (
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

const (
	ParamsLimit             int32 = 10
	ActiveDeadlineSeconds   int64 = 1800
	BackoffLimit            int32 = 6
	Parallelism             int32 = 1
	TTLSecondsAfterFinished int32 = 3600
	TTLMaxItems             int32 = 100
	TTLMaxAge                     = 7 * 24 * time.Hour

	CronConcurrencyPolicy = actionv1.ConcurrencyPolicyAllow
	ImagePullPolicy       = corev1.PullIfNotPresent
)

// Defaults holds values that depend on the environment
type Defaults struct {
	TTLMaxAge   time.Duration
	TTLMaxItems int32
}

func Static() Defaults {
	return Defaults{
		TTLMaxAge:   TTLMaxAge,
		TTLMaxItems: TTLMaxItems,
	}
}

// Apply fills in empty values only, never overwriting explicitly set ones
func (d Defaults) Apply(action *actionv1.Action) {
	if action.Spec.Params == nil {
		action.Spec.Params = &actionv1.ParamsConfig{Limit: ParamsLimit}
	}

	params := action.Spec.Params

	if params.TTL.MaxAge.Duration == 0 {
		params.TTL.MaxAge.Duration = d.TTLMaxAge
	}

	if params.TTL.MaxItems == 0 {
		params.TTL.MaxItems = d.TTLMaxItems
	}

	if action.Spec.Cron != nil && action.Spec.Cron.ConcurrencyPolicy == "" {
		action.Spec.Cron.ConcurrencyPolicy = CronConcurrencyPolicy
	}

	if action.Spec.Spec == nil {
		action.Spec.Spec = &actionv1.SpecConfig{}
	}

	job := action.Spec.Spec
	if job.ActiveDeadlineSeconds == 0 {
		job.ActiveDeadlineSeconds = ActiveDeadlineSeconds
	}

	if job.BackoffLimit == nil {
		job.BackoffLimit = ptr.To(BackoffLimit)
	}

	if job.TTLSecondsAfterFinished == 0 {
		job.TTLSecondsAfterFinished = TTLSecondsAfterFinished
	}

	applyContainerDefaults(job.Container)
	for i := range job.InitContainers {
		applyContainerDefaults(&job.InitContainers[i])
	}

	for i := range job.Sidecars {
		applyContainerDefaults(&job.Sidecars[i])
	}
}

// Validate checks the runtime part of the defaults
func (d Defaults) Validate() error {
	if d.TTLMaxAge < 0 || d.TTLMaxAge > MaxTTLMaxAge {
		return fmt.Errorf("ttl max age must be between 0 and %s, got %s", MaxTTLMaxAge, d.TTLMaxAge)
	}

	if d.TTLMaxItems < 0 || d.TTLMaxItems > MaxTTLMaxItems {
		return fmt.Errorf("ttl max items must be 0 or between %d and %d, got %d", MinTTLMaxItems, MaxTTLMaxItems, d.TTLMaxItems)
	}

	return nil
}

func applyContainerDefaults(container *actionv1.Container) {
	if container != nil && container.ImagePullPolicy == "" {
		container.ImagePullPolicy = ImagePullPolicy
	}
}

// BackoffLimitOrDefault returns the effective retry limit for the Job
func BackoffLimitOrDefault(value *int32) *int32 {
	if value == nil {
		return ptr.To(BackoffLimit)
	}

	return ptr.To(*value)
}

// ParallelismOrDefault returns the effective number of concurrently running Job pods
func ParallelismOrDefault(value *int32) *int32 {
	if value == nil || *value < Parallelism {
		return ptr.To(Parallelism)
	}

	return ptr.To(*value)
}

// CompletionsOrDefault returns the effective number of successful pods a Job needs to succeed
func CompletionsOrDefault(parallelism, completions *int32) *int32 {
	if completions != nil && *completions > 0 {
		return ptr.To(*completions)
	}

	return ParallelismOrDefault(parallelism)
}

// ParamsLimitOrDefault returns the effective limiter window size
func ParamsLimitOrDefault(params *actionv1.ParamsConfig) int32 {
	if params == nil {
		return ParamsLimit
	}

	return params.Limit
}
