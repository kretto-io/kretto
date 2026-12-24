/**
 * Status semantics: five roles, "dot + word".
 *
 * The role is the only thing that determines a status colour. Statuses are never painted with
 * the accent (anti-rule 2), and chips/badges are not used for them: colour + word, nothing else.
 */
import type { GlobalToken } from 'antd';

export type StateRole = 'ok' | 'run' | 'warn' | 'err' | 'idle';

/**
 * Service states → role. Values come from the CRDs and Job/ActionExecution/CronJob statuses.
 *
 * Phase roles (`Running`, `Retrying`, `Pending`, `RunningInit`, `Completing`, `PendingError`) are
 * needed by the Job domain and cron: `ActionExecution` has no phases — only an outcome
 * (`InProgress` — no result yet).
 * The terminal `Deleted`/`DeletedTTL` and "no result will come" (`Unknown`) are not errors, hence `idle`;
 * anything unknown is `idle` too (the default role).
 */
const STATE_ROLES: Record<string, StateRole> = {
  Succeeded: 'ok',
  Active: 'ok',
  // An enabled Action is a working state, not a task "success", but its role is the same.
  Enabled: 'ok',
  // InProgress is an ActionExecution outcome: no result yet, the execution is running.
  InProgress: 'run',
  Running: 'run',
  Retrying: 'run',
  // Job lifecycle phases (init containers and container shutdown) are "running" too.
  RunningInit: 'run',
  Completing: 'run',
  Pending: 'warn',
  Suspended: 'warn',
  // Pod not created / not starting (ImagePullBackOff, missing ServiceAccount) — the Job may still proceed.
  PendingError: 'warn',
  Failed: 'err',
  FailedInit: 'err',
  FailedCreate: 'err',
  FailedDeadline: 'err',
  // Infra failure: the Job was not created / the pod did not start. There is no result because of
  // the infrastructure, so for an operator it is an error, not a neutral "deleted".
  FailedInfra: 'err',
  Deleted: 'idle',
  DeletedTTL: 'idle',
  // "No result will come": the Job disappeared before a terminal event. Neither error nor success — neutral.
  Unknown: 'idle',
  Disabled: 'idle',
  // Health manager (`/statuses`): component words arrive lowercase. The roles are the same as the
  // rail indicators — one map for both places (`utils/serviceStatus` takes the role from here, not a copy).
  healthy: 'ok',
  unhealthy: 'err',
  paused: 'warn',
  starting: 'run',
  unknown: 'idle',
};

/** State role; unknown states fall back to `idle`. */
export function stateRole(state: string): StateRole {
  return STATE_ROLES[state] ?? 'idle';
}

/**
 * Role colours: `dot` — the dot, `text` — the label. The label colour equals the dot colour,
 * except `idle` — there the label is neutral secondary and the dot is even quieter (tertiary).
 * "Running" takes `colorInfo`: the accent belongs to the brand, so statuses are not painted with it.
 */
export function getRoleColors(token: GlobalToken): Record<StateRole, { dot: string; text: string }> {
  return {
    ok: { dot: token.colorSuccess, text: token.colorSuccess },
    run: { dot: token.colorInfo, text: token.colorInfo },
    warn: { dot: token.colorWarning, text: token.colorWarning },
    err: { dot: token.colorError, text: token.colorError },
    idle: { dot: token.colorTextTertiary, text: token.colorTextSecondary },
  };
}
