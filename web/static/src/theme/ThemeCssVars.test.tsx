/// <reference types="vitest" />

import { describe, it, expect } from 'vitest';
import { render, act } from '@testing-library/react';
import { ThemeCssVars } from './ThemeCssVars';
import { getAppPalette } from './tokens';

/** Reads a variable from <html> — exactly as a rule from global.css would see it. */
function readVar(name: string): string {
  return document.documentElement.style.getPropertyValue(name);
}

/** The effect writes to the DOM outside the React tree, so render/rerender is wrapped in act. */
function renderCssVars(palette: ReturnType<typeof getAppPalette>) {
  return act(() => render(<ThemeCssVars palette={palette} />));
}

// ThemeCssVars writes the active palette roles to <html> as CSS variables and rewrites them on
// a theme change — this is how global.css and AntD follow the selected theme.
describe('ThemeCssVars', () => {
  it('writes the palette roles to <html>', async () => {
    const dark = getAppPalette('dark');

    await renderCssVars(dark);

    // Tonal buttons, the status dot and the body background live on these variables.
    expect(readVar('--app-accent')).toBe(dark.accent);
    expect(readVar('--app-accent-soft')).toBe(dark.accentSoft);
    expect(readVar('--app-accent-strong')).toBe(dark.accentStrong);
    expect(readVar('--app-accent-strong-ink')).toBe('#ffffff');
    expect(readVar('--app-error-strong')).toBe(dark.errorStrong);
    expect(readVar('--app-bg-layout')).toBe(dark.bg);
    expect(readVar('--app-mono')).toContain('IBM Plex Mono');
    // Dark theme: the selection works on the accent (fallback).
    expect(readVar('--app-selection')).toBe(dark.accent);
  });

  it('rewrites the variables when the theme changes', async () => {
    const { rerender } = await renderCssVars(getAppPalette('dark'));
    const light = getAppPalette('light');

    await act(async () => {
      rerender(<ThemeCssVars palette={light} />);
    });

    expect(readVar('--app-accent')).toBe(light.accent);
    expect(readVar('--app-bg-layout')).toBe(light.bg);
    // Light theme: the selection is neutral — it must not stay accent-coloured.
    expect(readVar('--app-selection')).toBe(light.borderStrong);
    expect(readVar('--app-selection')).not.toBe(light.accent);
  });
});
