package actionrules

import (
	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func hostPathTypePtr(t corev1.HostPathType) *corev1.HostPathType {
	return &t
}

func int32Ptr(i int32) *int32 {
	return &i
}

// TestValidateCommand checks command field validation: an empty executable, null bytes and
// shell operators in the command name are rejected, while valid commands are allowed.
func TestValidateCommand(t *testing.T) {
	tests := []struct {
		name    string
		command []string
		wantErr bool
	}{
		{"empty", []string{}, false},
		{"simple", []string{"echo", "hellp"}, false},
		{"empty executable", []string{"", "arg"}, true},
		{"shell operator", []string{"ls && rm"}, true},
		{"shell operator later", []string{"ls", "&&", "rm"}, false},
		{"null byte", []string{"test\x00"}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateCommand(tt.command)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestValidateArgs checks argument validation (args): null bytes, control characters and too long strings
// are rejected, while tabs, newlines and an empty array are allowed.
func TestValidateArgs(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr bool
	}{
		{"empty", []string{}, false},
		{"valid", []string{"--verbose", "--output=json"}, false},
		{"null byte", []string{"test\x00"}, true},
		{"control character", []string{"test\x01"}, true},
		{"tab allowed", []string{"test\targ"}, false},
		{"newline allowed", []string{"test\nline"}, false},
		{"too long", []string{strings.Repeat("a", 4097)}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateArgs(tt.args)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestValidateCommandArgument checks individual arguments for length (at most 4096 characters), absence of null bytes and
// disallowed control characters (except \t, \n, \r).
func TestValidateCommandArgument(t *testing.T) {
	tests := []struct {
		name    string
		arg     string
		wantErr bool
	}{
		{"valid", "hello", false},
		{"too long", string(make([]byte, 4097)), true},
		{"exactly max length", strings.Repeat("a", 4096), false},
		{"null byte", "test\x00test", true},
		{"control char bell", "test\x07", true},
		{"control char escape", "test\x1b", true},
		{"tab allowed", "test\ttab", false},
		{"newline allowed", "test\nline", false},
		{"carriage return allowed", "test\rline", false},
		{"empty string", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateCommandArgument(tt.arg)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestValidateImagePullPolicy checks that only the standard image pull policies are allowed: Always, IfNotPresent, Never.
func TestValidateImagePullPolicy(t *testing.T) {
	tests := []struct {
		name   string
		policy corev1.PullPolicy
		valid  bool
	}{
		{"Always", corev1.PullAlways, true},
		{"IfNotPresent", corev1.PullIfNotPresent, true},
		{"Never", corev1.PullNever, true},
		{"Invalid", corev1.PullPolicy("Invalid"), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateImagePullPolicy(tt.policy)
			if tt.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

// TestValidateEnvVar checks validation of a single environment variable: exactly one of Value or ValueFrom must be set, and an empty name is forbidden.
func TestValidateEnvVar(t *testing.T) {
	tests := []struct {
		name    string
		env     corev1.EnvVar
		wantErr bool
	}{
		{
			name: "valid value",
			env: corev1.EnvVar{
				Name:  "MY_VAR",
				Value: "test",
			},
			wantErr: false,
		},
		{
			name: "valid valueFrom",
			env: corev1.EnvVar{
				Name: "MY_VAR",
				ValueFrom: &corev1.EnvVarSource{
					FieldRef: &corev1.ObjectFieldSelector{
						FieldPath: "metadata.name",
					},
				},
			},
			wantErr: false,
		},
		{
			name: "empty name",
			env: corev1.EnvVar{
				Name:  "",
				Value: "test",
			},
			wantErr: true,
		},
		{
			name: "both value and valueFrom",
			env: corev1.EnvVar{
				Name:  "MY_VAR",
				Value: "test",
				ValueFrom: &corev1.EnvVarSource{
					FieldRef: &corev1.ObjectFieldSelector{
						FieldPath: "metadata.name",
					},
				},
			},
			wantErr: true,
		},
		{
			name: "neither value nor valueFrom",
			env: corev1.EnvVar{
				Name: "MY_VAR",
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateEnvVar(tt.env)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestValidateEnvFrom checks validation of the envFrom list: empty source names are rejected,
// setting both configMapRef and secretRef, as well as duplicate sources with the same prefix.
func TestValidateEnvFrom(t *testing.T) {
	tests := []struct {
		name    string
		envFrom []corev1.EnvFromSource
		wantErr bool
	}{
		{
			name:    "empty",
			envFrom: []corev1.EnvFromSource{},
			wantErr: false,
		},
		{
			name: "validConfigMapRef",
			envFrom: []corev1.EnvFromSource{
				{
					ConfigMapRef: &corev1.ConfigMapEnvSource{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "my-config",
						},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "validSecretRef",
			envFrom: []corev1.EnvFromSource{
				{
					SecretRef: &corev1.SecretEnvSource{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "my-secret",
						},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "both configMapRef and secretRef",
			envFrom: []corev1.EnvFromSource{
				{
					ConfigMapRef: &corev1.ConfigMapEnvSource{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "my-config",
						},
					},
					SecretRef: &corev1.SecretEnvSource{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "my-secret",
						},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "empty configMapRef name",
			envFrom: []corev1.EnvFromSource{
				{
					ConfigMapRef: &corev1.ConfigMapEnvSource{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "",
						},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "empty secretRef name",
			envFrom: []corev1.EnvFromSource{
				{
					SecretRef: &corev1.SecretEnvSource{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "",
						},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "duplicate configMapRef",
			envFrom: []corev1.EnvFromSource{
				{
					ConfigMapRef: &corev1.ConfigMapEnvSource{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "my-config",
						},
					},
				},
				{
					ConfigMapRef: &corev1.ConfigMapEnvSource{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "my-config",
						},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "duplicate secretRef",
			envFrom: []corev1.EnvFromSource{
				{
					SecretRef: &corev1.SecretEnvSource{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "my-secret",
						},
					},
				},
				{
					SecretRef: &corev1.SecretEnvSource{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "my-secret",
						},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "duplicate with different prefix",
			envFrom: []corev1.EnvFromSource{
				{
					Prefix: "APP_",
					ConfigMapRef: &corev1.ConfigMapEnvSource{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "my-config",
						},
					},
				},
				{
					Prefix: "SYS_",
					ConfigMapRef: &corev1.ConfigMapEnvSource{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "my-config",
						},
					},
				},
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateEnvFrom(tt.envFrom)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestValidateImagePullSecrets checks imagePullSecrets validation: empty names, duplicates and invalid DNS names are forbidden.
func TestValidateImagePullSecrets(t *testing.T) {
	tests := []struct {
		name        string
		pullSecrets []corev1.LocalObjectReference
		wantErr     bool
	}{
		{
			name:        "empty",
			pullSecrets: []corev1.LocalObjectReference{},
			wantErr:     false,
		},
		{
			name: "valid",
			pullSecrets: []corev1.LocalObjectReference{
				{
					Name: "my-registry-secret",
				},
			},
			wantErr: false,
		},
		{
			name: "empty name",
			pullSecrets: []corev1.LocalObjectReference{
				{
					Name: "",
				},
			},
			wantErr: true,
		},
		{
			name: "duplicate names",
			pullSecrets: []corev1.LocalObjectReference{
				{
					Name: "secret1",
				},
				{
					Name: "secret1",
				},
			},
			wantErr: true,
		},
		{
			name: "invalid DNS name",
			pullSecrets: []corev1.LocalObjectReference{
				{
					Name: "INVALID_NAME_WITH_SPECIAL_CHARS",
				},
			},
			wantErr: true,
		},
		{
			name: "multiple balid",
			pullSecrets: []corev1.LocalObjectReference{
				{
					Name: "secret1",
				},
				{
					Name: "secret2",
				},
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateImagePullSecrets(tt.pullSecrets)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestValidateNodeSelector checks nodeSelector validation: empty values, invalid keys (including with a prefix) and invalid label values are forbidden.
func TestValidateNodeSelector(t *testing.T) {
	tests := []struct {
		name         string
		nodeSelector map[string]string
		wantErr      bool
	}{
		{
			name:         "empty",
			nodeSelector: map[string]string{},
			wantErr:      false,
		},
		{
			name: "valid simple key",
			nodeSelector: map[string]string{
				"disktype": "ssd",
			},
			wantErr: false,
		},
		{
			name: "valid key with prefix",
			nodeSelector: map[string]string{
				"example.com/zone": "us-east-1",
			},
			wantErr: false,
		},
		{
			name: "empty value",
			nodeSelector: map[string]string{
				"disktype": "",
			},
			wantErr: true,
		},
		{
			name: "invalid key",
			nodeSelector: map[string]string{
				"Invalid_key!": "value",
			},
			wantErr: true,
		},
		{
			name: "invalid prefix",
			nodeSelector: map[string]string{
				"Invalid_Prefix!/key": "value",
			},
			wantErr: true,
		},
		{
			name: "invalid value",
			nodeSelector: map[string]string{
				"key": "value with spaces",
			},
			wantErr: true,
		},
		{
			name: "multiple valid keys",
			nodeSelector: map[string]string{
				"disktype":               "ssd",
				"example.com/region":     "us-east",
				"kubernetes.io/hostname": "node-1",
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateNodeSelector(tt.nodeSelector)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestValidateServiceAccountName checks serviceAccountName validation:
// an empty value is allowed, a valid DNS-1123 name is allowed, while invalid names are rejected.
func TestValidateServiceAccountName(t *testing.T) {
	tests := []struct {
		name    string
		saName  string
		wantErr bool
	}{
		{name: "empty allowed", saName: "", wantErr: false},
		{name: "valid simple", saName: "report-sa", wantErr: false},
		{name: "valid with dots", saName: "sa.example.com", wantErr: false},
		{name: "uppercase rejected", saName: "Report-SA", wantErr: true},
		{name: "spaces rejected", saName: "report sa", wantErr: true},
		{name: "underscore rejected", saName: "report_sa", wantErr: true},
		{name: "leading dash rejected", saName: "-report", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateServiceAccountName(tt.saName)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestValidateResources checks resource requirements validation (resources): requests must not exceed limits.
func TestValidateResources(t *testing.T) {
	tests := []struct {
		name      string
		resources *corev1.ResourceRequirements
		wantErr   bool
	}{
		{
			name:      "nil",
			resources: nil,
			wantErr:   false,
		},
		{
			name: "valid",
			resources: &corev1.ResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("100m"),
					corev1.ResourceMemory: resource.MustParse("128Mi"),
				},
				Limits: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("500m"),
					corev1.ResourceMemory: resource.MustParse("256Mi"),
				},
			},
			wantErr: false,
		},
		{
			name: "request exceeds limit",
			resources: &corev1.ResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceCPU: resource.MustParse("1"),
				},
				Limits: corev1.ResourceList{
					corev1.ResourceCPU: resource.MustParse("500m"),
				},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateResources(tt.resources)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestValidateVolumes checks volume validation: unused volumes are forbidden, while a volume with a valid volumeMount is allowed.
func TestValidateVolumes(t *testing.T) {
	tests := []struct {
		name           string
		volumes        []actionv1.Volume
		container      *actionv1.Container
		initContainers []actionv1.Container
		sidecars       []actionv1.Container
		wantErr        bool
	}{
		{
			name:    "empty",
			volumes: []actionv1.Volume{},
			wantErr: false,
		},
		{
			name: "unused volume",
			volumes: []actionv1.Volume{
				{
					Name: "unused",
					VolumeSource: actionv1.VolumeSource{
						EmptyDir: &corev1.EmptyDirVolumeSource{},
					},
				},
			},
			container: &actionv1.Container{
				Name:  "main",
				Image: "nginx",
			},
			wantErr: true,
		},
		{
			name: "valid with mount",
			volumes: []actionv1.Volume{
				{
					Name: "data",
					VolumeSource: actionv1.VolumeSource{
						EmptyDir: &corev1.EmptyDirVolumeSource{},
					},
				},
			},
			container: &actionv1.Container{
				Name:  "main",
				Image: "nginx",
				VolumeMounts: []corev1.VolumeMount{
					{
						Name:      "data",
						MountPath: "/data",
					},
				},
			},
			wantErr: false,
		},
		{
			name: "valid volume used only by sidecar",
			volumes: []actionv1.Volume{
				{
					Name: "sidecar-data",
					VolumeSource: actionv1.VolumeSource{
						EmptyDir: &corev1.EmptyDirVolumeSource{},
					},
				},
			},
			container: &actionv1.Container{
				Name:  "main",
				Image: "nginx",
			},
			sidecars: []actionv1.Container{
				{
					Name:  "watcher",
					Image: "busybox",
					VolumeMounts: []corev1.VolumeMount{
						{
							Name:      "sidecar-data",
							MountPath: "/sidecar-data",
						},
					},
				},
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateVolumes(tt.volumes, tt.container, tt.initContainers, tt.sidecars)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestValidateVolumeSource checks that exactly one VolumeSource field must be set; empty or multiple sources are forbidden.
func TestValidateVolumeSource(t *testing.T) {
	tests := []struct {
		name    string
		source  actionv1.VolumeSource
		wantErr bool
	}{
		{
			name: "valid emptyDir",
			source: actionv1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{},
			},
			wantErr: false,
		},
		{
			name: "valid hostPath",
			source: actionv1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{
					Path: "/data",
				},
			},
			wantErr: false,
		},
		{
			name: "valid configMap",
			source: actionv1.VolumeSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{
						Name: "my-config",
					},
				},
			},
			wantErr: false,
		},
		{
			name: "valid secret",
			source: actionv1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName: "my-secret",
				},
			},
			wantErr: false,
		},
		{
			name: "valid PVC",
			source: actionv1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
					ClaimName: "my-pvc",
				},
			},
			wantErr: false,
		},
		{
			name:    "no source",
			source:  actionv1.VolumeSource{},
			wantErr: true,
		},
		{
			name: "multiple sources",
			source: actionv1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{},
				HostPath: &corev1.HostPathVolumeSource{
					Path: "/data",
				},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateVolumeSource(&tt.source, "test-vol", 0)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestValidateEmptyDir checks emptyDir specifics: sizeLimit is required for HugePages, and zero and negative values are forbidden.
func TestValidateEmptyDir(t *testing.T) {
	tests := []struct {
		name     string
		emptyDir *corev1.EmptyDirVolumeSource
		volName  string
		wantErr  bool
	}{
		{
			name:     "valid default",
			emptyDir: &corev1.EmptyDirVolumeSource{},
			volName:  "data",
			wantErr:  false,
		},
		{
			name: "valid memory medium",
			emptyDir: &corev1.EmptyDirVolumeSource{
				Medium: corev1.StorageMediumMemory,
			},
			volName: "data",
			wantErr: false,
		},
		{
			name: "hugepages without sizeLimit",
			emptyDir: &corev1.EmptyDirVolumeSource{
				Medium: corev1.StorageMediumHugePages,
			},
			volName: "data",
			wantErr: true,
		},
		{
			name: "hugepages with sizeLimit",
			emptyDir: &corev1.EmptyDirVolumeSource{
				Medium:    corev1.StorageMediumHugePages,
				SizeLimit: resource.NewQuantity(1048576, resource.Format("BinarySI")),
			},
			volName: "data",
			wantErr: false,
		},
		{
			name: "invalid medium",
			emptyDir: &corev1.EmptyDirVolumeSource{
				Medium: "InvalidMedium",
			},
			volName: "data",
			wantErr: true,
		},
		{
			name: "zero sizeLimit",
			emptyDir: &corev1.EmptyDirVolumeSource{
				SizeLimit: resource.NewQuantity(0, resource.Format("BinarySI")),
			},
			volName: "data",
			wantErr: true,
		},
		{
			name: "negative sizeLimit",
			emptyDir: &corev1.EmptyDirVolumeSource{
				SizeLimit: resource.NewQuantity(-1048576, resource.Format("BinarySI")),
			},
			volName: "data",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateEmptyDir(tt.emptyDir, tt.volName)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestValidateHostPath checks hostPath: the path must be absolute, and the type (if set) must be one of the allowed values.
func TestValidateHostPath(t *testing.T) {
	tests := []struct {
		name     string
		hostPath *corev1.HostPathVolumeSource
		volName  string
		wantErr  bool
	}{
		{
			name: "valid",
			hostPath: &corev1.HostPathVolumeSource{
				Path: "/data",
			},
			volName: "data",
			wantErr: false,
		},
		{
			name: "empty path",
			hostPath: &corev1.HostPathVolumeSource{
				Path: "",
			},
			volName: "data",
			wantErr: true,
		},
		{
			name: "relative path",
			hostPath: &corev1.HostPathVolumeSource{
				Path: "data",
			},
			volName: "data",
			wantErr: true,
		},
		{
			name: "valid type directory",
			hostPath: &corev1.HostPathVolumeSource{
				Path: "/data",
				Type: hostPathTypePtr(corev1.HostPathDirectory),
			},
			volName: "data",
			wantErr: false,
		},
		{
			name: "invalid type",
			hostPath: &corev1.HostPathVolumeSource{
				Path: "/data",
				Type: hostPathTypePtr(corev1.HostPathType("Invalid")),
			},
			volName: "data",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateHostPath(tt.hostPath, tt.volName)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestValidateConfigMapVolume checks a ConfigMap volume: the name is required, keys in items are unique,
// empty keys and paths in items are rejected and '..' in a path is forbidden.
func TestValidateConfigMapVolume(t *testing.T) {
	tests := []struct {
		name    string
		cm      *corev1.ConfigMapVolumeSource
		volName string
		wantErr bool
	}{
		{
			name: "valid",
			cm: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{
					Name: "my-config",
				},
			},
			volName: "config",
			wantErr: false,
		},
		{
			name: "empty name",
			cm: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{
					Name: "",
				},
			},
			volName: "config",
			wantErr: true,
		},
		{
			name: "valid items",
			cm: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{
					Name: "my-config",
				},
				Items: []corev1.KeyToPath{
					{Key: "key1", Path: "file1"},
					{Key: "key2", Path: "file2"},
				},
			},
			volName: "config",
			wantErr: false,
		},
		{
			name: "duplicate keys",
			cm: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{
					Name: "my-config",
				},
				Items: []corev1.KeyToPath{
					{Key: "key1", Path: "file1"},
					{Key: "key1", Path: "file2"},
				},
			},
			volName: "config",
			wantErr: true,
		},
		{
			name: "empty key in items",
			cm: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{
					Name: "my-config",
				},
				Items: []corev1.KeyToPath{
					{Key: "", Path: "file1"},
				},
			},
			volName: "config",
			wantErr: true,
		},
		{
			name: "empty path in items",
			cm: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{
					Name: "my-config",
				},
				Items: []corev1.KeyToPath{
					{Key: "key1", Path: ""},
				},
			},
			volName: "config",
			wantErr: true,
		},
		{
			name: "path with ..",
			cm: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{
					Name: "my-config",
				},
				Items: []corev1.KeyToPath{
					{Key: "key1", Path: "../escape"},
				},
			},
			volName: "config",
			wantErr: true,
		},
		{
			name: "valid defaultMode",
			cm: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{
					Name: "my-config",
				},
				DefaultMode: int32Ptr(0755),
			},
			volName: "config",
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateConfigMapVolume(tt.cm, tt.volName)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestValidateSecretVolume checks a Secret volume: the secret name is required, keys in items are unique and '..' in a path is forbidden.
func TestValidateSecretVolume(t *testing.T) {
	tests := []struct {
		name    string
		secret  *corev1.SecretVolumeSource
		volName string
		wantErr bool
	}{
		{
			name: "valid",
			secret: &corev1.SecretVolumeSource{
				SecretName: "my-secret",
			},
			volName: "secret",
			wantErr: false,
		},
		{
			name: "empty secretName",
			secret: &corev1.SecretVolumeSource{
				SecretName: "",
			},
			volName: "secret",
			wantErr: true,
		},
		{
			name: "duplicate keys",
			secret: &corev1.SecretVolumeSource{
				SecretName: "my-secret",
				Items: []corev1.KeyToPath{
					{Key: "key1", Path: "file1"},
					{Key: "key1", Path: "file2"},
				},
			},
			volName: "secret",
			wantErr: true,
		},
		{
			name: "path with ..",
			secret: &corev1.SecretVolumeSource{
				SecretName: "my-secret",
				Items: []corev1.KeyToPath{
					{Key: "key1", Path: "../escape"},
				},
			},
			volName: "secret",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateSecretVolume(tt.secret, tt.volName)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestValidatePVC checks a PVC volume: claimName is required and must match the DNS format.
func TestValidatePVC(t *testing.T) {
	tests := []struct {
		name    string
		pvc     *corev1.PersistentVolumeClaimVolumeSource
		volName string
		wantErr bool
	}{
		{
			name: "valid",
			pvc: &corev1.PersistentVolumeClaimVolumeSource{
				ClaimName: "my-pvc",
			},
			volName: "data",
			wantErr: false,
		},
		{
			name: "empty claimName",
			pvc: &corev1.PersistentVolumeClaimVolumeSource{
				ClaimName: "",
			},
			volName: "data",
			wantErr: true,
		},
		{
			name: "invalid DNS name",
			pvc: &corev1.PersistentVolumeClaimVolumeSource{
				ClaimName: "INVALID_PVC_NAME!",
			},
			volName: "data",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validatePVC(tt.pvc, tt.volName)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestValidateCronExpression checks cron expression parsing: standard formats are allowed, while nested CRON_TZ,
// invalid strings and extra fields are forbidden.
func TestValidateCronExpression(t *testing.T) {
	tests := []struct {
		name  string
		expr  string
		valid bool
	}{
		{"standard", "*/5 * * * *", true},
		{"hourly", "@hourly", true},
		{"daily", "@daily", true},
		{"invalid macro", "@every 5m", false},
		{"invalid chars", "invalid", false},
		{"too many fields", "*/5 * * * * *", false},
		{"CRON_TZ forbidden", "CRON_TZ=UTC */5 * * * *", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateCronExpression(tt.expr)
			if tt.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

// TestValidateTimeZone checks time zone validation: the string 'Local' and non-existent zones are rejected,
// while standard IANA zones are accepted.
func TestValidateTimeZone(t *testing.T) {
	tests := []struct {
		name  string
		tz    string
		valid bool
	}{
		{"UTC", "UTC", true},
		{"Europe/Moscow", "Europe/Moscow", true},
		{"Local forbidden", "Local", false},
		{"invalid", "Mars/City", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateTimeZone(tt.tz)
			if tt.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

// TestValidateDNSConfig checks dnsConfig validation: valid nameservers/searches/options
// are accepted, invalid IPs, empty/invalid search domains and invalid options are rejected.
func TestValidateDNSConfig(t *testing.T) {
	value := "5"

	tests := []struct {
		name      string
		dnsConfig *corev1.PodDNSConfig
		wantErr   bool
	}{
		{name: "nil allowed", dnsConfig: nil, wantErr: false},
		{
			name: "valid nameservers and searches",
			dnsConfig: &corev1.PodDNSConfig{
				Nameservers: []string{"8.8.8.8", "2001:db8::1"},
				Searches:    []string{"svc.cluster.local", ".example.com", "~"},
			},
			wantErr: false,
		},
		{
			name: "valid option with value",
			dnsConfig: &corev1.PodDNSConfig{
				Options: []corev1.PodDNSConfigOption{{Name: "ndots", Value: &value}},
			},
			wantErr: false,
		},
		{
			name: "valid option without value",
			dnsConfig: &corev1.PodDNSConfig{
				Options: []corev1.PodDNSConfigOption{{Name: "single-request"}},
			},
			wantErr: false,
		},
		{
			name: "invalid nameserver",
			dnsConfig: &corev1.PodDNSConfig{
				Nameservers: []string{"not-an-ip"},
			},
			wantErr: true,
		},
		{
			name: "empty search rejected",
			dnsConfig: &corev1.PodDNSConfig{
				Searches: []string{""},
			},
			wantErr: true,
		},
		{
			name: "invalid search rejected",
			dnsConfig: &corev1.PodDNSConfig{
				Searches: []string{"bad domain"},
			},
			wantErr: true,
		},
		{
			name: "empty option name rejected",
			dnsConfig: &corev1.PodDNSConfig{
				Options: []corev1.PodDNSConfigOption{{Name: ""}},
			},
			wantErr: true,
		},
		{
			name: "option name with space rejected",
			dnsConfig: &corev1.PodDNSConfig{
				Options: []corev1.PodDNSConfigOption{{Name: "ndots 5"}},
			},
			wantErr: true,
		},
		{
			name: "empty option value rejected",
			dnsConfig: &corev1.PodDNSConfig{
				Options: []corev1.PodDNSConfigOption{{Name: "ndots", Value: new(string)}},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateDNSConfig(tt.dnsConfig)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
