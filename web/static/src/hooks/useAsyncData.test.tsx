import { describe, expect, it, vi } from 'vitest';
import { act, renderHook, waitFor } from '@testing-library/react';
import { useAsyncData } from './useAsyncData';

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (reason?: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });

  return { promise, resolve, reject };
}

interface Call {
  key: string;
  signal: AbortSignal;
  d: Deferred<string>;
}

// A hook with a controllable fetcher: each call is stored in calls so the test itself decides
// when and in what order the responses arrive.
function renderTestHook(initialKey = 'a', onError?: (error: unknown) => void) {
  const calls: Call[] = [];

  const rendered = renderHook(
    ({ key }: { key: string }) =>
      useAsyncData(
        (signal) => {
          const d = deferred<string>();
          calls.push({ key, signal, d });
          return d.promise;
        },
        [key],
        { onError },
      ),
    { initialProps: { key: initialKey } },
  );

  return { ...rendered, calls };
}

// useAsyncData — the minimal data layer of pages: request cancellation and protection from
// a "late" response of an old key, loading/fetching separation.
describe('useAsyncData', () => {
  it('returns the first request result and clears loading', async () => {
    const { result, calls } = renderTestHook();

    expect(result.current.loading).toBe(true);

    await act(async () => {
      calls[0].d.resolve('A');
    });

    await waitFor(() => expect(result.current.data).toBe('A'));
    expect(result.current.loading).toBe(false);
    expect(result.current.fetching).toBe(false);
    expect(result.current.error).toBeNull();
    expect(result.current.updatedAt).toBeInstanceOf(Date);
  });

  it('does not let a late response from an old key overwrite fresh data', async () => {
    const { result, calls, rerender } = renderTestHook('a');

    // Filter change: the old request (key a) is still in flight, a new one (key b) starts
    rerender({ key: 'b' });
    expect(calls).toHaveLength(2);

    await act(async () => {
      calls[1].d.resolve('B');
    });
    await waitFor(() => expect(result.current.data).toBe('B'));

    // The late response from the old key is ignored
    await act(async () => {
      calls[0].d.resolve('A');
    });

    expect(result.current.data).toBe('B');
  });

  it('cancels the request on unmount', () => {
    const { calls, unmount } = renderTestHook();

    expect(calls[0].signal.aborted).toBe(false);

    unmount();

    expect(calls[0].signal.aborted).toBe(true);
  });

  it('reload is quiet by default: loading stays off, fetching turns on', async () => {
    const { result, calls } = renderTestHook();

    await act(async () => {
      calls[0].d.resolve('A');
    });
    await waitFor(() => expect(result.current.loading).toBe(false));

    let reloaded!: Promise<void>;
    act(() => {
      reloaded = result.current.reload();
    });

    await waitFor(() => expect(result.current.fetching).toBe(true));
    expect(result.current.loading).toBe(false);

    await act(async () => {
      calls[1].d.resolve('A2');
    });
    await reloaded;

    expect(result.current.data).toBe('A2');
    expect(result.current.fetching).toBe(false);
  });

  it('an error goes into state and onError, a cancel does not', async () => {
    const onError = vi.fn();
    const { result, calls, unmount } = renderTestHook('a', onError);

    await act(async () => {
      calls[0].d.reject(new Error('boom'));
    });

    await waitFor(() => expect(result.current.error).toBeInstanceOf(Error));
    expect(onError).toHaveBeenCalledTimes(1);
    expect(result.current.loading).toBe(false);
    expect(result.current.fetching).toBe(false);

    // A cancel (unmount) must not be reported as an error
    unmount();
    expect(onError).toHaveBeenCalledTimes(1);
  });
});
