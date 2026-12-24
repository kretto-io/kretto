package actionrules

import (
	"fmt"
	"net"
	"regexp"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

var (
	envVarNameRegex       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	extractFieldNameRegex = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

	supportedFieldPaths = map[string]bool{
		"metadata.name":           true,
		"metadata.namespace":      true,
		"metadata.uid":            true,
		"metadata.labels":         true,
		"metadata.annotations":    true,
		"spec.nodeName":           true,
		"spec.serviceAccountName": true,
	}
)

// validateCommand validates the command array.
// Unlike validateArgs it requires the first element (the executable) to be non-empty.
func validateCommand(command []string) error {
	if len(command) == 0 {
		return nil
	}

	// 1. The executable must be set
	executable := command[0]
	if strings.TrimSpace(executable) == "" {
		return fmt.Errorf("executable in command cannot be an empty string")
	}

	// 2. Reject explicit attempts to use shell operators
	if err := checkForShellOperators(executable); err != nil {
		return err
	}

	// 3. Validate every argument, including the first one
	for i, arg := range command {
		if err := validateCommandArgument(arg); err != nil {
			return fmt.Errorf("command argument [%d] (%q): %v", i, arg, err)
		}
	}

	return nil
}

// validateArgs validates the args array
func validateArgs(args []string) error {
	for i, arg := range args {
		if err := validateCommandArgument(arg); err != nil {
			return fmt.Errorf("args[%d] (%q): %v", i, arg, err)
		}
	}

	return nil
}

// validateCommandArgument validates one command argument against the shared limits
func validateCommandArgument(arg string) error {
	// 1. Length limit
	if len(arg) > 4096 {
		return fmt.Errorf("argument too long (max 4096 chars)")
	}

	// 2. No NUL bytes
	if strings.Contains(arg, "\x00") {
		return fmt.Errorf("argument contains a null byte")
	}

	// Reject non-printable characters (tab and newline excepted)
	for _, r := range arg {
		if r < 32 && r != '\t' && r != '\n' && r != '\r' {
			return fmt.Errorf("argument contains control character: %U", r)
		}
	}

	return nil
}

// validateImagePullPolicy validates imagePullPolicy
func validateImagePullPolicy(imagePullPolicy corev1.PullPolicy) error {
	switch imagePullPolicy {
	case corev1.PullAlways, corev1.PullIfNotPresent, corev1.PullNever:
		return nil

	default:
		return fmt.Errorf("unsupported value: %s", imagePullPolicy)
	}
}

// validateEnvVar validates a single env var
func validateEnvVar(env corev1.EnvVar) error {
	// 1. Name
	if env.Name == "" {
		return fmt.Errorf("env name is required")
	}

	if !envVarNameRegex.MatchString(env.Name) {
		return fmt.Errorf("env[%s]: invalid name, must be a valid C identifier (regex: ^[A-Za-z_][A-Za-z0-9_]*$)", env.Name)
	}

	if len(env.Name) > 63 {
		return fmt.Errorf("env[%s]: name must be no more than 63 characters", env.Name)
	}

	// 2. Value vs ValueFrom
	if env.Value == "" && env.ValueFrom == nil {
		return fmt.Errorf("env[%s]: must specify either Value or ValueFrom", env.Name)
	}

	if env.Value != "" && env.ValueFrom != nil {
		return fmt.Errorf("env[%s]: cannot specify both Value and ValueFrom", env.Name)
	}

	// 3. ValueFrom
	if env.ValueFrom != nil {
		sourceCount := 0

		if ref := env.ValueFrom.ConfigMapKeyRef; ref != nil {
			if ref.Name == "" {
				return fmt.Errorf("env[%s]: configMapKeyRef.name is required", env.Name)
			}

			if ref.Key == "" {
				return fmt.Errorf("env[%s]: configMapKeyRef.key is required", env.Name)
			}
			sourceCount++
		}

		if ref := env.ValueFrom.SecretKeyRef; ref != nil {
			if ref.Name == "" {
				return fmt.Errorf("env[%s]: secretKeyRef.name is required", env.Name)
			}

			if ref.Key == "" {
				return fmt.Errorf("env[%s]: secretKeyRef.key is required", env.Name)
			}
			sourceCount++
		}

		if ref := env.ValueFrom.FieldRef; ref != nil {
			if ref.FieldPath == "" {
				return fmt.Errorf("env[%s]: fieldRef.fieldPath is required", env.Name)
			}

			if err := validateEnvVarFieldRef(env.ValueFrom.FieldRef); err != nil {
				return fmt.Errorf("env[%s]: %w", env.Name, err)
			}

			sourceCount++
		}

		if sourceCount == 0 {
			return fmt.Errorf("env[%s]: ValueFrom specified but no source configured", env.Name)
		}

		if sourceCount > 1 {
			return fmt.Errorf("env[%s]: cannot specify multiple ValueFrom sources", env.Name)
		}
	}

	return nil
}

// validateEnvVarFieldRef validates a fieldRef
func validateEnvVarFieldRef(fieldRef *corev1.ObjectFieldSelector) error {
	if fieldRef.APIVersion != "" && fieldRef.APIVersion != "v1" {
		return fmt.Errorf("unsupported apiVersion in fieldRef: %s", fieldRef.APIVersion)
	}

	supported, exists := supportedFieldPaths[fieldRef.FieldPath]
	if !exists {
		return fmt.Errorf("unsupported fieldPath: %s", fieldRef.FieldPath)
	}

	if !supported {
		return fmt.Errorf("fieldPath %s is supported but disabled", fieldRef.FieldPath)
	}

	return nil
}

// validateVolumeMounts validates volume mounts against the declared volumes
func validateVolumeMounts(volumeMounts []corev1.VolumeMount, volumes []actionv1.Volume) error {
	if len(volumeMounts) == 0 {
		return nil
	}

	if len(volumes) == 0 {
		return fmt.Errorf("volumeMounts specified but no volumes defined in pod spec")
	}

	// Index the declared volumes
	existingVolumes := make(map[string]bool)
	for _, vol := range volumes {
		existingVolumes[vol.Name] = true
	}

	// Every volumeMount must reference a declared volume
	for _, vm := range volumeMounts {
		if !existingVolumes[vm.Name] {
			return fmt.Errorf("volumeMount %q references non-existent volume", vm.Name)
		}
	}

	return nil
}

// validateEnvFrom validates envFrom
func validateEnvFrom(envFrom []corev1.EnvFromSource) error {
	if len(envFrom) == 0 {
		return nil
	}

	seen := make(map[string]bool)

	for i, ef := range envFrom {
		sourceCount := 0
		var sourceName string

		if ef.ConfigMapRef != nil {
			if ef.ConfigMapRef.Name == "" {
				return fmt.Errorf("envFrom[%d]: configMapRef.name is required", i)
			}
			sourceName = fmt.Sprintf("configmap:%s", ef.ConfigMapRef.Name)
			sourceCount++
		}

		if ef.SecretRef != nil {
			if ef.SecretRef.Name == "" {
				return fmt.Errorf("envFrom[%d]: secretRef.name is required", i)
			}
			sourceName = fmt.Sprintf("secret:%s", ef.SecretRef.Name)
			sourceCount++
		}

		if sourceCount == 0 {
			return fmt.Errorf("envFrom[%d]: must specify either configMapRef or secretRef", i)
		}

		if sourceCount > 1 {
			return fmt.Errorf("envFrom[%d]: cannot specify both configMapRef and secretRef", i)
		}

		// Duplicates, the prefix included
		fullName := ef.Prefix + sourceName
		if seen[fullName] {
			return fmt.Errorf("envFrom[%d]: duplicate source %q", i, fullName)
		}
		seen[fullName] = true
	}

	return nil
}

// validateResources validates resources
func validateResources(resources *corev1.ResourceRequirements) error {
	if resources == nil {
		return nil
	}

	// requests
	if resources.Requests != nil {
		for name, quantity := range resources.Requests {
			// Only supported resource types
			if name != corev1.ResourceCPU && name != corev1.ResourceMemory {
				return fmt.Errorf("unsupported resource type in requests: %s", name)
			}

			// The value must be positive
			if quantity.IsZero() {
				return fmt.Errorf("requests.%s: quantity cannot be zero", name)
			}

			if quantity.Sign() < 0 {
				return fmt.Errorf("requests.%s: quantity cannot be negative", name)
			}
		}
	}

	// limits
	if resources.Limits != nil {
		for name, quantity := range resources.Limits {
			// Only supported resource types
			if name != corev1.ResourceCPU && name != corev1.ResourceMemory {
				return fmt.Errorf("unsupported resource type in limits: %s", name)
			}

			// The value must be positive
			if quantity.IsZero() {
				return fmt.Errorf("limits.%s: quantity cannot be zero", name)
			}

			if quantity.Sign() < 0 {
				return fmt.Errorf("limits.%s: quantity cannot be negative", name)
			}
		}
	}

	// requests must not exceed limits
	if cpuReq, ok := resources.Requests[corev1.ResourceCPU]; ok {
		if cpuLim, ok := resources.Limits[corev1.ResourceCPU]; ok {
			if cpuReq.Cmp(cpuLim) > 0 {
				return fmt.Errorf("CPU requests (%s) exceeds limits (%s)", cpuReq.String(), cpuLim.String())
			}
		}
	}

	if memReq, ok := resources.Requests[corev1.ResourceMemory]; ok {
		if memLim, ok := resources.Limits[corev1.ResourceMemory]; ok {
			if memReq.Cmp(memLim) > 0 {
				return fmt.Errorf("memory requests (%s) exceeds limits (%s)", memReq.String(), memLim.String())
			}
		}
	}

	return nil
}

// validateImagePullSecrets validates imagePullSecrets
func validateImagePullSecrets(pullSecrets []corev1.LocalObjectReference) error {
	if len(pullSecrets) == 0 {
		return nil
	}

	seen := make(map[string]bool)
	for i, secret := range pullSecrets {
		if secret.Name == "" {
			return fmt.Errorf("imagePullSecrets[%d]: name is required", i)
		}

		if errs := validation.IsDNS1123Subdomain(secret.Name); len(errs) > 0 {
			return fmt.Errorf("imagePullSecrets[%d]: invalid name %q: %v", i, secret.Name, errs)
		}

		if len(secret.Name) > 253 {
			return fmt.Errorf("imagePullSecrets[%d]: name too long (max 253)", i)
		}

		if seen[secret.Name] {
			return fmt.Errorf("imagePullSecrets[%d]: duplicate name %q", i, secret.Name)
		}
		seen[secret.Name] = true
	}

	return nil
}

// validateNodeSelector validates nodeSelector
func validateNodeSelector(nodeSelector map[string]string) error {
	if len(nodeSelector) == 0 {
		return nil
	}

	for key, value := range nodeSelector {
		// 1. Value
		if value == "" {
			return fmt.Errorf("value for key %q is empty", key)
		}

		// 2. Key, allowing for an optional prefix
		if err := validateNodeSelectorKey(key); err != nil {
			return fmt.Errorf("%w", err)
		}

		// 3. Value must be a valid label value
		if errs := validation.IsValidLabelValue(value); len(errs) > 0 {
			return fmt.Errorf("invalid value %q for key %q: %v", value, key, errs)
		}
	}

	return nil
}

func validateNodeSelectorKey(key string) error {
	if strings.Contains(key, "/") {
		parts := strings.SplitN(key, "/", 2)
		if len(parts) != 2 {
			return fmt.Errorf("must be 'prefix/name' format")
		}
		prefix, name := parts[0], parts[1]

		if errs := validation.IsDNS1123Subdomain(prefix); len(errs) > 0 {
			return fmt.Errorf("invalid prefix %q: %v", prefix, errs)
		}

		if errs := validation.IsQualifiedName(name); len(errs) > 0 {
			return fmt.Errorf("invalid name part %q: %v", name, errs)
		}
	} else {
		// A plain key without a prefix
		if errs := validation.IsQualifiedName(key); len(errs) > 0 {
			return fmt.Errorf("invalid key: %v", errs)
		}
	}

	return nil
}

// validateVolumes validates volumes
func validateVolumes(volumes []actionv1.Volume, container *actionv1.Container, initContainers, sidecars []actionv1.Container) error {
	if len(volumes) == 0 {
		return nil
	}

	// Collect volume mounts from every container
	usedVolumes := make(map[string]bool)

	// From the main container
	if container != nil {
		for _, vm := range container.VolumeMounts {
			usedVolumes[vm.Name] = true
		}
	}

	// From init containers
	for _, ic := range initContainers {
		for _, vm := range ic.VolumeMounts {
			usedVolumes[vm.Name] = true
		}
	}

	// From sidecars
	for _, sc := range sidecars {
		for _, vm := range sc.VolumeMounts {
			usedVolumes[vm.Name] = true
		}
	}

	// Per-volume checks
	names := make(map[string]bool)

	for i, vol := range volumes {
		// 1. Name
		if vol.Name == "" {
			return fmt.Errorf("volumes[%d]: name is required", i)
		}

		// Name format
		if errs := validation.IsDNS1123Label(vol.Name); len(errs) > 0 {
			return fmt.Errorf("volumes[%d]: invalid name %q: %v", i, vol.Name, errs)
		}

		// 2. Usage
		if !usedVolumes[vol.Name] {
			return fmt.Errorf("volumes[%d]: volume %q is defined but not used in any container", i, vol.Name)
		}

		// 3. Duplicates
		if names[vol.Name] {
			return fmt.Errorf("volumes[%d]: duplicate volume name %q", i, vol.Name)
		}
		names[vol.Name] = true

		// 4. Source
		if err := validateVolumeSource(&vol.VolumeSource, vol.Name, i); err != nil {
			return err
		}
	}

	return nil
}

func validateVolumeSource(source *actionv1.VolumeSource, volName string, index int) error {
	sourceCount := 0

	if source.EmptyDir != nil {
		sourceCount++
		if err := validateEmptyDir(source.EmptyDir, volName); err != nil {
			return fmt.Errorf("volumes[%d].emptyDir: %w", index, err)
		}
	}

	if source.HostPath != nil {
		sourceCount++
		if err := validateHostPath(source.HostPath, volName); err != nil {
			return fmt.Errorf("volumes[%d].hostPath: %w", index, err)
		}
	}

	if source.ConfigMap != nil {
		sourceCount++
		if err := validateConfigMapVolume(source.ConfigMap, volName); err != nil {
			return fmt.Errorf("volumes[%d].configMap: %w", index, err)
		}
	}

	if source.Secret != nil {
		sourceCount++
		if err := validateSecretVolume(source.Secret, volName); err != nil {
			return fmt.Errorf("volumes[%d].secret: %w", index, err)
		}
	}

	if source.PersistentVolumeClaim != nil {
		sourceCount++
		if err := validatePVC(source.PersistentVolumeClaim, volName); err != nil {
			return fmt.Errorf("volumes[%d].persistentVolumeClaim: %w", index, err)
		}
	}

	if sourceCount == 0 {
		return fmt.Errorf("volumes[%d] (%s): no volume source specified", index, volName)
	}

	if sourceCount > 1 {
		return fmt.Errorf("volumes[%d] (%s): multiple volume sources specified", index, volName)
	}

	return nil
}

func validateEmptyDir(emptyDir *corev1.EmptyDirVolumeSource, volName string) error {
	if emptyDir.Medium != "" {
		validMediums := map[corev1.StorageMedium]bool{
			corev1.StorageMediumDefault:   true,
			corev1.StorageMediumMemory:    true,
			corev1.StorageMediumHugePages: true,
		}

		if !validMediums[emptyDir.Medium] {
			return fmt.Errorf("volume %q: invalid medium %q", volName, emptyDir.Medium)
		}

		if emptyDir.Medium == corev1.StorageMediumHugePages && emptyDir.SizeLimit == nil {
			return fmt.Errorf("volume %q: sizeLimit is required for HugePages medium", volName)
		}
	}

	if emptyDir.SizeLimit != nil {
		if emptyDir.SizeLimit.IsZero() {
			return fmt.Errorf("volume %q: sizeLimit cannot be zero", volName)
		}

		if emptyDir.SizeLimit.Sign() < 0 {
			return fmt.Errorf("volume %q: sizeLimit cannot be negative", volName)
		}
	}

	return nil
}

func validateHostPath(hostPath *corev1.HostPathVolumeSource, volName string) error {
	if hostPath.Path == "" {
		return fmt.Errorf("volume %q: path is required", volName)
	}

	if !strings.HasPrefix(hostPath.Path, "/") {
		return fmt.Errorf("volume %q: path must be absolute: %q", volName, hostPath.Path)
	}

	if hostPath.Type != nil {
		validTypes := map[corev1.HostPathType]bool{
			corev1.HostPathUnset:             true,
			corev1.HostPathDirectoryOrCreate: true,
			corev1.HostPathDirectory:         true,
			corev1.HostPathFileOrCreate:      true,
			corev1.HostPathFile:              true,
			corev1.HostPathSocket:            true,
			corev1.HostPathCharDev:           true,
			corev1.HostPathBlockDev:          true,
		}

		if !validTypes[*hostPath.Type] {
			return fmt.Errorf("volume %q: invalid type %q", volName, *hostPath.Type)
		}
	}

	return nil
}

func validateConfigMapVolume(cm *corev1.ConfigMapVolumeSource, volName string) error {
	if cm.Name == "" {
		return fmt.Errorf("volume %q: name is required", volName)
	}

	if errs := validation.IsDNS1123Subdomain(cm.Name); len(errs) > 0 {
		return fmt.Errorf("volume %q: invalid configmap name %q: %v", volName, cm.Name, errs)
	}

	seenKeys := make(map[string]bool)
	for i, item := range cm.Items {
		if item.Key == "" {
			return fmt.Errorf("volume %q: items[%d]: key is required", volName, i)
		}

		if item.Path == "" {
			return fmt.Errorf("volume %q: items[%d]: path is required", volName, i)
		}

		if seenKeys[item.Key] {
			return fmt.Errorf("volume %q: items[%d]: duplicate key %q", volName, i, item.Key)
		}
		seenKeys[item.Key] = true

		// The path must not escape its base
		if strings.Contains(item.Path, "..") {
			return fmt.Errorf("volume %q: items[%d]: path contains '..' which is not allowed", volName, i)
		}
	}

	// DefaultMode
	if cm.DefaultMode != nil {
		if *cm.DefaultMode < 0 || *cm.DefaultMode > 0777 {
			return fmt.Errorf("volume %q: defaultMode must be between 0 and 0777", volName)
		}
	}

	return nil
}

func validateSecretVolume(secret *corev1.SecretVolumeSource, volName string) error {
	if secret.SecretName == "" {
		return fmt.Errorf("volume %q: secretName is required", volName)
	}

	// Secret name format
	if errs := validation.IsDNS1123Subdomain(secret.SecretName); len(errs) > 0 {
		return fmt.Errorf("volume %q: invalid secret name %q: %v", volName, secret.SecretName, errs)
	}

	// Items
	seenKeys := make(map[string]bool)
	for i, item := range secret.Items {
		if item.Key == "" {
			return fmt.Errorf("volume %q: items[%d]: key is required", volName, i)
		}

		if item.Path == "" {
			return fmt.Errorf("volume %q: items[%d]: path is required", volName, i)
		}

		if seenKeys[item.Key] {
			return fmt.Errorf("volume %q: items[%d]: duplicate key %q", volName, i, item.Key)
		}
		seenKeys[item.Key] = true

		if strings.Contains(item.Path, "..") {
			return fmt.Errorf("volume %q: items[%d]: path contains '..'", volName, i)
		}
	}

	// DefaultMode
	if secret.DefaultMode != nil {
		if *secret.DefaultMode < 0 || *secret.DefaultMode > 0777 {
			return fmt.Errorf("volume %q: defaultMode must be between 0 and 0777", volName)
		}
	}

	return nil
}

// validatePVC validates a PersistentVolumeClaim volume source
func validatePVC(pvc *corev1.PersistentVolumeClaimVolumeSource, volName string) error {
	if pvc.ClaimName == "" {
		return fmt.Errorf("volume %q: claimName is required", volName)
	}

	// PVC name format
	if errs := validation.IsDNS1123Subdomain(pvc.ClaimName); len(errs) > 0 {
		return fmt.Errorf("volume %q: invalid claimName %q: %v", volName, pvc.ClaimName, errs)
	}

	return nil
}

// validateCronExpression validates a cron expression against the Kubernetes format
func validateCronExpression(expr string) error {
	expr = strings.TrimSpace(expr)

	// 1. No nested CRON_TZ
	// https://kubernetes.io/docs/concepts/workloads/controllers/cron-jobs/#unsupported-timezone-specification
	upperExpr := strings.ToUpper(expr)
	if strings.Contains(upperExpr, "CRON_TZ") || strings.Contains(upperExpr, "TZ") {
		return fmt.Errorf("CRON_TZ or TZ prefix is not allowed in expression: %q", expr)
	}

	// 2. Parse with standard fields and the allowed descriptors
	cronParser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)
	_, err := cronParser.Parse(expr)
	if err != nil {
		return fmt.Errorf("invalid cron expression %q: %w", expr, err)
	}

	// 3. Field count
	fields := strings.Fields(expr)
	switch len(fields) {
	case 1:
		// https://kubernetes.io/docs/concepts/workloads/controllers/cron-jobs/#schedule-syntax
		supportedCronScheduleMacros := map[string]bool{
			"@yearly":   true,
			"@annually": true,
			"@monthly":  true,
			"@weekly":   true,
			"@daily":    true,
			"@midnight": true,
			"@hourly":   true,
		}

		if !supportedCronScheduleMacros[strings.ToLower(fields[0])] {
			return fmt.Errorf("single-field expression %q is not a supported in Kubernetes", expr)
		}

	case 5:
		// Ok

	default:
		return fmt.Errorf("expression %q has %d fields, expected exactly 5 fields", expr, len(fields))
	}

	return nil
}

