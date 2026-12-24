import { useEffect, useState } from 'react';

const STORAGE_PREFIX = 'auto-refresh-interval:';

function readInterval(key: string): number {
  try {
    const raw = sessionStorage.getItem(STORAGE_PREFIX + key);
    if (!raw) {
      return 0;
    }

    const parsed = Number(raw);
    return Number.isFinite(parsed) && parsed > 0 ? parsed : 0;
  } catch {
    return 0;
  }
}

/**
 * Stores the selected auto-refresh interval separately for each page
 * in sessionStorage. The interval is restored when returning to the same page,
 * but does not apply to other pages.
 */
export function useAutoRefreshInterval(key: string): [number, (value: number) => void] {
  const storageKey = STORAGE_PREFIX + key;
  const [interval, setIntervalState] = useState<number>(() => readInterval(key));

  useEffect(() => {
    try {
      sessionStorage.setItem(storageKey, String(interval));
    } catch {
      // sessionStorage may be unavailable (e.g. in private mode)
    }
  }, [storageKey, interval]);

  return [interval, setIntervalState];
}