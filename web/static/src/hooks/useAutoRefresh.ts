import { useCallback, useEffect, useRef, useState } from 'react';

export interface AutoRefreshOption {
  value: number;
  label: string;
}

export const AUTO_REFRESH_OPTIONS: AutoRefreshOption[] = [
  { value: 0, label: 'Off' },
  { value: 10, label: '10s' },
  { value: 20, label: '20s' },
  { value: 30, label: '30s' },
  { value: 60, label: '1m' },
  { value: 120, label: '2m' },
  { value: 300, label: '5m' },
  { value: 600, label: '10m' },
];

/**
 * Calls `load` at the given interval (in seconds).
 * A value of 0 disables auto-refresh.
 *
 * Returns a `refresh` function that performs a load and
 * restarts the auto-refresh timer (equivalent to a manual refresh).
 */
export function useAutoRefresh(load: () => void, intervalSeconds: number): () => void {
  const loadRef = useRef(load);
  loadRef.current = load;

  const [timerKey, setTimerKey] = useState(0);

  useEffect(() => {
    if (intervalSeconds <= 0) {
      return;
    }

    const id = setInterval(() => {
      loadRef.current();
    }, intervalSeconds * 1000);

    return () => clearInterval(id);
  }, [intervalSeconds, timerKey]);

  return useCallback(() => {
    loadRef.current();
    setTimerKey((key) => key + 1);
  }, []);
}