// validateTimeZone checks for a valid IANA time zone, as required by .spec.timeZone of a Kubernetes CronJob.
func validateTimeZone(tz string) error {
	if strings.EqualFold(tz, "Local") {
		return fmt.Errorf("timeZone cannot be %q, use a specific IANA zone like \"Etc/UTC\" or leave empty for controller local time", tz)
	}

	_, err := time.LoadLocation(tz)
	if err != nil {
		return fmt.Errorf("invalid timeZone %q: %w", tz, err)
	}

	return nil
}

// checkForShellOperators rejects characters the shell would interpret
func checkForShellOperators(s string) error {
	shellOperators := []string{"|", "&", ";", "`", "$(", "${", ">", "<"}
	for _, op := range shellOperators {
		if strings.Contains(s, op) {
			return fmt.Errorf("string contains a shell operator '%s' which is unsafe: %q", op, s)
		}
	}

	return nil
}

// validateContainerEnv validates container env vars (main or init)
func validateContainerEnv(envVars []corev1.EnvVar, containerType string, containerName string) error {
	protectedEnvVars := map[string]bool{
		"KUBERNETES_SERVICE_HOST": true,
		"KUBERNETES_SERVICE_PORT": true,
	}

	envNames := make(map[string]bool)

	for i, env := range envVars {
		if protectedEnvVars[env.Name] {
			return fmt.Errorf("%s (%s): cannot override protected env var: %s", containerType, containerName, env.Name)
		}

		if envNames[env.Name] {
			return fmt.Errorf("%s (%s): duplicate env var: %s", containerType, containerName, env.Name)
		}
		envNames[env.Name] = true

		if err := validateEnvVar(env); err != nil {
			return fmt.Errorf("%s (%s): env [%d] (%s) validation failed: %w", containerType, containerName, i, env.Name, err)
		}
	}

	return nil
}

