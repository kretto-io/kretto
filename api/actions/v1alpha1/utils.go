package v1alpha1

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

func (c *Container) ConvertToCore() corev1.Container {
	container := corev1.Container{
		Name:            c.Name,
		Image:           c.Image,
		Command:         c.Command,
		Args:            c.Args,
		Env:             c.Env,
		EnvFrom:         c.EnvFrom,
		ImagePullPolicy: c.ImagePullPolicy,
		VolumeMounts:    c.VolumeMounts,
	}

	if c.Resources != nil {
		container.Resources = corev1.ResourceRequirements{
			Requests: corev1.ResourceList{},
			Limits:   corev1.ResourceList{},
		}

		if c.Resources != nil {
			container.Resources = *c.Resources
		}
	}

	return container
}

// ExtractFields extracts fields from JSON data based on the provided configuration.
func ExtractFields(target, data string, extractFields []ExtractConfig) (map[string]string, error) {
	if data == "" {
		return nil, nil
	}

	var parts map[string]interface{}
	if err := json.Unmarshal([]byte(data), &parts); err != nil {
		return nil, fmt.Errorf("failed to parse JSON: %w", err)
	}

	result := make(map[string]string)

	for _, config := range extractFields {
		if !slices.Contains(config.Targets, target) {
			continue
		}

		for _, path := range config.FieldPaths {
			value, err := getValueByPath(parts, path)
			if err != nil || value == nil {
				// Try the next path
				continue
			}

			str := fmt.Sprint(value)
			if str != "" {
				result[config.Name] = str
				break
			}
		}
	}

	return result, nil
}

// The function extracts a value from json by key
func getValueByPath(data map[string]interface{}, path string) (interface{}, error) {
	if path == "" {
		return nil, nil
	}

	parts := strings.Split(path, ".")
	current := interface{}(data)

	for _, part := range parts {
		switch v := current.(type) {
		case map[string]interface{}:
			current = v[part]

		default:
			return nil, fmt.Errorf("cannot access %s in non-object", part)
		}

		if current == nil {
			return nil, nil
		}
	}

	return current, nil
}

// ExtractField extracts a single field from JSON data based on the provided configuration.
func ExtractField(data, target, field string, extractConfigs []ExtractConfig) (string, error) {
	if data == "" || field == "" {
		return "", nil
	}

	var parts map[string]interface{}
	if err := json.Unmarshal([]byte(data), &parts); err != nil {
		return "", fmt.Errorf("failed to parse JSON: %w", err)
	}

	for _, config := range extractConfigs {
		if !slices.Contains(config.Targets, target) {
			continue
		}

		if config.Name == strings.ToUpper(field) {
			for _, path := range config.FieldPaths {
				value, err := getValueByPath(parts, path)
				if err != nil {
					// Try the next path
					continue
				}

				if str, ok := value.(string); ok && str != "" {
					return str, nil
				}
			}
		}
	}

	// Nothing found
	return "", nil
}

// ConvertFromCoreContainer builds a CRD Container from a corev1.Container.
// The inverse of ConvertToCore: only fields supported by the Action CRD are copied.
// corev1.Container fields with no CRD counterpart are dropped.
func ConvertFromCoreContainer(cc corev1.Container) Container {
	container := Container{
		Name:            cc.Name,
		Image:           cc.Image,
		Command:         cc.Command,
		Args:            cc.Args,
		Env:             cc.Env,
		EnvFrom:         cc.EnvFrom,
		ImagePullPolicy: cc.ImagePullPolicy,
		VolumeMounts:    cc.VolumeMounts,
	}

	if !resourceRequirementsEmpty(cc.Resources) {
		resources := cc.Resources
		container.Resources = &resources
	}

	return container
}

// resourceRequirementsEmpty reports whether container resource requirements are empty
func resourceRequirementsEmpty(r corev1.ResourceRequirements) bool {
	return len(r.Limits) == 0 && len(r.Requests) == 0 && len(r.Claims) == 0
}

// ConvertFromCoreVolumes converts corev1.Volume values into CRD Volumes.
// Only sources present in the Action CRD are supported.
// Unsupported sources are not copied and are returned as the second
// result as warnings (to report data loss during import).
func ConvertFromCoreVolumes(coreVolumes []corev1.Volume) ([]Volume, []string) {
	volumes := make([]Volume, 0, len(coreVolumes))
	var warnings []string

	for _, cv := range coreVolumes {
		volume := Volume{
			Name: cv.Name,
			VolumeSource: VolumeSource{
				EmptyDir:              cv.EmptyDir,
				HostPath:              cv.HostPath,
				ConfigMap:             cv.ConfigMap,
				Secret:                cv.Secret,
				PersistentVolumeClaim: cv.PersistentVolumeClaim,
			},
		}

		if unsupported := unsupportedVolumeSources(cv.VolumeSource); len(unsupported) > 0 {
			warnings = append(warnings, fmt.Sprintf("volume %q: unsupported volume sources: %s", cv.Name, strings.Join(unsupported, ", ")))
		}

		volumes = append(volumes, volume)
	}

	return volumes, warnings
}

// unsupportedVolumeSources returns json names of volume sources that are set
// in corev1.VolumeSource but not supported by the Action CRD
func unsupportedVolumeSources(src corev1.VolumeSource) []string {
	supported := map[string]bool{
		"emptyDir":              true,
		"hostPath":              true,
		"configMap":             true,
		"secret":                true,
		"persistentVolumeClaim": true,
	}

	var result []string

	v := reflect.ValueOf(src)
	t := v.Type()

	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		jsonName := strings.Split(field.Tag.Get("json"), ",")[0]
		if supported[jsonName] {
			continue
		}

		value := v.Field(i)
		if value.Kind() == reflect.Ptr && !value.IsNil() {
			result = append(result, jsonName)
		}
	}

	return result
}
