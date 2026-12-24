package cronjobimport

import (
	"fmt"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/actionrules"
)

const cronJobPrefix = "cronjob-"

// Options sets the conversion parameters from a k8s CronJob to an Action CRD
type Options struct {
	// ActionName is the name of the created Action
	ActionName string

	// DefaultLimit is the value of spec.params.limit
	DefaultLimit int32

	// ManualRun is the value of spec.params.manualRun (a manual run outside the schedule)
	ManualRun bool

	TTLMaxAge time.Duration

	TTLMaxItems int32
}

// LossReport collects messages about CronJob fields not carried into the Action
type LossReport struct {
	messages []string
}

// Add records a data loss message
func (r *LossReport) Add(message string) {
	if message == "" {
		return
	}

	r.messages = append(r.messages, message)
}

// Messages returns the collected loss messages
func (r *LossReport) Messages() []string {
	return r.messages
}

// Empty returns true when nothing was lost
func (r *LossReport) Empty() bool {
	return len(r.messages) == 0
}

// CronJobToAction converts a k8s CronJob into an Action CRD. CronJob fields without an Action
// counterpart are not carried over and are recorded in the LossReport
func CronJobToAction(cj *batchv1.CronJob, opts Options) (*actionv1.Action, *LossReport, error) {
	if cj == nil {
		return nil, nil, fmt.Errorf("cronjob is nil")
	}

	loss := &LossReport{}

	actionName := opts.ActionName
	if actionName == "" {
		actionName = strings.TrimPrefix(cj.Name, cronJobPrefix)
	}

	if actionName == "" {
		return nil, nil, fmt.Errorf("cannot derive action name from cronjob %q", cj.Name)
	}

	jobSpec := cj.Spec.JobTemplate.Spec
	podSpec := jobSpec.Template.Spec

	if len(podSpec.Containers) == 0 {
		return nil, nil, fmt.Errorf("cronjob %q has no containers", cj.Name)
	}

	// The main container
	mainCore := podSpec.Containers[0]
	mainContainer := actionv1.ConvertFromCoreContainer(mainCore)

	if fields := unsupportedContainerFields(mainCore); len(fields) > 0 {
		loss.Add(fmt.Sprintf("container %q: unsupported fields dropped: %s", mainContainer.Name, strings.Join(fields, ", ")))
	}

	if len(podSpec.Containers) > 1 {
		loss.Add(fmt.Sprintf("cronjob %q: %d extra containers dropped (Action supports a single container)", cj.Name, len(podSpec.Containers)-1))
	}

	// Init containers and native sidecars
	initContainers := make([]actionv1.Container, 0, len(podSpec.InitContainers))
	sidecars := make([]actionv1.Container, 0)
	for i := range podSpec.InitContainers {
		ic := podSpec.InitContainers[i]
		converted := actionv1.ConvertFromCoreContainer(ic)

		if fields := unsupportedContainerFields(ic); len(fields) > 0 {
			loss.Add(fmt.Sprintf("init container %q: unsupported fields dropped: %s", converted.Name, strings.Join(fields, ", ")))
		}

		if ic.RestartPolicy != nil && *ic.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			sidecars = append(sidecars, converted)
		} else {
			initContainers = append(initContainers, converted)
		}
	}

	// Volumes (with warnings about unsupported sources)
	volumes, volumesWarnings := actionv1.ConvertFromCoreVolumes(podSpec.Volumes)
	for _, w := range volumesWarnings {
		loss.Add(fmt.Sprintf("cronjob %q: %s", cj.Name, w))
	}

	// Cron
	cron := &actionv1.CronConfig{
		Schedule: cj.Spec.Schedule,
	}

	if tz := deref(cj.Spec.TimeZone); tz != "" {
		cron.TimeZone = tz
	}

	if cp := string(cj.Spec.ConcurrencyPolicy); cp != "" {
		cron.ConcurrencyPolicy = cp
	}

	limit := opts.DefaultLimit
	if limit == 0 {
		limit = actionrules.ParamsLimit
	}

	action := &actionv1.Action{
		TypeMeta: metav1.TypeMeta{
			Kind:       "Action",
			APIVersion: actionv1.SchemaGroupVersion.String(),
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      actionName,
			Namespace: cj.Namespace,
		},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Enabled:   !deref(cj.Spec.Suspend),
				Limit:     limit,
				ManualRun: opts.ManualRun,
			},
			Cron: cron,
			Spec: &actionv1.SpecConfig{
				InitContainers:                initContainers,
				Sidecars:                      sidecars,
				Container:                     &mainContainer,
				ActiveDeadlineSeconds:         deref(jobSpec.ActiveDeadlineSeconds),
				TTLSecondsAfterFinished:       deref(jobSpec.TTLSecondsAfterFinished),
				TerminationGracePeriodSeconds: podSpec.TerminationGracePeriodSeconds,
				ImagePullSecrets:              podSpec.ImagePullSecrets,
				NodeSelector:                  podSpec.NodeSelector,
				ServiceAccountName:            podSpec.ServiceAccountName,
				DNSConfig:                     podSpec.DNSConfig,
				Volumes:                       volumes,
			},
		},
	}

	if err := applyEmitDefaults(action, opts, jobSpec); err != nil {
		return nil, nil, err
	}

	// CronJob/Job fields without an Action counterpart
	reportCronJobSpecLoss(cj.Name, cj.Spec, loss)
	reportJobSpecLoss(cj.Name, jobSpec, loss)

	if podSpec.RestartPolicy != "" && podSpec.RestartPolicy != corev1.RestartPolicyNever {
		loss.Add(fmt.Sprintf("cronjob %q: restartPolicy %q not supported (Action always uses Never)", cj.Name, podSpec.RestartPolicy))
	}

	return action, loss, nil
}

