package defaults

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/utils/ptr"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/actionrules"
)

// newFilledAction creates an Action with all defaults filled in, so a test checks
// only the logic under examination (manualRun normalization, container defaults).
func newFilledAction(cron *actionv1.CronConfig, manualRun bool) *actionv1.Action {
	if cron != nil && cron.ConcurrencyPolicy == "" {
		cron.ConcurrencyPolicy = actionrules.CronConcurrencyPolicy
	}

	return &actionv1.Action{
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Enabled:   true,
				Limit:     1,
				ManualRun: manualRun,
				TTL: actionv1.TTLConfig{
					MaxAge:   actionv1.Duration{Duration: time.Hour},
					MaxItems: 10,
				},
			},
			Cron: cron,
			Spec: &actionv1.SpecConfig{
				ActiveDeadlineSeconds:   300,
				BackoffLimit:            ptr.To(int32(3)),
				TTLSecondsAfterFinished: 3600,
				Container: &actionv1.Container{
					UID:             "uid-1",
					Name:            "main",
					Image:           "example/image:latest",
					ImagePullPolicy: actionrules.ImagePullPolicy,
				},
			},
		},
	}
}

// TestApplyActionDefaults_ManualRunClearedWithoutCron checks that manualRun
// is cleared if the Action has no Cron configuration.
func TestApplyActionDefaults_ManualRunClearedWithoutCron(t *testing.T) {
	a := newFilledAction(nil, true)

	changed := ApplyActionDefaults(a, nil)

	assert.True(t, changed)
	assert.False(t, a.Spec.Params.ManualRun)
}

// TestApplyActionDefaults_ManualRunClearedEmptySchedule checks that manualRun
// is cleared if the Action has no schedule (Schedule is empty).
func TestApplyActionDefaults_ManualRunClearedEmptySchedule(t *testing.T) {
	a := newFilledAction(&actionv1.CronConfig{Schedule: ""}, true)

	changed := ApplyActionDefaults(a, nil)

	assert.True(t, changed)
	assert.False(t, a.Spec.Params.ManualRun)
}

// TestApplyActionDefaults_ManualRunKeptWithSchedule checks that manualRun
// is kept if the schedule is filled.
func TestApplyActionDefaults_ManualRunKeptWithSchedule(t *testing.T) {
	a := newFilledAction(&actionv1.CronConfig{Schedule: "*/5 * * * *"}, true)

	changed := ApplyActionDefaults(a, nil)

	assert.False(t, changed)
	assert.True(t, a.Spec.Params.ManualRun)
}

// TestApplyActionDefaults_SidecarNamesAndUIDs checks that sidecars without a name and UID
// get a generated UID and the name "sidecar-<index>".
func TestApplyActionDefaults_SidecarNamesAndUIDs(t *testing.T) {
	a := newFilledAction(nil, false)
	a.Spec.Spec.Sidecars = []actionv1.Container{
		{Image: "example/watcher:latest"},
		{Image: "example/proxy:latest"},
	}

	ApplyActionDefaults(a, nil)

	require.Len(t, a.Spec.Spec.Sidecars, 2)
	assert.Equal(t, "sidecar-0", a.Spec.Spec.Sidecars[0].Name)
	assert.Equal(t, "sidecar-1", a.Spec.Spec.Sidecars[1].Name)
	assert.NotEmpty(t, a.Spec.Spec.Sidecars[0].UID)
	assert.NotEmpty(t, a.Spec.Spec.Sidecars[1].UID)
}

// TestApplyActionDefaults_KeepsCanonicalMaxAge — an already set maxAge is not overwritten:
// the default is filled only into an empty field, and the canonical form ("168h", not
// "168h0m0s") is preserved, so the mutating webhook does not create drift in Argo CD.
func TestApplyActionDefaults_KeepsCanonicalMaxAge(t *testing.T) {
	action := &actionv1.Action{
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				TTL: actionv1.TTLConfig{MaxAge: actionv1.Duration{Duration: 7 * 24 * time.Hour}},
			},
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{Image: "example/image:v1"},
			},
		},
	}

	ApplyActionDefaults(action, nil)

	assert.Equal(t, "168h", action.Spec.Params.TTL.MaxAge.String())
	assert.Equal(t, 7*24*time.Hour, action.Spec.Params.TTL.MaxAge.Duration)
}
