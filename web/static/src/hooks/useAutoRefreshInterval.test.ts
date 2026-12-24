/// <reference types="vitest" />

import { describe, it, expect, beforeEach } from 'vitest';
import { renderHook, act } from '@testing-library/react';
import { useAutoRefreshInterval } from './useAutoRefreshInterval';

const STORAGE_PREFIX = 'auto-refresh-interval:';

// useAutoRefreshInterval persists the per-page refresh interval in sessionStorage: default 0,
// isolation between pages and a fallback to the default for an invalid stored value.
describe('useAutoRefreshInterval', () => {
  beforeEach(() => {
    sessionStorage.clear();
  });

  it('defaults to 0 when nothing is stored for the page', () => {
    const { result } = renderHook(() => useAutoRefreshInterval('jobs'));
    expect(result.current[0]).toBe(0);
  });

  it('reads the stored interval for the page on init', () => {
    sessionStorage.setItem(`${STORAGE_PREFIX}jobs`, '30');
    const { result } = renderHook(() => useAutoRefreshInterval('jobs'));
    expect(result.current[0]).toBe(30);
  });

  it('persists interval changes to sessionStorage for the page', () => {
    const { result } = renderHook(() => useAutoRefreshInterval('jobs'));

    act(() => {
      result.current[1](60);
    });

    expect(result.current[0]).toBe(60);
    expect(sessionStorage.getItem(`${STORAGE_PREFIX}jobs`)).toBe('60');
  });

  it('keeps intervals isolated between pages', () => {
    sessionStorage.setItem(`${STORAGE_PREFIX}jobs`, '30');
    const { result } = renderHook(() => useAutoRefreshInterval('actions'));

    expect(result.current[0]).toBe(0);
    expect(sessionStorage.getItem(`${STORAGE_PREFIX}jobs`)).toBe('30');
  });

  it('falls back to 0 for invalid stored values', () => {
    sessionStorage.setItem(`${STORAGE_PREFIX}jobs`, 'not-a-number');
    const { result } = renderHook(() => useAutoRefreshInterval('jobs'));
    expect(result.current[0]).toBe(0);
  });
});