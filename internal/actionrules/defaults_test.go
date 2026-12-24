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

// TestDefaultsValidate checks the bounds accepted by Defaults.Validate: Static() passes, while a
// negative or over-limit TTL max age/max items is rejected instead of producing an unbounded
// history retention.
func TestDefaultsValidate(t *testing.T) {
	tests := []struct {
		name     string
		defaults Defaults
		wantErr  bool
	}{
		{
			name:     "static defaults",
			defaults: Static(),
		},
		{
			name: "negative max age",
			defaults: Defaults{
				TTLMaxAge:   -time.Second,
				TTLMaxItems: 100,
			},
			wantErr: true,
		},
		{
			name: "max age over limit",
			defaults: Defaults{
				TTLMaxAge:   MaxTTLMaxAge + time.Second,
				TTLMaxItems: 100,
			},
			wantErr: true,
		},
		{
			name: "negative max items",
			defaults: Defaults{
				TTLMaxAge:   TTLMaxAge,
				TTLMaxItems: -1,
			},
			wantErr: true,
		},
		{
			name: "max items over limit",
			defaults: Defaults{
				TTLMaxAge:   TTLMaxAge,
				TTLMaxItems: MaxTTLMaxItems + 1,
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.defaults.Validate()
			if tt.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
		})
	}
}

// TestDefaultsApply checks that Static() fills an empty Action with every default: params with
// limit 10 ("not set" is not "limiter disabled"), TTL, deadline, backoffLimit (pointer: nil
// means "not set") and ttlSecondsAfterFinished.
func TestDefaultsApply(t *testing.T) {
	action := &actionv1.Action{}

	Static().Apply(action)

	require.NotNil(t, action.Spec.Params)
	// params were absent → the defaulter creates them with limit = ParamsLimit (10): "not set"
	// is not "limiter disabled"; an explicit 0 inside params is not overwritten.
	assert.Equal(t, ParamsLimit, action.Spec.Params.Limit)
	assert.Equal(t, TTLMaxAge, action.Spec.Params.TTL.MaxAge.Duration)
	assert.Equal(t, TTLMaxItems, action.Spec.Params.TTL.MaxItems)

	require.NotNil(t, action.Spec.Spec)
	assert.Equal(t, ActiveDeadlineSeconds, action.Spec.Spec.ActiveDeadlineSeconds)
	// nil = "field not set" → default 6; the pointer distinguishes an explicit 0 ("no retries")
	// from absence, see TestDefaultsApplyKeepsExplicitZeroBackoffLimit.
	require.NotNil(t, action.Spec.Spec.BackoffLimit)
	assert.Equal(t, BackoffLimit, *action.Spec.Spec.BackoffLimit)
	assert.Equal(t, TTLSecondsAfterFinished, action.Spec.Spec.TTLSecondsAfterFinished)
}

// TestDefaultsApplyKeepsExplicitZeroBackoffLimit — an explicit backoffLimit: 0
// ("no retries") is not overwritten by default 6. The pointer distinguishes "field not
// set" (nil → 6 from the CRD schema and the defaulter) from a deliberate zero, so
// the value reaches the Job as is — both from YAML/merge-patch and from the typed client.
func TestDefaultsApplyKeepsExplicitZeroBackoffLimit(t *testing.T) {
	action := &actionv1.Action{
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				BackoffLimit: ptr.To(int32(0)),
			},
		},
	}

	Static().Apply(action)

	require.NotNil(t, action.Spec.Spec)
	require.NotNil(t, action.Spec.Spec.BackoffLimit)
	assert.Equal(t, int32(0), *action.Spec.Spec.BackoffLimit, "an explicit zero (no retries) is not overwritten by default 6")
}

// TestDefaultsApplyKeepsExplicitZeroLimit — an explicit `limit: 0` ("limiter disabled") is not
// overwritten by default 10. The default is set by the CRD schema and applied only to a missing
// field; the defaulter in the code does not touch this field.
func TestDefaultsApplyKeepsExplicitZeroLimit(t *testing.T) {
	action := &actionv1.Action{
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{Limit: 0},
		},
	}

	Static().Apply(action)

	require.NotNil(t, action.Spec.Params)
	assert.Equal(t, int32(0), action.Spec.Params.Limit, "an explicit zero (no limiter) is not overwritten by the default")
}

// TestParamsLimitOrDefault — the effective limit: params not set → schema default (10),
// an explicit 0 inside params → "limiter disabled", a positive value — as is.
func TestParamsLimitOrDefault(t *testing.T) {
	assert.Equal(t, ParamsLimit, ParamsLimitOrDefault(nil), "without params — the schema default")
	assert.Equal(t, int32(0), ParamsLimitOrDefault(&actionv1.ParamsConfig{Limit: 0}), "explicit 0 — no limiter")
	assert.Equal(t, int32(5), ParamsLimitOrDefault(&actionv1.ParamsConfig{Limit: 5}))
}

// TestDefaultsApplyPreservesExplicitValues checks that the defaulter leaves already set fields
// untouched: params, TTL, concurrencyPolicy, spec limits and the container imagePullPolicy.
func TestDefaultsApplyPreservesExplicitValues(t *testing.T) {
	action := &actionv1.Action{
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Limit: 5,
				TTL: actionv1.TTLConfig{
					MaxAge:   actionv1.Duration{Duration: time.Hour},
					MaxItems: 10,
				},
			},
			Cron: &actionv1.CronConfig{
				ConcurrencyPolicy: actionv1.ConcurrencyPolicyForbid,
			},
			Spec: &actionv1.SpecConfig{
				ActiveDeadlineSeconds:   600,
				BackoffLimit:            ptr.To(int32(3)),
				TTLSecondsAfterFinished: 120,
				Container: &actionv1.Container{
					ImagePullPolicy: corev1.PullAlways,
				},
			},
		},
	}

	Static().Apply(action)

	assert.Equal(t, int32(5), action.Spec.Params.Limit)
	assert.Equal(t, time.Hour, action.Spec.Params.TTL.MaxAge.Duration)
	assert.Equal(t, int32(10), action.Spec.Params.TTL.MaxItems)
	assert.Equal(t, actionv1.ConcurrencyPolicyForbid, action.Spec.Cron.ConcurrencyPolicy)
	assert.Equal(t, int64(600), action.Spec.Spec.ActiveDeadlineSeconds)
	require.NotNil(t, action.Spec.Spec.BackoffLimit)
	assert.Equal(t, int32(3), *action.Spec.Spec.BackoffLimit)
	assert.Equal(t, int32(120), action.Spec.Spec.TTLSecondsAfterFinished)
	assert.Equal(t, corev1.PullAlways, action.Spec.Spec.Container.ImagePullPolicy)
}
