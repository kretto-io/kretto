package actionrules

import (
	"testing"

	"github.com/stretchr/testify/assert"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// TestDecideAdmission_Policy — the single place describing the job admission rule.
// The guard is mandatory: the HTTP admission (4xx), the worker (DLQ reason) and
// the manual CronJob run answer with this verdict, so an inversion or a removed check changes the behavior of all three
// layers silently (it compiles and does not fail in any other test).
func TestDecideAdmission_Policy(t *testing.T) {
	nonCron := func(enabled bool) actionv1.ActionSpec {
		return actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{Enabled: enabled},
			Spec:   &actionv1.SpecConfig{Container: &actionv1.Container{Name: "main", Image: "alpine"}},
		}
	}
	cron := func(policy string, manualRun bool) actionv1.ActionSpec {
		spec := nonCron(true)
		spec.Cron = &actionv1.CronConfig{Schedule: "*/5 * * * *", ConcurrencyPolicy: policy}
		spec.Params.ManualRun = manualRun

		return spec
	}

	tests := []struct {
		name         string
		found        bool
		spec         actionv1.ActionSpec
		activeRuns   int
		limiterKnown bool
		want         Verdict
	}{
		{"Action not found", false, actionv1.ActionSpec{}, 0, true, VerdictActionMissing},
		{"regular Action enabled", true, nonCron(true), 0, true, VerdictAllowed},
		{"regular Action disabled", true, nonCron(false), 0, true, VerdictActionDisabled},
		{"regular Action without params", true, actionv1.ActionSpec{Spec: &actionv1.SpecConfig{}}, 0, true, VerdictActionDisabled},

		{"cron: manual run allowed", true, cron(actionv1.ConcurrencyPolicyAllow, true), 0, true, VerdictAllowed},
		{"cron: manual run disabled", true, cron(actionv1.ConcurrencyPolicyAllow, false), 0, true, VerdictManualRunDisabled},
		{"cron: Forbid + active run", true, cron(actionv1.ConcurrencyPolicyForbid, true), 1, true, VerdictConcurrencyBlocked},
		{"cron: Forbid + no active runs", true, cron(actionv1.ConcurrencyPolicyForbid, true), 0, true, VerdictAllowed},
		{"cron: Forbid + limiter unknown", true, cron(actionv1.ConcurrencyPolicyForbid, true), 5, false, VerdictAllowed},
		{"cron: Replace is not blocked (the worker evicts)", true, cron(actionv1.ConcurrencyPolicyReplace, true), 1, true, VerdictAllowed},
		{"cron: Allow with an active run", true, cron(actionv1.ConcurrencyPolicyAllow, true), 3, true, VerdictAllowed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, DecideAdmission(tt.found, tt.spec, tt.activeRuns, tt.limiterKnown))
		})
	}
}

// TestIsCronAction: only a non-empty schedule counts as a schedule — otherwise the Action behaves
// as a regular one (enabled is checked, not manualRun).
func TestIsCronAction(t *testing.T) {
	assert.False(t, IsCronAction(actionv1.ActionSpec{}))
	assert.False(t, IsCronAction(actionv1.ActionSpec{Cron: &actionv1.CronConfig{Schedule: ""}}))
	assert.True(t, IsCronAction(actionv1.ActionSpec{Cron: &actionv1.CronConfig{Schedule: "*/5 * * * *"}}))
}
