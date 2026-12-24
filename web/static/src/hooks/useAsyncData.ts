import { useCallback, useEffect, useRef, useState } from 'react';

export interface UseAsyncDataOptions {
  /** Called on error; a cancelled request (AbortError) does not reach it. */
  onError?: (error: unknown) => void;
}

export interface UseAsyncDataResult<T> {
  data: T | undefined;
  error: unknown;
  /** true only for the first load and a key change — for the table spinner. */
  loading: boolean;
  /** true for any load, including background ones (refresh indicator). */
  fetching: boolean;
  /** Time of the last successful response (for LastUpdated). */
  updatedAt: Date | null;
  /** Reloads the current key; quiet by default — without the table spinner. */
  reload: (options?: { silent?: boolean }) => Promise<void>;
}

/**
 * useAsyncData — a minimal data layer for list pages:
 *  - cancels the previous request on key change and on unmount (AbortController);
 *  - prevents a "late" response from overwriting fresh data (monotonic requestId);
 *  - separates loading (first load/filter change) from fetching (any, including auto-refresh),
 *    so the table does not flash a spinner on every auto-refresh tick;
 *  - keeps the error in state while leaving the error toast to the page (onError).
 *
 * The key is set by an array of deps — like useEffect; the array length must be stable.
 */
export function useAsyncData<T>(
  fetcher: (signal: AbortSignal) => Promise<T>,
  deps: readonly unknown[],
  options: UseAsyncDataOptions = {},
): UseAsyncDataResult<T> {
  const [data, setData] = useState<T | undefined>(undefined);
  const [error, setError] = useState<unknown>(null);
  const [loading, setLoading] = useState(true);
  const [fetching, setFetching] = useState(true);
  const [updatedAt, setUpdatedAt] = useState<Date | null>(null);

  const fetcherRef = useRef(fetcher);
  fetcherRef.current = fetcher;

  const onErrorRef = useRef(options.onError);
  onErrorRef.current = options.onError;

  // The current request number: responses from old keys are discarded.
  const requestIdRef = useRef(0);
  const controllerRef = useRef<AbortController | null>(null);
  const mountedRef = useRef(true);

  const run = useCallback(async (silent: boolean) => {
    controllerRef.current?.abort();

    const controller = new AbortController();
    controllerRef.current = controller;

    const requestId = ++requestIdRef.current;

    if (!silent) {
      setLoading(true);
    }

    setFetching(true);

    try {
      const result = await fetcherRef.current(controller.signal);

      if (controller.signal.aborted || requestId !== requestIdRef.current || !mountedRef.current) {
        return;
      }

      setData(result);
      setError(null);
      setUpdatedAt(new Date());
    } catch (err) {
      if (controller.signal.aborted || requestId !== requestIdRef.current || !mountedRef.current) {
        return;
      }

      setError(err);
      onErrorRef.current?.(err);
    } finally {
      if (requestId === requestIdRef.current && mountedRef.current) {
        setFetching(false);

        if (!silent) {
          setLoading(false);
        }
      }
    }
  }, []);

  useEffect(() => {
    mountedRef.current = true;
    void run(false);

    return () => {
      mountedRef.current = false;
      controllerRef.current?.abort();
    };
    // The key is set by the caller; the fetcher is read through a ref so the effect does not re-run.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, deps);

  const reload = useCallback((opts?: { silent?: boolean }) => run(opts?.silent ?? true), [run]);

  return { data, error, loading, fetching, updatedAt, reload };
}
