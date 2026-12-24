package v1alpha1

import (
	"testing"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// TestMetadata_GetValueByPath checks the getValueByPath function
//
// Scenarios:
// 1. Lookup at the top level
// 2. Lookup at the first nesting level
// 3. Lookup at the second nesting level
// 4. Lookup of a non-existent field at the top level
// 5. Lookup of a non-existent field at the first nesting level
// 6. Lookup by a path through a non-object (error)
// 7. Lookup by an empty path
// 8. Handling a numeric field
// 9. Handling a boolean field
func TestMetadata_GetValueByPath(t *testing.T) {
	tests := []struct {
		name     string
		data     map[string]interface{}
		path     string
		expected interface{}
		wantErr  bool
	}{
		{
			name: "simple top level field",
			data: map[string]interface{}{
				"id": "12345",
			},
			path:     "id",
			expected: "12345",
			wantErr:  false,
		},
		{
			name: "nested field",
			data: map[string]interface{}{
				"meta": map[string]interface{}{
					"trace_id": "trace-123",
				},
			},
			path:     "meta.trace_id",
			expected: "trace-123",
			wantErr:  false,
		},
		{
			name: "deeply nested field",
			data: map[string]interface{}{
				"payload": map[string]interface{}{
					"event": map[string]interface{}{
						"id": "event-456",
					},
				},
			},
			path:     "payload.event.id",
			expected: "event-456",
			wantErr:  false,
		},
		{
			name: "non-existent top level field",
			data: map[string]interface{}{
				"id": "12345",
			},
			path:     "nonexisten",
			expected: nil,
			wantErr:  false,
		},
		{
			name: "non-existen nested field",
			data: map[string]interface{}{
				"meta": map[string]interface{}{
					"trace_id": "trace-123",
				},
			},
			path:     "meta.nonexistent",
			expected: nil,
			wantErr:  false,
		},
		{
			name: "path to non-object",
			data: map[string]interface{}{
				"id": "12345",
			},
			path:     "id.something",
			expected: nil,
			wantErr:  true, // an error - an attempt to enter a non-object
		},
		{
			name: "empty path",
			data: map[string]interface{}{
				"id": "12345",
			},
			path:     "",
			expected: nil,
			wantErr:  false,
		},
		{
			name: "non-string value",
			data: map[string]interface{}{
				"id": 12345,
			},
			path:     "id",
			expected: 12345,
			wantErr:  false,
		},
		{
			name: "boolean value",
			data: map[string]interface{}{
				"enabled": true,
			},
			path:     "enabled",
			expected: true,
			wantErr:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := getValueByPath(tt.data, tt.path)

			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.expected, got)
			}
		})
	}
}

