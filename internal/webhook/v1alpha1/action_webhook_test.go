package v1alpha1

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/log"
)

// TestValidateAction_UpdateRejectsNameTooLongForLabel checks that an Action update
// is validated by the same rule as creation (otherwise a long name could be slipped through
// via UPDATE, while the job_type label is already truncated).
func TestValidateAction_UpdateRejectsNameTooLongForLabel(t *testing.T) {
	validator := &ActionValidator{}

	newAction := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: strings.Repeat("a", 64)},
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{
					Name:  "main",
					Image: "nginx:latest",
				},
			},
		},
	}

	_, err := validator.ValidateUpdate(context.Background(), newAction, newAction)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "job_type")
}

// TestValidateAction_Spec_Required checks that the webhook rejects creating an Action whose spec.spec is nil (absent).
func TestValidateAction_Spec_Required(t *testing.T) {
	validator := &ActionValidator{}

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test",
		},
		Spec: actionv1.ActionSpec{
			Spec: nil,
		},
	}

	_, err := validator.ValidateCreate(context.Background(), action)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "spec is required")
}

// TestValidateAction_Container_ImageRequired checks that the webhook rejects creating an Action if the main container has no image.
func TestValidateAction_Container_ImageRequired(t *testing.T) {
	validator := &ActionValidator{}

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test",
		},
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{
					Name:  "main",
					Image: "",
				},
			},
		},
	}

	_, err := validator.ValidateCreate(context.Background(), action)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "image is required")
}

// TestValidateAction_Container_Valid checks successful validation of a minimal valid Action with the main container name and image set.
func TestValidateAction_Container_Valid(t *testing.T) {
	validator := &ActionValidator{}

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test",
		},
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{
					Name:  "main",
					Image: "nginx:latest",
				},
			},
		},
	}

	_, err := validator.ValidateCreate(context.Background(), action)
	require.NoError(t, err)
}

// TestValidateAction_ProtectedEnvVars checks that the webhook forbids overriding protected environment variables in the main container.
func TestValidateAction_ProtectedEnvVars(t *testing.T) {
	validator := &ActionValidator{}

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test",
		},
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{
					Name:  "main",
					Image: "nginx:latest",
					Env: []corev1.EnvVar{
						{
							Name:  "KUBERNETES_SERVICE_HOST",
							Value: "test",
						},
					},
				},
			},
		},
	}

	_, err := validator.ValidateCreate(context.Background(), action)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot override protected env var")
}

// TestValidateAction_InitContainer_NameConflict checks that the webhook rejects creating an init container whose name matches the main container name.
func TestValidateAction_InitContainer_NameConflict(t *testing.T) {
	validator := &ActionValidator{}

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test",
		},
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{
					Name:  "main",
					Image: "nginx:latest",
				},
				InitContainers: []actionv1.Container{
					{
						Name:  "main",
						Image: "busybox",
					},
				},
			},
		},
	}

	_, err := validator.ValidateCreate(context.Background(), action)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "conflicts with init container name")
}

