import { useEffect, useSyncExternalStore } from 'react';
import { theme } from 'antd';
import type { ThemeMode } from '../theme/tokens';

// The key is duplicated in the index.html inline script (applying the theme before first paint).
const STORAGE_KEY = 'theme';

/**
 * The theme lives outside React (a module-level store) on purpose: useTheme() is called both in App
 * (the ConfigProvider algorithm) and in MainLayout (the menu switcher). With a local useState
 * each consumer had its own mode, so toggling the theme did not change the configurator
 * algorithm — the theme only applied after a page reload.
 */
let current: ThemeMode | null = null; // null — the theme has not been toggled yet: take the saved/system one
const listeners = new Set<() => void>();

function readInitialMode(): ThemeMode {
  try {
    const saved = localStorage.getItem(STORAGE_KEY);
    if (saved === 'dark' || saved === 'light') return saved;
  } catch {
    // localStorage is unavailable (private mode) — fall back to the system theme
  }

  const prefersDark =
    typeof window !== 'undefined' &&
    typeof window.matchMedia === 'function' &&
    window.matchMedia('(prefers-color-scheme: dark)').matches;

  return prefersDark ? 'dark' : 'light';
}

// Applies the theme to <html>: data-theme for CSS (global background, color-scheme) and
// colorScheme for native scrollbars/controls.
function applyToDocument(mode: ThemeMode) {
  const root = document.documentElement;
  root.setAttribute('data-theme', mode);
  root.style.colorScheme = mode;
}

function getSnapshot(): ThemeMode {
  return current ?? readInitialMode();
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);

  return () => {
    listeners.delete(listener);
  };
}

/** Sets the theme: saves the choice, applies it to <html> and notifies all consumers. */
export function setThemeMode(mode: ThemeMode) {
  if (mode === getSnapshot()) return;

  current = mode;

  try {
    localStorage.setItem(STORAGE_KEY, mode);
  } catch {
    // not critical: the theme stays applied until reload
  }

  applyToDocument(mode);
  listeners.forEach((listener) => listener());
}

export function toggleTheme() {
  setThemeMode(getSnapshot() === 'dark' ? 'light' : 'dark');
}

export function useTheme() {
  const mode = useSyncExternalStore(subscribe, getSnapshot, getSnapshot);

  // In the browser the theme is usually already set by the index.html inline script; the effect is
  // a safety net (tests, reuse after a system theme change).
  useEffect(() => {
    applyToDocument(mode);
  }, [mode]);

  return {
    mode,
    toggleTheme,
    algorithm: mode === 'dark' ? theme.darkAlgorithm : theme.defaultAlgorithm,
  };
}