// TestMetadata_ExtractFields checks the ExtractFields function
//
// Scenarios:
// 1. Extracting one field
// 2. Extracting several fields
// 3. Extracting by the fieldPaths elements (after fallback)
// 4. Extracting by the target filter
// 5. Handling an empty input string
// 6. Handling a missing config
// 7. Handling invalid JSON
// 8. Handling non-string fields
// 9. Handling empty fieldPaths
func TestMetadata_ExtractFields(t *testing.T) {
	testJSON := `{
		"id": "0774a2aa-e699-46e6-bfd4-17509447f17f",
		"type": "perf",
		"numeric_id": 12345,
		"enabled": true,
		"payload": {
			"eventId": "af12ac60-82c5-4728-ad70-fd4c18889ede",
			"organizationId": "433201b2-608b-4caf-9253-3b8f8d58d8fe"
		},
		"meta": {
			"traceId": "trace-789",
			"version": "1.0"
		}
	}`

	tests := []struct {
		name           string
		target         string
		data           string
		extractConfigs []ExtractConfig
		expected       map[string]string
		wantErr        bool
	}{
		{
			name:   "extract single field",
			target: "env",
			data:   testJSON,
			extractConfigs: []ExtractConfig{
				{
					Targets:    []string{"env"},
					Name:       "TRACE_ID",
					FieldPaths: []string{"meta.traceId", "id", "payload.eventId"},
				},
			},
			expected: map[string]string{
				"TRACE_ID": "trace-789",
			},
			wantErr: false,
		},
		{
			name:   "extract multiple field",
			target: "env",
			data:   testJSON,
			extractConfigs: []ExtractConfig{
				{
					Targets:    []string{"env"},
					Name:       "TRACE_ID",
					FieldPaths: []string{"meta.traceId", "id"},
				},
				{
					Targets:    []string{"env"},
					Name:       "EVENT_ID",
					FieldPaths: []string{"payload.eventId"},
				},
				{
					Targets:    []string{"env"},
					Name:       "ORG_ID",
					FieldPaths: []string{"payload.organizationId"},
				},
			},
			expected: map[string]string{
				"TRACE_ID": "trace-789",
				"EVENT_ID": "af12ac60-82c5-4728-ad70-fd4c18889ede",
				"ORG_ID":   "433201b2-608b-4caf-9253-3b8f8d58d8fe",
			},
			wantErr: false,
		},
		{
			name:   "field not found -> fallback to next path",
			target: "env",
			data:   testJSON,
			extractConfigs: []ExtractConfig{
				{
					Targets:    []string{"env"},
					Name:       "TRACE_ID",
					FieldPaths: []string{"meta.nonexistent", "id", "payload.eventId"},
				},
			},
			expected: map[string]string{
				"TRACE_ID": "0774a2aa-e699-46e6-bfd4-17509447f17f",
			},
			wantErr: false,
		},
		{
			name:   "different targets -> only matching extracted",
			target: "env",
			data:   testJSON,
			extractConfigs: []ExtractConfig{
				{
					Targets:    []string{"env"},
					Name:       "TRACE_ID",
					FieldPaths: []string{"meta.traceId"},
				},
				{
					Targets:    []string{"labels"},
					Name:       "VERSION",
					FieldPaths: []string{"meta.version"},
				},
			},
			expected: map[string]string{
				"TRACE_ID": "trace-789",
			},
			wantErr: false,
		},
		{
			name:   "empty data string",
			target: "env",
			data:   "",
			extractConfigs: []ExtractConfig{
				{
					Targets:    []string{"env"},
					Name:       "TRACE_ID",
					FieldPaths: []string{"meta.traceId"},
				},
			},
			expected: nil,
			wantErr:  false,
		},
		{
			name:           "no configs",
			target:         "env",
			data:           testJSON,
			extractConfigs: []ExtractConfig{},
			expected:       map[string]string{},
			wantErr:        false,
		},
		{
			name:   "invalid json",
			target: "env",
			data:   "{invalid json",
			extractConfigs: []ExtractConfig{
				{
					Targets:    []string{"env"},
					Name:       "TRACE_ID",
					FieldPaths: []string{"meta.traceId"},
				},
			},
			expected: nil,
			wantErr:  true,
		},
		{
			name:   "non-string values to string",
			target: "env",
			data:   testJSON,
			extractConfigs: []ExtractConfig{
				{
					Targets:    []string{"env"},
					Name:       "NUMERIC_ID",
					FieldPaths: []string{"numeric_id"},
				},
				{
					Targets:    []string{"env"},
					Name:       "ENABLED",
					FieldPaths: []string{"enabled"},
				},
				{
					Targets:    []string{"env"},
					Name:       "STRING_ID",
					FieldPaths: []string{"id"},
				},
			},
			expected: map[string]string{
				"NUMERIC_ID": "12345",
				"ENABLED":    "true",
				"STRING_ID":  "0774a2aa-e699-46e6-bfd4-17509447f17f",
			},
			wantErr: false,
		},
		{
			name:   "empty fieldpath",
			target: "env",
			data:   testJSON,
			extractConfigs: []ExtractConfig{
				{
					Targets:    []string{"env"},
					Name:       "EMPTY",
					FieldPaths: []string{""},
				},
			},
			expected: map[string]string{},
			wantErr:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ExtractFields(tt.target, tt.data, tt.extractConfigs)

			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.expected, got)
			}
		})
	}
}

