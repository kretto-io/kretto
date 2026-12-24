package conf

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

const (
	// FeatureGateSidecarContainers enables native sidecars
	FeatureGatesSidecarContainers = "SidecarContainers"

	// failureTargetSinceMinor is the k8s version from which the controller publishes the
	// JobFailureTarget condition (a failure is announced in two steps: FailureTarget → Failed with
	// the same reason and lastProbeTime). It is a diagnostic hint, not a switch: the constant
	// exists in the API since 1.28 already, but the controller sets the condition by its own rules
	// and gates (JobPodFailurePolicy and others), so it cannot be turned on from outside and the
	// version serves a startup warning only
	failureTargetSinceMinor = 31
)

// featureGatesValue implements flag.Value for the --feature-gates flag in the
// "Key=true|false,Key2=true|false" format
type featureGatesValue struct {
	m *map[string]bool
}

func (f *featureGatesValue) Set(s string) error {
	if *f.m == nil {
		*f.m = make(map[string]bool)
	}

	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}

		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			return fmt.Errorf("invalid feature gate %q: expected Key=true|false", part)
		}

		key := strings.TrimSpace(kv[0])
		val, err := strconv.ParseBool(strings.TrimSpace(kv[1]))
		if err != nil {
			return fmt.Errorf("invalid boolean value for feature gate %q: %s", key, kv[1])
		}

		(*f.m)[key] = val
	}

	return nil
}

func (f *featureGatesValue) String() string {
	if f.m == nil || *f.m == nil || len(*f.m) == 0 {
		return ""
	}

	keys := make([]string, 0, len(*f.m))
	for k := range *f.m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%t", k, (*f.m)[k]))
	}

	return strings.Join(parts, ",")
}

// FeatureEnabled returns the feature gate value by name
func (c *Configuration) FeatureEnabled(name string) bool {
	return c.FeatureGates[name]
}

// SidecarsEnabled reports whether native sidecars are available on the cluster: >= 1.29 by
// default, 1.28 only with the feature gate on, < 1.28 unavailable
func (c *Configuration) SidecarsEnabled() bool {
	switch {
	case c.Kubernetes.VersionMinor >= 29:
		return true

	case c.Kubernetes.VersionMinor == 28:
		return c.FeatureEnabled(FeatureGatesSidecarContainers)

	default:
		return false
	}
}

// SidecarsDisabledReason returns why the sidecars are unavailable
func (c *Configuration) SidecarsDisabledReason() string {
	if c.SidecarsEnabled() {
		return ""
	}

	if c.Kubernetes.VersionMinor == 28 {
		return fmt.Sprintf("Kubernetes 1.28 requires --feature-gates=%s=true", FeatureGatesSidecarContainers)
	}

	return "Kubernetes < 1.28 does not support sidecar containers"
}

// FailureTargetAvailable reports whether the JobFailureTarget condition is expected on this cluster
func (c *Configuration) FailureTargetAvailable() bool {
	return c.Kubernetes.VersionMinor >= failureTargetSinceMinor
}

// FailureTargetUnavailableReason explains why the JobFailureTarget condition may be missing
func (c *Configuration) FailureTargetUnavailableReason() string {
	if c.FailureTargetAvailable() {
		return ""
	}

	if c.Kubernetes.VersionMinor == 0 {
		return "Kubernetes version is unknown"
	}

	return fmt.Sprintf("Kubernetes 1.%d may not publish the JobFailureTarget condition (expected since 1.%d). outcome.reason for failed jobs may stay empty", c.Kubernetes.VersionMinor, failureTargetSinceMinor)
}
