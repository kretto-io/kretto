/**
 * Normalising `/statuses` for the service indicators (rail footer, Statuses tab in Debug)
 * and mapping to the status roles ("dot + word", the word is mandatory).
 *
 * Why a separate module: the backend returns `components` as a flat map (`{"dispatcher": "healthy"}`),
 * while the Redis state arrives as a separate `redis` section (Redis is NOT a health component: it is
 * not part of `/readyz`). Both forms are reduced to one shape here
 * so the UI components do not parse the response shape each in their own way.
 */
import type { ComponentStatus, RedisStatusInfo, StatusResponse } from '../types';
import { stateRole, type StateRole } from '../theme/status';

export interface ServiceReadout {
  /** The status role — the only thing that determines the colour. */
  role: StateRole;
  /** The status word: always next to the dot (accessibility, not taste). */
  word: string;
  /** Tooltip explanation (unavailability reason etc.). */
  tooltip?: string;
}

/** `components[name]` → status word: a string (`"healthy"`) or an object (`{status: "healthy"}`). */
export function normalizeComponentStatus(
  comp: ComponentStatus | string | undefined,
): string | undefined {
  if (comp === undefined || comp === null) return undefined;
  if (typeof comp === 'string') return comp;

  return comp.status;
}

/**
 * A health-manager component readout by name; `undefined` when the component or its status is absent.
 * The role comes from the shared `theme/status.ts` map (`stateRole`): health-manager words (`healthy`,
 * `unhealthy`, `paused`, `starting`) are described there alongside Job/AE statuses — one map for the whole UI.
 */
export function componentReadout(
  data: StatusResponse | null | undefined,
  name: string,
): ServiceReadout | undefined {
  const raw = normalizeComponentStatus(data?.components?.[name]);
  if (!raw) return undefined;

  const word = raw.toLowerCase();

  return { role: stateRole(word), word };
}

/**
 * Roles and words per Redis state. `not_serving` —
 * "answers but does not serve" (loading/master switchover): temporary, so `warn`
 * rather than `err` — an operator must tell it apart from total unavailability.
 */
const REDIS_WORDS: Record<string, { role: StateRole; word: string }> = {
  serving: { role: 'ok', word: 'ok' },
  unreachable: { role: 'err', word: 'unavailable' },
  not_serving: { role: 'warn', word: 'not serving' },
  misconfigured: { role: 'err', word: 'misconfigured' },
};

/**
 * A Redis state readout from the `redis` section. `undefined` — no section (older backend or a
 * failed request): the indicator shows a neutral `n/a` instead of a false alarm.
 */
export function redisReadout(info: RedisStatusInfo | undefined): ServiceReadout | undefined {
  if (!info?.state) return undefined;

  const known = REDIS_WORDS[info.state];
  if (!known) {
    // An unknown state (the backend added a new one) — shown as is, neutral role.
    return { role: 'idle', word: info.state, tooltip: info.reason };
  }

  return { ...known, tooltip: info.reason };
}

/**
 * Rail footer indicators: `redis` from its own section, `k8s` from the `k8s_controller` health
 * component (if the server reports it; otherwise a neutral "no data").
 *
 * Why not `k8s_client`: that is the **logger** name (`kubernetes/kubernetes.go`); such a component
 * does not exist in the health manager (`system/health/health_manager.go` registers `dispatcher`,
 * `k8s_controller`, `hub`, `worker_*`). An indicator bound to it was dead by design — always `n/a`.
 */
export const K8S_COMPONENT = 'k8s_controller';

/**
 * The indicator word when there is no status (older backend, failed request): neutral — no data,
 * no alarm (role `idle`, no false error shown).
 */
export const NO_DATA_WORD = 'n/a';

/** Explanation for "no data" in the tooltip: `n/a` is not a status but the absence of a server reply. */
export const NO_DATA_TOOLTIP = 'status not reported by the server';

export function railStatusFromStatuses(data: StatusResponse | null | undefined): {
  redis?: ServiceReadout;
  k8s?: ServiceReadout;
} {
  return {
    redis: redisReadout(data?.redis),
    k8s: componentReadout(data, K8S_COMPONENT),
  };
}