// TestMetadata_ExtractField checks the ExtractField function
//
// Scenarios:
// 1. Extracting an existing field
// 2. Handling a set of non-existent fields
// 3. Handling a mismatched target
// 4. Handling a mismatched name
// 5. Handling an empty input string
// 6. Handling an empty field name
// 7. Extracting the right field from multiple configs
// 8. Handling invalid JSON
func TestMetadata_ExtractField(t *testing.T) {
	testJSON := `{
		"id": "0774a2aa-e699-46e6-bfd4-17509447f17f",
		"type": "perf",
		"payload": {
			"eventId": "af12ac60-82c5-4728-ad70-fd4c18889ede"
		},
		"meta": {
			"traceId": "trace-789",
			"version": "1.0"
		}
	}`

	tests := []struct {
		name           string
		data           string
		target         string
		field          string
		extractConfigs []ExtractConfig
		expected       string
		wantErr        bool
	}{
		{
			name:   "extract existing field",
			data:   testJSON,
			target: "env",
			field:  "TRACE_ID",
			extractConfigs: []ExtractConfig{
				{
					Targets:    []string{"env"},
					Name:       "TRACE_ID",
					FieldPaths: []string{"meta.traceId", "id"},
				},
			},
			expected: "trace-789",
			wantErr:  false,
		},
		{
			name:   "field not found in any path",
			data:   testJSON,
			target: "env",
			field:  "TRACE_ID",
			extractConfigs: []ExtractConfig{
				{
					Targets:    []string{"env"},
					Name:       "TRACE_ID",
					FieldPaths: []string{"meta.nonexistent", "payload.nonexistent"},
				},
			},
			expected: "",
			wantErr:  false,
		},
		{
			name:   "wrong target",
			data:   testJSON,
			target: "labels",
			field:  "TRACE_ID",
			extractConfigs: []ExtractConfig{
				{
					Targets:    []string{"env"}, // Does not match the target
					Name:       "TRACE_ID",
					FieldPaths: []string{"meta.traceId"},
				},
			},
			expected: "",
			wantErr:  false,
		},
		{
			name:   "wrong field name",
			data:   testJSON,
			target: "env",
			field:  "WRONG_NAME",
			extractConfigs: []ExtractConfig{
				{
					Targets:    []string{"env"},
					Name:       "TRACE_ID",
					FieldPaths: []string{"meta.traceId"},
				},
			},
			expected: "",
			wantErr:  false,
		},
		{
			name:   "empty data",
			data:   "",
			target: "env",
			field:  "TRACE_ID",
			extractConfigs: []ExtractConfig{
				{
					Targets:    []string{"env"},
					Name:       "TRACE_ID",
					FieldPaths: []string{"meta.traceId"},
				},
			},
			expected: "",
			wantErr:  false,
		},
		{
			name:   "empty field name",
			data:   testJSON,
			target: "env",
			field:  "",
			extractConfigs: []ExtractConfig{
				{
					Targets:    []string{"env"},
					Name:       "TRACE_ID",
					FieldPaths: []string{"meta.traceId"},
				},
			},
			expected: "",
			wantErr:  false,
		},
		{
			name:   "multiple configs -> finds correct one",
			data:   testJSON,
			target: "env",
			field:  "EVENT_ID",
			extractConfigs: []ExtractConfig{
				{
					Targets:    []string{"env"},
					Name:       "TRACE_ID",
					FieldPaths: []string{"meta.traceId"},
				},
				{
					Targets:    []string{"env"},
					Name:       "EVENT_ID",
					FieldPaths: []string{"payload.eventId"},
				},
				{
					Targets:    []string{"env"},
					Name:       "VERSION",
					FieldPaths: []string{"meta.version"},
				},
			},
			expected: "af12ac60-82c5-4728-ad70-fd4c18889ede",
			wantErr:  false,
		},
		{
			name:   "invalid json",
			data:   "{invalid json",
			target: "env",
			field:  "TRACE_ID",
			extractConfigs: []ExtractConfig{
				{
					Targets:    []string{"env"},
					Name:       "TRACE_ID",
					FieldPaths: []string{"meta.traceId"},
				},
			},
			expected: "",
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ExtractField(tt.data, tt.target, tt.field, tt.extractConfigs)

			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.expected, got)
			}
		})
	}
}

