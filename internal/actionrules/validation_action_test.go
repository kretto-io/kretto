package actionrules

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

func validActionForRules() *actionv1.Action {
	return &actionv1.Action{
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Limit: 10,
				TTL: actionv1.TTLConfig{
					MaxAge:   actionv1.Duration{Duration: 24 * time.Hour},
					MaxItems: 100,
				},
			},
			Cron: &actionv1.CronConfig{
				Schedule:          "*/5 * * * *",
				ConcurrencyPolicy: actionv1.ConcurrencyPolicyAllow,
			},
			Spec: &actionv1.SpecConfig{
				ActiveDeadlineSeconds:   300,
				BackoffLimit:            ptr.To(int32(0)),
				TTLSecondsAfterFinished: 300,
				Container: &actionv1.Container{
					Name:            "main",
					Image:           "alpine:3.20",
					ImagePullPolicy: corev1.PullIfNotPresent,
				},
			},
		},
	}
}

// TestValidateActionValid checks that the baseline Action used by these tests passes validation,
// so each rejected case below differs from it only by the mutated field.
func TestValidateActionValid(t *testing.T) {
	require.NoError(t, Validate(validActionForRules(), Options{SidecarsEnabled: true}))
}

// TestValidateActionFieldLimits checks that out-of-range numeric fields, an unknown
// concurrencyPolicy and a malformed extract field name are rejected at validation, so a
// manifest that would break at runtime is not accepted.
func TestValidateActionFieldLimits(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*actionv1.Action)
	}{
		{
			name: "activeDeadlineSeconds too small",
			mutate: func(a *actionv1.Action) {
				a.Spec.Spec.ActiveDeadlineSeconds = 299
			},
		},
		{
			name: "negative backoffLimit",
			mutate: func(a *actionv1.Action) {
				a.Spec.Spec.BackoffLimit = ptr.To(int32(-1))
			},
		},
		{
			name: "ttlSecondsAfterFinished too small",
			mutate: func(a *actionv1.Action) {
				a.Spec.Spec.TTLSecondsAfterFinished = 299
			},
		},
		{
			name: "negative limit",
			mutate: func(a *actionv1.Action) {
				a.Spec.Params.Limit = -1
			},
		},
		{
			name: "ttl max age too large",
			mutate: func(a *actionv1.Action) {
				a.Spec.Params.TTL.MaxAge = actionv1.Duration{Duration: 31 * 24 * time.Hour}
			},
		},
		{
			name: "ttl max items too large",
			mutate: func(a *actionv1.Action) {
				a.Spec.Params.TTL.MaxItems = 1001
			},
		},
		{
			name: "invalid concurrency policy",
			mutate: func(a *actionv1.Action) {
				a.Spec.Cron.ConcurrencyPolicy = "Bogus"
			},
		},
		{
			name: "invalid extract field name",
			mutate: func(a *actionv1.Action) {
				a.Spec.Params.ExtractFields = []actionv1.ExtractConfig{
					{Name: "lowercase", FieldPaths: []string{"$.x"}, Targets: []string{"env"}},
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			action := validActionForRules()
			tt.mutate(action)

			require.Error(t, Validate(action, Options{SidecarsEnabled: true}))
		})
	}
}

// TestValidateActionSidecarsGate checks that sidecars are rejected with the configured reason
// when the feature gate is off and accepted when it is on.
func TestValidateActionSidecarsGate(t *testing.T) {
	action := validActionForRules()
	action.Spec.Spec.Sidecars = []actionv1.Container{
		{Name: "sidecar", Image: "busybox:1.36"},
	}

	err := Validate(action, Options{
		SidecarsEnabled:        false,
		SidecarsDisabledReason: "disabled for test",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disabled for test")

	require.NoError(t, Validate(action, Options{SidecarsEnabled: true}))
}

// TestValidateNilAction checks that a nil Action is rejected instead of panicking on a
// dereference in the admission path.
func TestValidateNilAction(t *testing.T) {
	require.Error(t, Validate(nil, Options{SidecarsEnabled: true}))
}
