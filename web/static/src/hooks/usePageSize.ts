import { useEffect, useState } from 'react';

const STORAGE_PREFIX = 'page-size:';
const DEFAULT_PAGE_SIZE = 20;

function readPageSize(key: string): number {
  try {
    const raw = sessionStorage.getItem(STORAGE_PREFIX + key);
    if (!raw) {
      return DEFAULT_PAGE_SIZE;
    }

    const parsed = Number(raw);
    return Number.isFinite(parsed) && parsed > 0 ? parsed : DEFAULT_PAGE_SIZE;
  } catch {
    return DEFAULT_PAGE_SIZE;
  }
}

/**
 * Stores the selected pagination page size separately for each page
 * in sessionStorage. The size is restored when returning to the same page,
 * but does not apply to other pages. The current page is not persisted.
 */
export function usePageSize(key: string): [number, (value: number) => void] {
  const storageKey = STORAGE_PREFIX + key;
  const [pageSize, setPageSize] = useState<number>(() => readPageSize(key));

  useEffect(() => {
    try {
      sessionStorage.setItem(storageKey, String(pageSize));
    } catch {
      // sessionStorage may be unavailable (e.g. in private mode)
    }
  }, [storageKey, pageSize]);

  return [pageSize, setPageSize];
}
