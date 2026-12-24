/// <reference types="vitest" />

import { describe, it, expect, beforeEach } from 'vitest';
import { renderHook, act } from '@testing-library/react';
import { usePageSize } from './usePageSize';

const STORAGE_PREFIX = 'page-size:';

// usePageSize persists the per-page table size in sessionStorage: default 20, isolation between
// pages and a fallback to the default for an invalid stored value.
describe('usePageSize', () => {
  beforeEach(() => {
    sessionStorage.clear();
  });

  it('defaults to 20 when nothing is stored for the page', () => {
    const { result } = renderHook(() => usePageSize('jobs'));
    expect(result.current[0]).toBe(20);
  });

  it('reads the stored page size for the page on init', () => {
    sessionStorage.setItem(`${STORAGE_PREFIX}jobs`, '50');
    const { result } = renderHook(() => usePageSize('jobs'));
    expect(result.current[0]).toBe(50);
  });

  it('persists page size changes to sessionStorage for the page', () => {
    const { result } = renderHook(() => usePageSize('jobs'));

    act(() => {
      result.current[1](100);
    });

    expect(result.current[0]).toBe(100);
    expect(sessionStorage.getItem(`${STORAGE_PREFIX}jobs`)).toBe('100');
  });

  it('keeps page sizes isolated between pages', () => {
    sessionStorage.setItem(`${STORAGE_PREFIX}jobs`, '50');
    const { result } = renderHook(() => usePageSize('actions'));

    expect(result.current[0]).toBe(20);
    expect(sessionStorage.getItem(`${STORAGE_PREFIX}jobs`)).toBe('50');
  });

  it('falls back to 20 for invalid stored values', () => {
    sessionStorage.setItem(`${STORAGE_PREFIX}jobs`, 'not-a-number');
    const { result } = renderHook(() => usePageSize('jobs'));
    expect(result.current[0]).toBe(20);
  });
});
