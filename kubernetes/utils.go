package k8s

import (
	"context"
	"fmt"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	authv1 "k8s.io/api/authorization/v1"
	v1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/system/observability"
)

const (
	// CronJobInstantiateManual is the value of the Kubernetes annotation
	// cronjob.kubernetes.io/instantiate set on a manual run through kubectl
	CronJobInstantiateManual = "manual"

	// ReplaceByManualRunAnnotation marks a Job the worker is about to delete on a manual
	// CronJob run with concurrencyPolicy=Replace. It tells the job controller that the
	// limiter slot was already freed synchronously, so the counter must not be decremented
	// again
	ReplaceByManualRunAnnotation = "kretto/replaced-by-manual-run"

	// ParentAnnotation marks the object kind that created a Job or a Pod: "cronJob" for a Job
	// spawned by a CronJob (a manual run) and "job" for a Job made from a task. The key must be
	// a valid qualified name: exactly one "/" and a DNS-subdomain prefix
	ParentAnnotation = "kretto/parent"
)

func convertMapToEnvVars(envMap map[string]string) []corev1.EnvVar {
	envVars := make([]corev1.EnvVar, 0, len(envMap))

	for name, value := range envMap {
		envVars = append(envVars, corev1.EnvVar{
			Name:  name,
			Value: value,
		})
	}

	return envVars
}

func prepareLabels(data string, task *contracts.JobTask, extractFields []actionv1.ExtractConfig) map[string]string {
	labels := make(map[string]string)

	trigger := task.Trigger()

	labels[OwnerLabelKey] = OwnerLabelValue
	labels["job_id"] = task.ID
	labels["job_type"] = task.Type
	labels["trigger-by"] = trigger
	labels["user_id"] = task.UserID

	labelsFromData, err := actionv1.ExtractFields("labels", data, extractFields)
	if err == nil {
		for name, value := range labelsFromData {
			labels[strings.ToLower(name)] = value
		}
	}

	for name, value := range labels {
		labels[name] = sanitizeLabelValue(value)
	}

	return labels
}

// PrepareAnnotations sets the annotations
func PrepareAnnotations(ctx context.Context, spanHelper *observability.SpanHelper, isFromCronJob bool) map[string]string {
	if spanHelper == nil {
		return nil
	}

	dataAnnotations := make(map[string]string)

	// A manual CronJob run
	if isFromCronJob {
		ctx, span := spanHelper.StartSpan(ctx, "cronjob.trigger",
			trace.WithSpanKind(trace.SpanKindServer),
			trace.WithNewRoot(),
		)
		defer spanHelper.EndSpan(span)

		propagator := otel.GetTextMapPropagator()
		carrier := propagation.MapCarrier{}
		propagator.Inject(ctx, carrier)

		for key, value := range carrier {
			if value != "" {
				dataAnnotations[key] = value
			}
		}
		dataAnnotations[ParentAnnotation] = "cronJob"

		return dataAnnotations
	}

	span := spanHelper.GetSpanFromContext(ctx)
	// 1. Check whether the context carries a span
	if span != nil && span.SpanContext().IsValid() {
		// 2. Take the global propagator
		propagator := otel.GetTextMapPropagator()

		// 3. Create the carrier (a map of key/value pairs)
		carrier := propagation.MapCarrier{}

		// 4. Inject: serialize the context into the carrier
		propagator.Inject(ctx, carrier)

		for key, value := range carrier {
			if value != "" {
				dataAnnotations[key] = value
			}
		}

		dataAnnotations[ParentAnnotation] = "job"

		return dataAnnotations
	}

	return dataAnnotations
}

func prepareEnv(data string, envSource []corev1.EnvVar, extractFields []actionv1.ExtractConfig, annotations map[string]string) []corev1.EnvVar {
	// Copy the existing env vars
	envs := make([]corev1.EnvVar, len(envSource))
	copy(envs, envSource)

	// Add the ones extracted from data
	envsFromData, err := actionv1.ExtractFields("env", data, extractFields)
	if err == nil {
		for name, value := range envsFromData {
			k8sEnv := corev1.EnvVar{
				Name:  strings.ToUpper(name),
				Value: value,
			}
			envs = append(envs, k8sEnv)
		}
	}

	for name := range annotations {
		if name == "traceparent" || name == "baggage" {
			k8sEnv := corev1.EnvVar{
				Name: strings.ToUpper(name),
				ValueFrom: &corev1.EnvVarSource{
					FieldRef: &corev1.ObjectFieldSelector{
						FieldPath: fmt.Sprintf("metadata.annotations['%s']", name),
					},
				},
			}

			envs = append(envs, k8sEnv)
		}
	}

	return envs
}

func convertToCoreVolumes(yamlVolumes []actionv1.Volume) ([]corev1.Volume, error) {
	volumes := make([]corev1.Volume, len(yamlVolumes))

	for i, v := range yamlVolumes {
		volume := corev1.Volume{Name: v.Name}

		sourceCount := 0

		if v.EmptyDir != nil {
			sourceCount++
			volume.EmptyDir = v.EmptyDir
		}

		if v.HostPath != nil {
			sourceCount++
			volume.HostPath = v.HostPath
		}

		if v.ConfigMap != nil {
			sourceCount++
			volume.ConfigMap = v.ConfigMap
		}

		if v.Secret != nil {
			sourceCount++
			volume.Secret = v.Secret
		}

		if v.PersistentVolumeClaim != nil {
			sourceCount++
			volume.PersistentVolumeClaim = v.PersistentVolumeClaim
		}

		switch {
		case sourceCount == 0:
			return nil, fmt.Errorf("volume %s: no volume source specified", v.Name)

		case sourceCount > 1:
			return nil, fmt.Errorf("volume %s: multiple volume sources specified", v.Name)
		}

		volumes[i] = volume
	}

	return volumes, nil
}