// reportCronJobSpecLoss records the CronJobSpec fields the Action does not support
func reportCronJobSpecLoss(name string, spec batchv1.CronJobSpec, loss *LossReport) {
	if spec.StartingDeadlineSeconds != nil {
		loss.Add(fmt.Sprintf("cronjob %q: startingDeadlineSeconds not supported", name))
	}

	if spec.SuccessfulJobsHistoryLimit != nil {
		loss.Add(fmt.Sprintf("cronjob %q: successfulJobsHistoryLimit not supported", name))
	}

	if spec.FailedJobsHistoryLimit != nil {
		loss.Add(fmt.Sprintf("cronjob %q: failedJobsHistoryLimit not supported", name))
	}
}

// reportJobSpecLoss records the JobSpec fields the Action does not support
func reportJobSpecLoss(name string, spec batchv1.JobSpec, loss *LossReport) {
	if spec.CompletionMode != nil && *spec.CompletionMode != batchv1.NonIndexedCompletion {
		loss.Add(fmt.Sprintf("cronjob %q: completionMode %q not supported", name, *spec.CompletionMode))
	}

	if spec.BackoffLimitPerIndex != nil {
		loss.Add(fmt.Sprintf("cronjob %q: backoffLimitPerIndex not supported", name))
	}

	if spec.MaxFailedIndexes != nil {
		loss.Add(fmt.Sprintf("cronjob %q: maxFailedIndexes not supported", name))
	}
}

// unsupportedContainerFields returns the corev1.Container field names set in the source but
// not supported by the Action CRD
func unsupportedContainerFields(cc corev1.Container) []string {
	var fields []string

	if cc.WorkingDir != "" {
		fields = append(fields, "workingDir")
	}

	if len(cc.Ports) > 0 {
		fields = append(fields, "ports")
	}

	if cc.SecurityContext != nil {
		fields = append(fields, "securityContext")
	}

	if cc.Lifecycle != nil {
		fields = append(fields, "lifecycle")
	}

	if cc.LivenessProbe != nil {
		fields = append(fields, "livenessProbe")
	}

	if cc.ReadinessProbe != nil {
		fields = append(fields, "readinessProbe")
	}

	if cc.StartupProbe != nil {
		fields = append(fields, "startupProbe")
	}

	if cc.Stdin {
		fields = append(fields, "stdin")
	}

	if cc.StdinOnce {
		fields = append(fields, "stdinOnce")
	}

	if cc.TTY {
		fields = append(fields, "tty")
	}

	if cc.TerminationMessagePath != "" {
		fields = append(fields, "terminationMessagePath")
	}

	if cc.TerminationMessagePolicy != "" {
		fields = append(fields, "terminationMessagePolicy")
	}

	if len(cc.VolumeDevices) > 0 {
		fields = append(fields, "volumeDevices")
	}

	return fields
}

// deref unwraps the pointer, returning the zero value for nil
func deref[T any](p *T) T {
	if p == nil {
		var zero T

		return zero
	}

	return *p
}

// applyEmitDefaults fills the values the CRD schema or the admission defaulter would otherwise
// add. That makes the manifest from git equivalent to the live object and removes a permanent
// OutOfSync in Argo CD/Flux
func applyEmitDefaults(action *actionv1.Action, opts Options, jobSpec batchv1.JobSpec) error {
	d := actionrules.Static()

	if opts.TTLMaxAge != 0 {
		d.TTLMaxAge = opts.TTLMaxAge
	}

	if opts.TTLMaxItems != 0 {
		d.TTLMaxItems = opts.TTLMaxItems
	}

	if action.Spec.Spec == nil {
		action.Spec.Spec = &actionv1.SpecConfig{}
	}

	if jobSpec.Parallelism != nil {
		action.Spec.Spec.Parallelism = ptr.To(*jobSpec.Parallelism)
	}

	if jobSpec.Completions != nil {
		action.Spec.Spec.Completions = ptr.To(*jobSpec.Completions)
	}

	if err := d.Validate(); err != nil {
		return err
	}

	d.Apply(action)

	if jobSpec.ActiveDeadlineSeconds != nil {
		action.Spec.Spec.ActiveDeadlineSeconds = *jobSpec.ActiveDeadlineSeconds
	}

	if jobSpec.BackoffLimit != nil {
		action.Spec.Spec.BackoffLimit = ptr.To(*jobSpec.BackoffLimit)
	}

	if jobSpec.TTLSecondsAfterFinished != nil {
		action.Spec.Spec.TTLSecondsAfterFinished = *jobSpec.TTLSecondsAfterFinished
	}

	return nil
}
