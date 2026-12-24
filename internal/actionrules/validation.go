package actionrules

import (
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	// Shared Action field limits for the webhook, krettoctl and the config
	MaxTTLMaxAge = 30 * 24 * time.Hour

	MinTTLMaxItems int32 = 1
	MaxTTLMaxItems int32 = 1000

	MinActiveDeadlineSeconds   int64 = 300
	MinTTLSecondsAfterFinished int32 = 300

	// MaxActionNameLength is the Action name limit
	MaxActionNameLength = 63

	MinParallelism int32 = 1
	MaxParallelism int32 = 100
)

// Options holds settings that depend on the target cluster
type Options struct {
	SidecarsEnabled        bool
	SidecarsDisabledReason string
	MaxTotalPods           int32
}

func Validate(action *actionv1.Action, opts Options) error {
	if action == nil {
		return fmt.Errorf("action is nil")
	}

	var errs []error

	// The Action name is part of the k8s contract: it becomes the job_type label value,
	// so it is checked before spec
	if err := ValidateActionName(action.Name); err != nil {
		errs = append(errs, err)
	}

	// Spec
	if action.Spec.Spec != nil {
		if err := validateSpec(action.Spec.Spec, action.Spec.Params, opts); err != nil {
			errs = append(errs, err)
		}
	} else {
		errs = append(errs, fmt.Errorf("spec is required"))
	}

	// Params
	if action.Spec.Params != nil {
		if err := validateParams(action.Spec.Params); err != nil {
			errs = append(errs, err)
		}
	}

	// Cron
	if action.Spec.Cron != nil {
		if err := validateCron(action.Spec.Cron); err != nil {
			errs = append(errs, err)
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("validation errors: %v", errs)
	}

	return nil
}

func validateSpec(spec *actionv1.SpecConfig, params *actionv1.ParamsConfig, opts Options) error {
	var errs []error

	if spec.ActiveDeadlineSeconds != 0 && spec.ActiveDeadlineSeconds < MinActiveDeadlineSeconds {
		errs = append(errs, fmt.Errorf("activeDeadlineSeconds must be at least %d", MinActiveDeadlineSeconds))
	}

	if spec.BackoffLimit != nil && *spec.BackoffLimit < 0 {
		errs = append(errs, fmt.Errorf("backoffLimit must be >= 0"))
	}

	if spec.Parallelism != nil {
		if params != nil && params.Limit > 0 && *spec.Parallelism > params.Limit {
			errs = append(errs, fmt.Errorf("parallelism (%d) must not exceed params.limit (%d): the action could never start", *spec.Parallelism, params.Limit))
		}

		if opts.MaxTotalPods > 0 && *spec.Parallelism > opts.MaxTotalPods {
			errs = append(errs, fmt.Errorf("parallelism (%d) must not exceed the platform pod limit (%d)", *spec.Parallelism, opts.MaxTotalPods))
		}

		if *spec.Parallelism < MinParallelism || *spec.Parallelism > MaxParallelism {
			errs = append(errs, fmt.Errorf("parallelism must be between %d and %d", MinParallelism, MaxParallelism))
		}
	}

	if spec.Completions != nil && (*spec.Completions < MinParallelism || *spec.Completions > MaxParallelism) {
		errs = append(errs, fmt.Errorf("completions must be between %d and %d", MinParallelism, MaxParallelism))
	}

	if spec.TTLSecondsAfterFinished != 0 && spec.TTLSecondsAfterFinished < MinTTLSecondsAfterFinished {
		errs = append(errs, fmt.Errorf("ttlSecondsAfterFinished must be at least %d", MinTTLSecondsAfterFinished))
	}

	// The main container
	if spec.Container != nil {
		if err := validateContainer(spec.Container, spec.Volumes); err != nil {
			errs = append(errs, fmt.Errorf("container: %w", err))
		}
	}

	// Init containers
	if len(spec.InitContainers) > 0 {
		if err := validateExtraContainers("initContainer", spec.InitContainers, spec.Volumes); err != nil {
			errs = append(errs, fmt.Errorf("initContainers: %w", err))
		}

		// Names must be unique across init containers and the main container
		if spec.Container != nil {
			for _, ic := range spec.InitContainers {
				if ic.Name == spec.Container.Name {
					errs = append(errs, fmt.Errorf("container name %q conflicts with init container name", spec.Container.Name))
				}
			}
		}
	}

	// Sidecars
	if len(spec.Sidecars) > 0 {
		if !opts.SidecarsEnabled {
			errs = append(errs, fmt.Errorf("sidecars are disabled: %s", opts.SidecarsDisabledReason))
		}

		if err := validateExtraContainers("sidecar", spec.Sidecars, spec.Volumes); err != nil {
			errs = append(errs, fmt.Errorf("sidecars: %w", err))
		}

		// Names must be unique across sidecars, the main container and init containers
		for _, sc := range spec.Sidecars {
			if spec.Container != nil && sc.Name == spec.Container.Name {
				errs = append(errs, fmt.Errorf("sidecar name %q conflicts with container name", sc.Name))
			}

			for _, ic := range spec.InitContainers {
				if sc.Name == ic.Name {
					errs = append(errs, fmt.Errorf("sidecar name %q conflicts with init container name", sc.Name))
				}
			}
		}
	}

	// Volumes
	if err := validateVolumes(spec.Volumes, spec.Container, spec.InitContainers, spec.Sidecars); err != nil {
		errs = append(errs, fmt.Errorf("volumes: %w", err))
	}

	// ImagePullSecrets
	if err := validateImagePullSecrets(spec.ImagePullSecrets); err != nil {
		errs = append(errs, fmt.Errorf("imagePullSecrets: %w", err))
	}

	// NodeSelector
	if err := validateNodeSelector(spec.NodeSelector); err != nil {
		errs = append(errs, fmt.Errorf("nodeSelector: %w", err))
	}

	if err := validateServiceAccountName(spec.ServiceAccountName); err != nil {
		errs = append(errs, fmt.Errorf("serviceAccountName: %w", err))
	}

	if err := validateDNSConfig(spec.DNSConfig); err != nil {
		errs = append(errs, fmt.Errorf("dnsConfig: %w", err))
	}

	if err := validateNetworkPolicy(spec.NetworkPolicy); err != nil {
		errs = append(errs, fmt.Errorf("networkPolicy: %w", err))
	}

	if len(errs) > 0 {
		return fmt.Errorf("spec: %v", errs)
	}

	return nil
}

func validateParams(params *actionv1.ParamsConfig) error {
	var errs []error

	// ExtractFields
	if len(params.ExtractFields) > 0 {
		for i, ef := range params.ExtractFields {
			if len(ef.FieldPaths) == 0 {
				errs = append(errs, fmt.Errorf("extractFields[%d]: fieldPaths must not be empty", i))
			}

			if ef.Name == "" {
				errs = append(errs, fmt.Errorf("extractFields[%d]: name must not be empty", i))
			}

			// Only supported targets
			validTargets := []string{"env", "labels"}
			for _, target := range ef.Targets {
				if !slices.Contains(validTargets, strings.ToLower(target)) {
					errs = append(errs, fmt.Errorf("extractFields[%d]: invalid target %q, valid targets: %v", i, target, validTargets))
				}
			}

			if ef.Name != "" && !extractFieldNameRegex.MatchString(ef.Name) {
				errs = append(errs, fmt.Errorf("extractFields[%d]: invalid name %q, must contains only upper cases", i, ef.Name))
			}
		}
	}

	if params.Limit < 0 {
		errs = append(errs, fmt.Errorf("limit must be >= 0"))
	}

	if params.TTL.MaxItems < 0 || params.TTL.MaxItems > MaxTTLMaxItems {
		errs = append(errs, fmt.Errorf("TTL MaxItems must be 0 or between %d and %d", MinTTLMaxItems, MaxTTLMaxItems))
	} else if params.TTL.MaxItems > 0 && params.TTL.MaxItems < MinTTLMaxItems {
		errs = append(errs, fmt.Errorf("TTL MaxItems must be 0 or between %d and %d", MinTTLMaxItems, MaxTTLMaxItems))
	}

	if params.TTL.MaxAge.Duration > MaxTTLMaxAge {
		errs = append(errs, fmt.Errorf("TTL MaxAge cannot be more %d", MaxTTLMaxAge))
	}

	if len(errs) > 0 {
		return fmt.Errorf("params: %v", errs)
	}

	return nil
}

func validateCron(cron *actionv1.CronConfig) error {
	var errs []error

	if cron.ConcurrencyPolicy != "" {
		valid := []string{actionv1.ConcurrencyPolicyAllow, actionv1.ConcurrencyPolicyForbid, actionv1.ConcurrencyPolicyReplace}

		if !slices.Contains(valid, cron.ConcurrencyPolicy) {
			errs = append(errs, fmt.Errorf("cron.concurrencyPolicy: unsupported value %q", cron.ConcurrencyPolicy))
		}
	}

	if cron.Schedule != "" {
		if err := validateCronExpression(cron.Schedule); err != nil {
			errs = append(errs, fmt.Errorf("cron.expression: %w", err))
		}
	}

	if cron.TimeZone != "" {
		if err := validateTimeZone(cron.TimeZone); err != nil {
			errs = append(errs, fmt.Errorf("cron.timezone: %w", err))
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("cron: %v", errs)
	}

	return nil
}

func validateContainer(c *actionv1.Container, volumes []actionv1.Volume) error {
	var errs []error

	// Container name
	if errList := validation.IsDNS1123Label(c.Name); len(errList) > 0 {
		return fmt.Errorf("invalid container name %q: %v", c.Name, errList)
	}

	// image
	if c.Image == "" {
		errs = append(errs, fmt.Errorf("image is required"))
	}

	// command
	if err := validateCommand(c.Command); err != nil {
		errs = append(errs, fmt.Errorf("command validation failed: %w", err))
	}

	// args
	if err := validateArgs(c.Args); err != nil {
		errs = append(errs, fmt.Errorf("args validation failed: %w", err))
	}

	// imagePullPolicy
	if c.ImagePullPolicy != "" {
		if err := validateImagePullPolicy(c.ImagePullPolicy); err != nil {
			errs = append(errs, fmt.Errorf("imagePullPolicy validation failed: %w", err))
		}
	} else {
		c.ImagePullPolicy = corev1.PullIfNotPresent
	}

	// env
	if len(c.Env) > 0 {
		if err := validateContainerEnv(c.Env, "container", c.Name); err != nil {
			errs = append(errs, err)
		}
	}

	// envFrom
	if err := validateEnvFrom(c.EnvFrom); err != nil {
		errs = append(errs, fmt.Errorf("envFrom validation failed: %w", err))
	}

	// resources
	if err := validateResources(c.Resources); err != nil {
		errs = append(errs, fmt.Errorf("resources validation failed: %w", err))
	}

	// volumeMounts
	if err := validateVolumeMounts(c.VolumeMounts, volumes); err != nil {
		errs = append(errs, fmt.Errorf("volumeMounts validation failed: %w", err))
	}

	if len(errs) > 0 {
		return fmt.Errorf("%v", errs)
	}

	return nil
}

// validateExtraContainers validates init containers or sidecars.
func validateExtraContainers(kind string, containers []actionv1.Container, volumes []actionv1.Volume) error {
	var errs []error

	seen := make(map[string]bool)

	for i, c := range containers {
		if errList := validation.IsDNS1123Label(c.Name); len(errList) > 0 {
			errs = append(errs, fmt.Errorf("%s[%d]: invalid name %q: %v", kind, i, c.Name, errList))
		}

		if seen[c.Name] {
			errs = append(errs, fmt.Errorf("%s[%d]: duplicate name %q", kind, i, c.Name))
		}
		seen[c.Name] = true

		if c.Image == "" {
			errs = append(errs, fmt.Errorf("%s[%d] (%s): image is required", kind, i, c.Name))
		}

		if len(c.Env) > 0 {
			if err := validateContainerEnv(c.Env, "container", c.Name); err != nil {
				errs = append(errs, err)
			}
		}

		if err := validateEnvFrom(c.EnvFrom); err != nil {
			errs = append(errs, fmt.Errorf("%s[%d] (%s): envFrom validation failed: %w", kind, i, c.Name, err))
		}

		if err := validateResources(c.Resources); err != nil {
			errs = append(errs, fmt.Errorf("%s[%d] (%s): resources validation failed: %w", kind, i, c.Name, err))
		}

		if err := validateVolumeMounts(c.VolumeMounts, volumes); err != nil {
			errs = append(errs, fmt.Errorf("%s[%d] (%s): volumeMounts validation failed: %w", kind, i, c.Name, err))
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("%v", errs)
	}

	return nil
}

// validateNetworkPolicy validates the network isolation config of an Action
func validateNetworkPolicy(cfg *actionv1.NetworkPolicyConfig) error {
	if cfg == nil || !cfg.Enabled {
		return nil
	}

	var errs []error

	allowSameNamespace := cfg.AllowSameNamespace == nil || *cfg.AllowSameNamespace
	allowDNS := cfg.AllowDNS == nil || *cfg.AllowDNS

	if !allowSameNamespace && !allowDNS && len(cfg.AllowEgressToNamespaces) == 0 && len(cfg.AllowEgressToCIDRs) == 0 && !cfg.AllowEgressToAPIServer {
		errs = append(errs, fmt.Errorf("blocks all traffic: enable allowSameNamespace/allowDNS or add allowed egress targets"))
	}

	for i, namespace := range cfg.AllowEgressToNamespaces {
		if errList := validation.IsDNS1123Label(namespace); len(errList) > 0 {
			errs = append(errs, fmt.Errorf("allowEgressToNamespaces[%d]: invalid namespace %q: %v", i, namespace, errList))
		}
	}

	for i, cidr := range cfg.AllowEgressToCIDRs {
		_, ipNet, err := net.ParseCIDR(cidr)
		if err != nil {
			errs = append(errs, fmt.Errorf("allowEgressToCIDRs[%d]: invalid CIDR %q: %v", i, cidr, err))
			continue
		}

		if ones, _ := ipNet.Mask.Size(); ones == 0 {
			errs = append(errs, fmt.Errorf("allowEgressToCIDRs[%d]: %q covers the whole address space; use enabled=false to allow everything", i, cidr))
		}
	}

	for i, port := range cfg.AllowEgressPorts {
		if port < 1 || port > 65535 {
			errs = append(errs, fmt.Errorf("allowEgressPorts[%d]: port %d out of range 1..65535", i, port))
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("%v", errs)
	}

	return nil
}

// ValidateActionName checks that the Action name fits a job_type label value
func ValidateActionName(name string) error {
	if name == "" {
		return nil
	}

	if errs := validation.IsDNS1123Label(name); len(errs) > 0 {
		return fmt.Errorf("action name %q is not usable as the %q label value (a lowercase RFC 1123 label: [a-z0-9], '-' inside, 1..%d characters, no dots): %s", name, "job_type", MaxActionNameLength, strings.Join(errs, "; "))
	}

	return nil
}
