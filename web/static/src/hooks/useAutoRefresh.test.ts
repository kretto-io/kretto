/// <reference types="vitest" />

import { describe, it, expect, vi, afterEach } from 'vitest';
import { renderHook, act } from '@testing-library/react';
import { useAutoRefresh } from './useAutoRefresh';

// useAutoRefresh drives the page auto-refresh timer: interval 0 or negative disables it,
// callbacks always see the latest load function, and a manual refresh restarts the timer.
describe('useAutoRefresh', () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it('does not call load when interval is 0', () => {
    vi.useFakeTimers();
    const load = vi.fn();

    renderHook(() => useAutoRefresh(load, 0));

    vi.advanceTimersByTime(60_000);
    expect(load).not.toHaveBeenCalled();
  });

  it('does not call load when interval is negative', () => {
    vi.useFakeTimers();
    const load = vi.fn();

    renderHook(() => useAutoRefresh(load, -5));

    vi.advanceTimersByTime(60_000);
    expect(load).not.toHaveBeenCalled();
  });

  it('calls load on each interval', () => {
    vi.useFakeTimers();
    const load = vi.fn();

    renderHook(() => useAutoRefresh(load, 5));

    expect(load).not.toHaveBeenCalled();

    vi.advanceTimersByTime(5_000);
    expect(load).toHaveBeenCalledTimes(1);

    vi.advanceTimersByTime(5_000);
    expect(load).toHaveBeenCalledTimes(2);
  });

  it('always calls the latest load function', () => {
    vi.useFakeTimers();
    const firstLoad = vi.fn();
    const secondLoad = vi.fn();

    const { rerender } = renderHook(({ fn }: { fn: () => void }) => useAutoRefresh(fn, 5), {
      initialProps: { fn: firstLoad },
    });

    rerender({ fn: secondLoad });

    vi.advanceTimersByTime(5_000);
    expect(firstLoad).not.toHaveBeenCalled();
    expect(secondLoad).toHaveBeenCalledTimes(1);
  });

  it('clears the interval when interval changes to 0', () => {
    vi.useFakeTimers();
    const load = vi.fn();

    const { rerender } = renderHook(({ interval }: { interval: number }) => useAutoRefresh(load, interval), {
      initialProps: { interval: 5 },
    });

    vi.advanceTimersByTime(5_000);
    expect(load).toHaveBeenCalledTimes(1);

    rerender({ interval: 0 });
    vi.advanceTimersByTime(60_000);
    expect(load).toHaveBeenCalledTimes(1);
  });

  it('refresh performs load and resets the auto-refresh timer', () => {
    vi.useFakeTimers();
    const load = vi.fn();

    const { result } = renderHook(() => useAutoRefresh(load, 5));

    // The timer has not fired yet
    expect(load).not.toHaveBeenCalled();

    // A manual refresh at second 4
    vi.advanceTimersByTime(4_000);
    act(() => {
      result.current();
    });
    expect(load).toHaveBeenCalledTimes(1);

    // If the timer had not been reset, the next auto-attempt would be at second 5
    vi.advanceTimersByTime(4_000);
    expect(load).toHaveBeenCalledTimes(1);

    // After a full interval from the manual refresh, an auto-attempt fires
    vi.advanceTimersByTime(1_000);
    expect(load).toHaveBeenCalledTimes(2);
  });
});