// TestValidateAction_Cron_Schedule checks cron schedule validation: the standard format and macros must be accepted, while invalid strings are rejected.
func TestValidateAction_Cron_Schedule(t *testing.T) {
	validator := &ActionValidator{}

	tests := []struct {
		name     string
		schedule string
		valid    bool
	}{
		{"valid standard", "*/5 * * * *", true},
		{"valid macro", "@daily", true},
		{"invalid", "invalid", false},
		{"too many fields", "*/5 * * * * *", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			action := &actionv1.Action{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test",
				},
				Spec: actionv1.ActionSpec{
					Spec: &actionv1.SpecConfig{
						Container: &actionv1.Container{
							Name:  "main",
							Image: "nginx:latest",
						},
					},
					Cron: &actionv1.CronConfig{
						Schedule: tt.schedule,
					},
				},
			}

			_, err := validator.ValidateCreate(context.Background(), action)
			if tt.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

// TestValidateAction_ExtractFields checks validation of field extraction parameters: allowed targets,
// the uppercase name requirement and the rejection of unknown targets.
func TestValidateAction_ExtractFields(t *testing.T) {
	validator := &ActionValidator{}

	tests := []struct {
		name    string
		fields  []actionv1.ExtractConfig
		wantErr bool
	}{
		{
			name: "valid",
			fields: []actionv1.ExtractConfig{
				{
					Targets:    []string{"env", "labels"},
					FieldPaths: []string{"trace_id"},
					Name:       "TRACE_ID",
				},
			},
			wantErr: false,
		},
		{
			name: "invalid target",
			fields: []actionv1.ExtractConfig{
				{
					Targets:    []string{"invalid"},
					FieldPaths: []string{"trace_id"},
					Name:       "TRACE_ID",
				},
			},
			wantErr: true,
		},
		{
			name: "name not uppercase",
			fields: []actionv1.ExtractConfig{
				{
					Targets:    []string{"env"},
					FieldPaths: []string{"trace_id"},
					Name:       "trace_id",
				},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			action := &actionv1.Action{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test",
				},
				Spec: actionv1.ActionSpec{
					Spec: &actionv1.SpecConfig{
						Container: &actionv1.Container{
							Name:  "main",
							Image: "nginx:latest",
						},
					},
					Params: &actionv1.ParamsConfig{
						ExtractFields: tt.fields,
					},
				},
			}

			_, err := validator.ValidateCreate(context.Background(), action)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestValidateAction_InitContainer_DuplicateEnv checks that the webhook forbids duplicate environment variable names in init containers.
func TestValidateAction_InitContainer_DuplicateEnv(t *testing.T) {
	validator := &ActionValidator{}

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test",
		},
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{
					Name:  "main",
					Image: "nginx:latest",
				},
				InitContainers: []actionv1.Container{
					{
						Name:  "init",
						Image: "busybox",
						Env: []corev1.EnvVar{
							{Name: "MY_VAR", Value: "value1"},
							{Name: "MY_VAR", Value: "value2"},
						},
					},
				},
			},
		},
	}

	_, err := validator.ValidateCreate(context.Background(), action)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duplicate env var")
}

// TestValidateAction_InitContainer_ProtectedEnv checks that the webhook forbids overriding
// protected environment variables in init containers.
func TestValidateAction_InitContainer_ProtectedEnv(t *testing.T) {
	validator := &ActionValidator{}

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test",
		},
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{
					Name:  "main",
					Image: "nginx:latest",
				},
				InitContainers: []actionv1.Container{
					{
						Name:  "init",
						Image: "busybox",
						Env: []corev1.EnvVar{
							{Name: "KUBERNETES_SERVICE_HOST", Value: "test"},
						},
					},
				},
			},
		},
	}

	_, err := validator.ValidateCreate(context.Background(), action)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot override protected env var")
}

// TestValidateAction_Sidecar_Valid checks that a valid sidecar passes validation.
func TestValidateAction_Sidecar_Valid(t *testing.T) {
	setSidecarsEnabled(t, 29, nil)
	validator := &ActionValidator{}

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "test"},
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{Name: "main", Image: "nginx:latest"},
				Sidecars: []actionv1.Container{
					{Name: "watcher", Image: "busybox"},
				},
			},
		},
	}

	_, err := validator.ValidateCreate(context.Background(), action)
	require.NoError(t, err)
}

// TestValidateAction_Sidecar_ImageRequired checks that a sidecar without an image is rejected.
func TestValidateAction_Sidecar_ImageRequired(t *testing.T) {
	setSidecarsEnabled(t, 29, nil)
	validator := &ActionValidator{}

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "test"},
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{Name: "main", Image: "nginx:latest"},
				Sidecars: []actionv1.Container{
					{Name: "watcher", Image: ""},
				},
			},
		},
	}

	_, err := validator.ValidateCreate(context.Background(), action)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "image is required")
}

// TestValidateAction_Sidecar_DuplicateName checks the ban on duplicate names among sidecars.
func TestValidateAction_Sidecar_DuplicateName(t *testing.T) {
	setSidecarsEnabled(t, 29, nil)
	validator := &ActionValidator{}

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "test"},
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{Name: "main", Image: "nginx:latest"},
				Sidecars: []actionv1.Container{
					{Name: "watcher", Image: "busybox"},
					{Name: "watcher", Image: "busybox:2"},
				},
			},
		},
	}

	_, err := validator.ValidateCreate(context.Background(), action)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duplicate name")
}

// TestValidateAction_Sidecar_NameConflictWithContainer checks the ban on a sidecar name matching the main container.
func TestValidateAction_Sidecar_NameConflictWithContainer(t *testing.T) {
	setSidecarsEnabled(t, 29, nil)
	validator := &ActionValidator{}

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "test"},
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{Name: "main", Image: "nginx:latest"},
				Sidecars: []actionv1.Container{
					{Name: "main", Image: "busybox"},
				},
			},
		},
	}

	_, err := validator.ValidateCreate(context.Background(), action)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "conflicts with container name")
}

