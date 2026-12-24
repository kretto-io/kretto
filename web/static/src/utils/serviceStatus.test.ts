/// <reference types="vitest" />

import { describe, expect, it } from 'vitest';
import {
  componentReadout,
  normalizeComponentStatus,
  railStatusFromStatuses,
  redisReadout,
} from './serviceStatus';

// normalizeComponentStatus reads both server shapes (a flat string and a {status} object) and
// returns undefined for a missing component, so the UI does not invent a status.
describe('normalizeComponentStatus', () => {
  it('reads the flat backend map (a string)', () => {
    expect(normalizeComponentStatus('healthy')).toBe('healthy');
  });

  it('reads the object shape {status}', () => {
    expect(normalizeComponentStatus({ status: 'Unhealthy' })).toBe('Unhealthy');
  });

  it('a missing value is undefined', () => {
    expect(normalizeComponentStatus(undefined)).toBeUndefined();
  });
});

// componentReadout maps a health-manager word to a role and a lowercase label: paused is warn
// (a normal pause, not an error), and a missing component is undefined so the indicator shows
// "no data" instead of a false alarm.
describe('componentReadout', () => {
  const data = { components: { dispatcher: 'healthy', hub: { status: 'paused' } }, overall: 'healthy' };

  it('a healthy component is role ok with a lowercase word', () => {
    expect(componentReadout(data, 'dispatcher')).toEqual({ role: 'ok', word: 'healthy' });
  });

  it('paused is warn (a normal pause, not an error)', () => {
    expect(componentReadout(data, 'hub')).toEqual({ role: 'warn', word: 'paused' });
  });

  it('unhealthy — err', () => {
    expect(
      componentReadout({ components: { k8s_controller: 'unhealthy' }, overall: 'unhealthy' }, 'k8s_controller'),
    ).toEqual({
      role: 'err',
      word: 'unhealthy',
    });
  });

  it('no component is undefined (the indicator shows "no data" instead of a false alarm)', () => {
    expect(componentReadout(data, 'worker_manager')).toBeUndefined();
  });
});

// redisReadout maps the redis section state: serving is ok, unreachable and misconfigured are
// err, not_serving is warn (answers but does not serve yet), and an unknown state stays neutral
// with the word as is.
describe('redisReadout', () => {
  const state = (state: string, reason?: string) => ({
    state,
    checked_at: '2026-10-12T11:00:00Z',
    reason,
  });

  it('serving — ok', () => {
    expect(redisReadout(state('serving'))).toEqual({ role: 'ok', word: 'ok', tooltip: undefined });
  });

  it('unreachable — err «unavailable»', () => {
    expect(redisReadout(state('unreachable', 'connection refused'))).toEqual({
      role: 'err',
      word: 'unavailable',
      tooltip: 'connection refused',
    });
  });

  it('not_serving is warn (answers but does not serve: loading/switchover)', () => {
    expect(redisReadout(state('not_serving'))).toEqual({ role: 'warn', word: 'not serving', tooltip: undefined });
  });

  it('misconfigured is err "misconfigured"', () => {
    expect(redisReadout(state('misconfigured'))).toEqual({
      role: 'err',
      word: 'misconfigured',
      tooltip: undefined,
    });
  });

  it('an unknown state is a neutral role with the word as is', () => {
    expect(redisReadout(state('weird'))).toEqual({ role: 'idle', word: 'weird', tooltip: undefined });
  });

  it('no section is undefined', () => {
    expect(redisReadout(undefined)).toBeUndefined();
  });
});

// railStatusFromStatuses extracts the k8s and redis indicators from /statuses: k8s comes from
// the k8s_controller health component (not the k8s_client log component), and an empty response
// leaves both undefined.
describe('railStatusFromStatuses', () => {
  it('collects both indicators from the real response shape', () => {
    const data = {
      components: { dispatcher: 'healthy', k8s_controller: 'healthy' },
      overall: 'healthy',
      redis: { state: 'serving', checked_at: '2026-10-12T11:00:00Z' },
    };

    expect(railStatusFromStatuses(data)).toEqual({
      redis: { role: 'ok', word: 'ok', tooltip: undefined },
      k8s: { role: 'ok', word: 'healthy' },
    });
  });

  // The indicator used to be bound to `k8s_client` — a logger name; no health component
  // with that name exists, so the footer always showed "no data" (n/a).
  it('k8s comes from the k8s_controller health component, not from the k8s_client log component', () => {
    const data = {
      components: { k8s_controller: 'healthy', k8s_client: 'unhealthy' },
      overall: 'healthy',
    };

    expect(railStatusFromStatuses(data).k8s).toEqual({ role: 'ok', word: 'healthy' });
  });

  it('an empty response does not break the indicators (both sections undefined)', () => {
    expect(railStatusFromStatuses(null)).toEqual({ redis: undefined, k8s: undefined });
  });
});
