/// <reference types="vitest" />

import { describe, it, expect } from 'vitest';
import { stateRole } from './status';

// status roles maps job states, execution outcomes, action enablement and health words to the
// five design roles; deleted and unknown states fall back to idle instead of looking like
// errors.
describe('status roles', () => {
  it('maps job states to the five design roles', () => {
    expect(stateRole('Succeeded')).toBe('ok');
    expect(stateRole('Active')).toBe('ok');
    expect(stateRole('Running')).toBe('run');
    expect(stateRole('Retrying')).toBe('run');
    expect(stateRole('Pending')).toBe('warn');
    expect(stateRole('Suspended')).toBe('warn');
    expect(stateRole('Failed')).toBe('err');
    expect(stateRole('FailedInit')).toBe('err');
    expect(stateRole('FailedCreate')).toBe('err');
    expect(stateRole('FailedDeadline')).toBe('err');
    // Infra failure (the Job was not created / the pod did not start) — an error, not a neutral "deleted".
    expect(stateRole('FailedInfra')).toBe('err');
  });

  it('colours the ActionExecution outcome (InProgress = running)', () => {
    // InProgress is an AE outcome with "no result yet": it is "running", not an error.
    expect(stateRole('InProgress')).toBe('run');
  });

  it('colours the Job lifecycle phases used by the job pages', () => {
    // The phases belong to the Job domain (AE has none): "running" like Running, "pending with a problem" like Pending.
    expect(stateRole('RunningInit')).toBe('run');
    expect(stateRole('Completing')).toBe('run');
    expect(stateRole('PendingError')).toBe('warn');
  });

  it('maps enabled/disabled actions to ok/idle', () => {
    // Enabled is not a task "success", but the role is the same: it works. Disabled is neutral, not an error.
    expect(stateRole('Enabled')).toBe('ok');
    expect(stateRole('Disabled')).toBe('idle');
  });

  it('maps health-manager words to roles (the Debug Statuses tab and the rail take the role from here)', () => {
    // Health-manager words arrive lowercase; one map for the whole UI — there is no copy in
    // `utils/serviceStatus.ts` any more (`componentReadout` calls `stateRole`).
    expect(stateRole('healthy')).toBe('ok');
    expect(stateRole('unhealthy')).toBe('err');
    expect(stateRole('paused')).toBe('warn');
    expect(stateRole('starting')).toBe('run');
    expect(stateRole('unknown')).toBe('idle');
  });

  it('treats deleted and unknown states as idle, not as errors', () => {
    // Terminated by TTL is a normal ending: colouring it as a failure would cry wolf.
    expect(stateRole('Deleted')).toBe('idle');
    expect(stateRole('DeletedTTL')).toBe('idle');
    expect(stateRole('Unknown')).toBe('idle');
    expect(stateRole('')).toBe('idle');
  });
});