// TestConvertFromCoreContainer checks the reverse conversion corev1.Container → Container CRD.
//
// Scenarios:
// 1. All supported fields are copied
// 2. Empty resources are not copied (Resources stays nil)
// 3. Resources with claims only are copied (claims count when checking for emptiness)
// 4. Unsupported fields (workingDir/securityContext/ports) are not copied
func TestConvertFromCoreContainer(t *testing.T) {
	runAsUser := int64(1000)

	tests := []struct {
		name string
		src  corev1.Container
		want Container
	}{
		{
			name: "all supported fields",
			src: corev1.Container{
				Name:    "app",
				Image:   "nginx:1.25",
				Command: []string{"/bin/sh"},
				Args:    []string{"-c", "echo hi"},
				Env:     []corev1.EnvVar{{Name: "A", Value: "b"}},
				EnvFrom: []corev1.EnvFromSource{{
					ConfigMapRef: &corev1.ConfigMapEnvSource{
						LocalObjectReference: corev1.LocalObjectReference{Name: "cm"},
					},
				}},
				ImagePullPolicy: corev1.PullAlways,
				VolumeMounts:    []corev1.VolumeMount{{Name: "vol", MountPath: "/mnt"}},
				Resources: corev1.ResourceRequirements{
					Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
					Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("128Mi")},
				},
			},
			want: Container{
				Name:    "app",
				Image:   "nginx:1.25",
				Command: []string{"/bin/sh"},
				Args:    []string{"-c", "echo hi"},
				Env:     []corev1.EnvVar{{Name: "A", Value: "b"}},
				EnvFrom: []corev1.EnvFromSource{{
					ConfigMapRef: &corev1.ConfigMapEnvSource{
						LocalObjectReference: corev1.LocalObjectReference{Name: "cm"},
					},
				}},
				ImagePullPolicy: corev1.PullAlways,
				VolumeMounts:    []corev1.VolumeMount{{Name: "vol", MountPath: "/mnt"}},
				Resources: &corev1.ResourceRequirements{
					Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
					Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("128Mi")},
				},
			},
		},
		{
			name: "empty resources are omitted",
			src:  corev1.Container{Name: "app", Image: "img"},
			want: Container{Name: "app", Image: "img"},
		},
		{
			name: "resources with claims only are preserved",
			src: corev1.Container{
				Name:  "app",
				Image: "img",
				Resources: corev1.ResourceRequirements{
					Claims: []corev1.ResourceClaim{{Name: "claim-1"}},
				},
			},
			want: Container{
				Name:  "app",
				Image: "img",
				Resources: &corev1.ResourceRequirements{
					Claims: []corev1.ResourceClaim{{Name: "claim-1"}},
				},
			},
		},
		{
			name: "unsupported container fields are dropped",
			src: corev1.Container{
				Name:            "app",
				Image:           "img",
				WorkingDir:      "/work",
				SecurityContext: &corev1.SecurityContext{RunAsUser: &runAsUser},
				Ports:           []corev1.ContainerPort{{ContainerPort: 8080}},
			},
			want: Container{Name: "app", Image: "img"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ConvertFromCoreContainer(tt.src)
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestConvertFromCoreVolumes checks the reverse conversion corev1.Volume → Volume CRD.
//
// Scenarios:
// 1. Supported volume sources are copied, no warnings
// 2. An unsupported source is not copied and goes into the warning
// 3. A mixed list: supported ones are kept, unsupported ones are flagged
// 4. Empty input → empty result without warnings
func TestConvertFromCoreVolumes(t *testing.T) {
	tests := []struct {
		name         string
		src          []corev1.Volume
		want         []Volume
		wantWarnings []string
	}{
		{
			name: "supported volume sources",
			src: []corev1.Volume{
				{Name: "v-empty", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
				{Name: "v-host", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/tmp"}}},
				{Name: "v-cm", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "cm"}}}},
				{Name: "v-secret", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "s"}}},
				{Name: "v-pvc", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "pvc"}}},
			},
			want: []Volume{
				{Name: "v-empty", VolumeSource: VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
				{Name: "v-host", VolumeSource: VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/tmp"}}},
				{Name: "v-cm", VolumeSource: VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "cm"}}}},
				{Name: "v-secret", VolumeSource: VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "s"}}},
				{Name: "v-pvc", VolumeSource: VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "pvc"}}},
			},
			wantWarnings: nil,
		},
		{
			name: "unsupported volume source produces warning",
			src: []corev1.Volume{
				{Name: "v-csi", VolumeSource: corev1.VolumeSource{CSI: &corev1.CSIVolumeSource{Driver: "secrets.example.com"}}},
			},
			want: []Volume{
				{Name: "v-csi", VolumeSource: VolumeSource{}},
			},
			wantWarnings: []string{`volume "v-csi": unsupported volume sources: csi`},
		},
		{
			name: "mixed supported and unsupported",
			src: []corev1.Volume{
				{Name: "v-empty", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
				{Name: "v-nfs", VolumeSource: corev1.VolumeSource{NFS: &corev1.NFSVolumeSource{Server: "s", Path: "/p"}}},
			},
			want: []Volume{
				{Name: "v-empty", VolumeSource: VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
				{Name: "v-nfs", VolumeSource: VolumeSource{}},
			},
			wantWarnings: []string{`volume "v-nfs": unsupported volume sources: nfs`},
		},
		{
			name:         "empty input",
			src:          nil,
			want:         []Volume{},
			wantWarnings: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, warnings := ConvertFromCoreVolumes(tt.src)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantWarnings, warnings)
		})
	}
}

// TestConvertFromCoreContainer_RoundTrip checks the symmetry of ConvertToCore/ConvertFromCoreContainer:
// Container → corev1.Container → Container keeps the supported fields.
func TestConvertFromCoreContainer_RoundTrip(t *testing.T) {
	src := Container{
		Name:            "app",
		Image:           "img",
		Command:         []string{"run"},
		Args:            []string{"--flag"},
		Env:             []corev1.EnvVar{{Name: "A", Value: "b"}},
		EnvFrom:         []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "s"}}}},
		ImagePullPolicy: corev1.PullIfNotPresent,
		VolumeMounts:    []corev1.VolumeMount{{Name: "v", MountPath: "/mnt"}},
		Resources: &corev1.ResourceRequirements{
			Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")},
		},
	}

	got := ConvertFromCoreContainer(src.ConvertToCore())

	assert.Equal(t, src, got)
}
