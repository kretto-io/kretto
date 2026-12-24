/// <reference types="vitest" />

import { describe, it, expect, beforeEach } from 'vitest';
import { renderHook, act } from '@testing-library/react';
import { theme } from 'antd';
import { useTheme } from './useTheme';

// useTheme owns the light/dark mode: it restores the saved theme, toggles and persists it, and
// syncs the DOM attributes (data-theme, color-scheme) and all consumers read.
describe('useTheme', () => {
  beforeEach(() => {
    localStorage.clear();
    document.documentElement.removeAttribute('data-theme');
  });

  it('defaults to light mode when no saved theme and system prefers light', () => {
    const { result } = renderHook(() => useTheme());

    expect(result.current.mode).toBe('light');
    expect(result.current.algorithm).toBe(theme.defaultAlgorithm);
  });

  it('uses saved dark theme from localStorage', () => {
    localStorage.setItem('theme', 'dark');

    const { result } = renderHook(() => useTheme());

    expect(result.current.mode).toBe('dark');
    expect(result.current.algorithm).toBe(theme.darkAlgorithm);
  });

  it('toggles theme and persists it to localStorage', () => {
    const { result } = renderHook(() => useTheme());
    expect(result.current.mode).toBe('light');

    act(() => {
      result.current.toggleTheme();
    });

    expect(result.current.mode).toBe('dark');
    expect(localStorage.getItem('theme')).toBe('dark');

    act(() => {
      result.current.toggleTheme();
    });

    expect(result.current.mode).toBe('light');
    expect(localStorage.getItem('theme')).toBe('light');
  });

  it('sets data-theme attribute on document element', () => {
    const { result } = renderHook(() => useTheme());

    act(() => {
      result.current.toggleTheme();
    });

    expect(document.documentElement.getAttribute('data-theme')).toBe('dark');
  });

  it('sets color-scheme on the document, so native controls follow the theme', () => {
    const { result } = renderHook(() => useTheme());

    act(() => {
      result.current.toggleTheme();
    });

    expect(document.documentElement.style.colorScheme).toBe(result.current.mode);
  });

  it('keeps all consumers in sync when the theme is toggled', () => {
    // Regression: useTheme() is called both in App (the ConfigProvider algorithm) and in MainLayout
    // (the menu switcher). With a local useState each consumer, the toggle never reached the
    // ConfigProvider — the theme only applied after a page reload.
    const app = renderHook(() => useTheme());
    const layout = renderHook(() => useTheme());
    const initial = app.result.current.mode;

    expect(layout.result.current.mode).toBe(initial);

    act(() => {
      layout.result.current.toggleTheme();
    });

    const expected = initial === 'dark' ? 'light' : 'dark';
    expect(app.result.current.mode).toBe(expected);
    expect(layout.result.current.mode).toBe(expected);
    expect(app.result.current.algorithm).toBe(layout.result.current.algorithm);
  });
});