// validateServiceAccountName validates serviceAccountName
func validateServiceAccountName(name string) error {
	if name == "" {
		return nil
	}

	if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
		return fmt.Errorf("invalid serviceAccountName %q: %v", name, errs)
	}

	return nil
}

// validateDNSConfig validates the pod dnsConfig: nameservers must be IP addresses,
// searches must be valid search domains, options must be proper name/value pairs
func validateDNSConfig(dnsConfig *corev1.PodDNSConfig) error {
	if dnsConfig == nil {
		return nil
	}

	for i, ns := range dnsConfig.Nameservers {
		if net.ParseIP(ns) == nil {
			return fmt.Errorf("nameservers[%d]: must be valid IP address, got %q", i, ns)
		}
	}

	for i, search := range dnsConfig.Searches {
		if err := validateSearchDomain(search); err != nil {
			return fmt.Errorf("searches[%d]: %w", i, err)
		}
	}

	for i, opt := range dnsConfig.Options {
		if err := validateDNSConfigOption(opt); err != nil {
			return fmt.Errorf("options[%d]: %w", i, err)
		}
	}

	return nil
}

// validateSearchDomain checks a single search domain. An optional leading
// dot and the special "~" (as in resolv.conf) are allowed
func validateSearchDomain(search string) error {
	if search == "" {
		return fmt.Errorf("must not be empty")
	}

	domain := strings.TrimPrefix(search, ".")
	if domain == "~" {
		return nil
	}

	if errs := validation.IsDNS1123Subdomain(domain); len(errs) > 0 {
		return fmt.Errorf("invalid search domain %q: %v", search, errs)
	}

	return nil
}

// validateDNSConfigOption checks a single resolver option
func validateDNSConfigOption(opt corev1.PodDNSConfigOption) error {
	if opt.Name == "" {
		return fmt.Errorf("name is required")
	}

	if strings.Contains(opt.Name, " ") {
		return fmt.Errorf("invalid name %q: must not contain spaces", opt.Name)
	}

	if opt.Value != nil {
		if *opt.Value == "" {
			return fmt.Errorf("value must not be empty")
		}

		if strings.Contains(*opt.Value, "\n") {
			return fmt.Errorf("invalid value %q: must not contain newline", *opt.Value)
		}
	}

	return nil
}