// TestValidateAction_Sidecar_NameConflictWithInitContainer checks the ban on a sidecar name matching an init container.
func TestValidateAction_Sidecar_NameConflictWithInitContainer(t *testing.T) {
	setSidecarsEnabled(t, 29, nil)
	validator := &ActionValidator{}

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "test"},
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{Name: "main", Image: "nginx:latest"},
				InitContainers: []actionv1.Container{
					{Name: "init", Image: "busybox"},
				},
				Sidecars: []actionv1.Container{
					{Name: "init", Image: "busybox"},
				},
			},
		},
	}

	_, err := validator.ValidateCreate(context.Background(), action)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "conflicts with init container name")
}

// setSidecarsEnabled switches the global configuration to check sidecar validation.
func setSidecarsEnabled(t *testing.T, minor int, gates map[string]bool) {
	t.Helper()

	old := conf.Config
	conf.Config = &conf.Configuration{
		Kubernetes:   conf.KubernetesConfiguration{VersionMinor: minor},
		FeatureGates: gates,
	}
	t.Cleanup(func() { conf.Config = old })
}

// TestValidateAction_Sidecar_Disabled checks that with sidecar support disabled
// the webhook rejects creating/updating an Action with sidecars.
func TestValidateAction_Sidecar_Disabled(t *testing.T) {
	validator := &ActionValidator{}

	tests := []struct {
		name    string
		minor   int
		gates   map[string]bool
		wantErr bool
	}{
		{name: "1.27 disabled", minor: 27, gates: nil, wantErr: true},
		{name: "1.28 without gate disabled", minor: 28, gates: nil, wantErr: true},
		{name: "1.28 with gate enabled", minor: 28, gates: map[string]bool{conf.FeatureGatesSidecarContainers: true}, wantErr: false},
		{name: "1.29 enabled", minor: 29, gates: nil, wantErr: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setSidecarsEnabled(t, tt.minor, tt.gates)

			action := &actionv1.Action{
				ObjectMeta: metav1.ObjectMeta{Name: "test"},
				Spec: actionv1.ActionSpec{
					Spec: &actionv1.SpecConfig{
						Container: &actionv1.Container{Name: "main", Image: "nginx:latest"},
						Sidecars:  []actionv1.Container{{Name: "watcher", Image: "busybox"}},
					},
				},
			}

			_, err := validator.ValidateCreate(context.Background(), action)
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "sidecars are disabled")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestValidateAction_LiteralSecretWarning checks that the Action webhook reports a credential kept
// as a literal in the warnings channel: the Action is still admitted (advisory lint), but the
// kubectl caller sees what to move to a Secret.
func TestValidateAction_LiteralSecretWarning(t *testing.T) {
	validator := &ActionValidator{}

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "test"},
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{
					Name:  "main",
					Image: "nginx:latest",
					Env:   []corev1.EnvVar{{Name: "DB_PASSWORD", Value: "s3cr3t"}},
				},
			},
		},
	}

	warnings, err := validator.ValidateCreate(context.Background(), action)
	require.NoError(t, err)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "DB_PASSWORD")
}

// TestValidateAction_LiteralSecretWarningIsLogged checks that the literal-secret lint is also
// written to the log: the admission warning reaches only the applier, and a GitOps pipeline drops
// it, so the log is the lasting trace.
func TestValidateAction_LiteralSecretWarningIsLogged(t *testing.T) {
	core, logs := observer.New(zapcore.WarnLevel)
	validator := &ActionValidator{logger: &log.LoggerWrapper{SugaredLogger: zap.New(core).Sugar()}}

	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "test"},
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{
					Name:  "main",
					Image: "nginx:latest",
					Env:   []corev1.EnvVar{{Name: "DB_PASSWORD", Value: "s3cr3t"}},
				},
			},
		},
	}

	warnings, err := validator.ValidateUpdate(context.Background(), action, action)
	require.NoError(t, err)
	require.NotEmpty(t, warnings)

	literalEntries := func() []observer.LoggedEntry {
		return logs.Filter(func(e observer.LoggedEntry) bool {
			return strings.Contains(strings.ToLower(e.Message), "literal credentials")
		}).All()
	}

	require.Len(t, literalEntries(), 1)
	assert.Equal(t, "test", literalEntries()[0].ContextMap()["action"])

	clean := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: "clean"},
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{Name: "main", Image: "nginx:latest"},
			},
		},
	}

	_, err = validator.ValidateCreate(context.Background(), clean)
	require.NoError(t, err)
	assert.Len(t, literalEntries(), 1, "a clean Action must not log")
}
