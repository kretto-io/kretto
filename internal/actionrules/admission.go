package actionrules

import (
	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// Verdict explains why the Action config forbids running the job
type Verdict string

const (
	// VerdictAllowed means the config does not block the run
	VerdictAllowed Verdict = "allowed"
	// VerdictActionMissing means the Action was not found
	VerdictActionMissing Verdict = "unknown_action"
	// VerdictActionDisabled means the Action exists but params.enabled=false
	VerdictActionDisabled Verdict = "action_disabled"
	// VerdictManualRunDisabled means params.manualRun is off for a cron Action
	VerdictManualRunDisabled Verdict = "manual_run_disabled"
	// VerdictConcurrencyBlocked means a manual run is refused by concurrencyPolicy=Forbid while a run is active
	VerdictConcurrencyBlocked Verdict = "cronjob_concurrency_blocked"
)

// DecideAdmission is the single rule that admits a job for execution
func DecideAdmission(found bool, spec actionv1.ActionSpec, activeRuns int, limiterKnown bool) Verdict {
	if !found {
		return VerdictActionMissing
	}

	if !IsCronAction(spec) {
		if spec.Params == nil || !spec.Params.Enabled {
			return VerdictActionDisabled
		}

		return VerdictAllowed
	}

	if spec.Params == nil || !spec.Params.ManualRun {
		return VerdictManualRunDisabled
	}

	if limiterKnown && activeRuns > 0 && spec.Cron.ConcurrencyPolicy == actionv1.ConcurrencyPolicyForbid {
		return VerdictConcurrencyBlocked
	}

	return VerdictAllowed
}

// IsCronAction reports whether the Action runs on a schedule
func IsCronAction(spec actionv1.ActionSpec) bool {
	return spec.Cron != nil && spec.Cron.Schedule != ""
}