func buildResourceList(cpuStr, memoryStr string) corev1.ResourceList {
	list := corev1.ResourceList{}

	if cpuStr != "" {
		list[corev1.ResourceCPU] = resource.MustParse(cpuStr)
	}

	if memoryStr != "" {
		list[corev1.ResourceMemory] = resource.MustParse(memoryStr)
	}

	return list
}

func getApp(imagePath string) string {
	parts := strings.Split(imagePath, "/")

	lastPart := parts[len(parts)-1]

	nameWithTag := strings.Split(lastPart, ":")

	return nameWithTag[0]
}

// findEnvVar looks for an environment variable in the container list
func findInEnv(containers []corev1.Container, fieldName string) string {
	for _, container := range containers {
		for _, env := range container.Env {
			if strings.EqualFold(env.Name, fieldName) {
				// The value is set directly
				if env.Value != "" {
					return env.Value
				}

				// The value comes from ValueFrom (secret or configmap)
				if env.ValueFrom != nil {
					if env.ValueFrom.FieldRef != nil {
						return env.ValueFrom.FieldRef.FieldPath
					}
				}
			}
		}
	}

	return ""
}

// StrPtr returns a pointer to the given string.
func StrPtr(s string) *string {
	return &s
}

// Int32Ptr returns a pointer to the given int32 value.
func Int32Ptr(i int32) *int32 {
	return &i
}

// IsOwnedByCronJob reports whether the Job belongs to a CronJob
func IsOwnedByCronJob(job *v1.Job) (string, bool) {
	for _, ownerRef := range job.OwnerReferences {
		if ownerRef.Kind == "CronJob" {
			return ownerRef.Name, true
		}
	}

	return "", false
}

// buildAllowedMap builds a "group/resource" → set of verbs map from the ResourceRules.
func buildAllowedMap(rules []authv1.ResourceRule) map[string]map[string]bool {
	result := make(map[string]map[string]bool)

	for _, rule := range rules {
		for _, group := range rule.APIGroups {
			for _, resource := range rule.Resources {
				key := group + "/" + resource

				verbs, ok := result[key]
				if !ok {
					verbs = make(map[string]bool, 0)
					result[key] = verbs
				}

				for _, verb := range rule.Verbs {
					verbs[verb] = true
				}
			}
		}
	}

	return result
}

// isVerbAllowed reports whether the verb is allowed for the group/resource, wildcards included
/*func isVerbAllowed(allowed map[string]map[string]bool, group, resource, verb string) bool {
	key := group + "/" + resource

	verbs, ok := allowed[key]
	if !ok {
		return false
	}

	return verbs[verb] || verbs["*"]
}*/

// isVerbAllowed reports whether the verb is allowed for the group/resource, wildcards included
func isVerbAllowed(allowed map[string]map[string]bool, group, resource, verb string) bool {
	candidates := []string{group + "/" + resource, group + "/*", "*/" + resource, "*/*"}

	for _, key := range candidates {
		if verbs, ok := allowed[key]; ok {
			if verbs[verb] || verbs["*"] {
				return true
			}
		}
	}

	return false
}

// sanitizeLabelValue brings a label value to the Kubernetes requirements: valid characters and
// a length of at most validation.LabelValueMaxLength. Short valid values are returned as is.
func sanitizeLabelValue(value string) string {
	if value == "" {
		return value
	}

	if errs := validation.IsValidLabelValue(value); len(errs) == 0 {
		return value
	}

	sanitized := sanitizeLabelValueChars(value)
	if sanitized == "" {
		sanitized = "value"
	}

	if len(sanitized) <= validation.LabelValueMaxLength {
		return sanitized
	}

	return strings.TrimRight(sanitized[:validation.LabelValueMaxLength], "-_.")
}

// sanitizeLabelValueChars keeps the allowed characters of a label value, replaces a run of
// invalid ones with a single '-' and trims the separators at both ends.
func sanitizeLabelValueChars(value string) string {
	var b strings.Builder
	b.Grow(len(value))

	pendingDash := false

	for i := 0; i < len(value); i++ {
		c := value[i]

		switch {
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9'):
			if pendingDash && b.Len() > 0 {
				b.WriteByte('-')
			}
			pendingDash = false
			b.WriteByte(c)

		case c == '_' || c == '.':
			pendingDash = false
			b.WriteByte(c)

		default:
			pendingDash = true
		}
	}

	return strings.Trim(b.String(), "-_.")
}

// isSidecarContainer reports whether an init container is a native sidecar
func isSidecarContainer(pod *corev1.Pod, name string) bool {
	for i := range pod.Spec.InitContainers {
		c := &pod.Spec.InitContainers[i]
		if c.Name == name {
			return c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways
		}
	}

	return false
}
