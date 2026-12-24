/// <reference types="vitest" />

import { describe, it, expect } from 'vitest';
import { getAppPalette, getPaletteCssVars, getThemeConfig } from './tokens';
import type { AppPalette, LightPalette, ThemeMode } from './tokens';
import { MONO_FONT_FAMILY } from './brand';

/**
 * Palette values are frozen: `tokens.ts` is the single source of truth for the UI colours, and
 * a change to any role here must be a deliberate, reviewed edit — not a side effect.
 */
const EXPECTED: Record<string, AppPalette> = {
  dark: {
    bg: '#0c0e10',
    bgAlt: '#121517',
    surface: '#15181c',
    surfaceAlt: '#1b1f24',
    rail: '#15181c',
    border: '#2a313a',
    borderStrong: '#3a434c',
    text: '#e9eef3',
    textSecondary: '#a3aeba',
    textTertiary: '#7d8894',
    accent: '#ffb020',
    accentText: '#ffb020',
    accentInk: '#0c0e10',
    accentSoft: 'rgba(255,176,32,.14)',
    accentStrong: '#8a5a00',
    accentStrongInk: '#ffffff',
    link: '#ffb020',
    linkHover: '#ffb020',
    errorSoft: 'rgba(255,95,86,.14)',
    errorStrong: '#c62828',
    errorStrongInk: '#ffffff',
    fill: 'rgba(255,255,255,.04)',
    fillAlt: 'rgba(255,255,255,.08)',
    success: '#8fd14f',
    running: '#4fc3f7',
    warning: '#ffb020',
    error: '#ff5f56',
    idle: '#7d8894',
  },
  'light / azure-deep': {
    bg: '#e2ecf9',
    bgAlt: '#f3f8ff',
    surface: '#ffffff',
    surfaceAlt: '#ecf4fd',
    rail: '#f0f7ff',
    border: '#c4d8ea',
    borderStrong: '#a8c4dc',
    text: '#0d1a24',
    textSecondary: '#455769',
    textTertiary: '#556679',
    accent: '#e8590c',
    accentText: '#a9500a',
    accentInk: '#0d1a24',
    accentSoft: 'rgba(232,89,12,.10)',
    accentStrong: '#a9500a',
    accentStrongInk: '#ffffff',
    link: '#0958d9',
    linkHover: '#003eb3',
    errorSoft: 'rgba(179,38,30,.10)',
    errorStrong: '#b3261e',
    errorStrongInk: '#ffffff',
    fill: 'rgba(23,93,168,.07)',
    fillAlt: 'rgba(23,93,168,.13)',
    success: '#2f7d32',
    running: '#0b6ba8',
    warning: '#8a5a08',
    error: '#b3261e',
    idle: '#556679',
    selection: '#a8c4dc',
    selectionInk: '#0d1a24',
  },
  'light / azure-blue': {
    bg: '#edf3fa',
    bgAlt: '#f6faff',
    surface: '#ffffff',
    surfaceAlt: '#f1f6fc',
    rail: '#f7fbff',
    border: '#d3e1ef',
    borderStrong: '#b9cfe3',
    text: '#0f1b26',
    textSecondary: '#48596a',
    textTertiary: '#5c6e7e',
    accent: '#0958d9',
    accentText: '#0958d9',
    accentInk: '#ffffff',
    accentSoft: 'rgba(9,88,217,.10)',
    accentStrong: '#0958d9',
    accentStrongInk: '#ffffff',
    link: '#0958d9',
    linkHover: '#003eb3',
    errorSoft: 'rgba(179,38,30,.10)',
    errorStrong: '#b3261e',
    errorStrongInk: '#ffffff',
    fill: 'rgba(23,93,168,.05)',
    fillAlt: 'rgba(23,93,168,.09)',
    success: '#2f7d32',
    running: '#006d75',
    warning: '#96620a',
    error: '#b3261e',
    idle: '#5c6e7e',
    selection: '#b9cfe3',
    selectionInk: '#0f1b26',
  },
};

const CASES: Array<{ mode: ThemeMode; palette: LightPalette; title: string }> = [
  { mode: 'dark', palette: 'azure-deep', title: 'dark' },
  { mode: 'light', palette: 'azure-deep', title: 'light / azure-deep' },
  { mode: 'light', palette: 'azure-blue', title: 'light / azure-blue' },
];

// Palette values are frozen: tokens.ts is the single source of truth for UI colours, so a
// change to any role must be a deliberate edit; an unknown light palette falls back to
// azure-deep and the hover label stays white.
describe('theme tokens — palettes', () => {
  it.each(CASES)('keeps the $title palette values frozen', ({ mode, palette, title }) => {
    expect(getAppPalette(mode, palette)).toEqual(EXPECTED[title]);
  });

  it('falls back to azure-deep for an unknown light palette', () => {
    expect(getAppPalette('light').accent).toBe(getAppPalette('light', 'azure-deep').accent);
    expect(getAppPalette('light').accent).not.toBe(getAppPalette('light', 'azure-blue').accent);
  });

  it('keeps the hover label white in every palette', () => {
    (['dark', 'light'] as ThemeMode[]).forEach((mode) => {
      (['azure-deep', 'azure-blue'] as LightPalette[]).forEach((palette) => {
        const p = getAppPalette(mode, palette);

        expect(p.accentStrongInk).toBe('#ffffff');
        expect(p.errorStrongInk).toBe('#ffffff');
      });
    });
  });
});

// getThemeConfig maps the palette roles to AntD theme tokens and component idioms; the mapping
// is pinned so the UI keeps following the design-system tokens.
describe('theme tokens — AntD', () => {
  it('maps palette roles to AntD tokens', () => {
    const dark = getAppPalette('dark');
    const config = getThemeConfig('dark');

    expect(config.token?.colorPrimary).toBe(dark.accent);
    expect(config.token?.colorText).toBe(dark.text);
    expect(config.token?.colorBgLayout).toBe(dark.bg);
    expect(config.token?.colorBgContainer).toBe(dark.surface);
    // "Running" has its own colour and is not painted with the accent.
    expect(config.token?.colorInfo).toBe(dark.running);
    expect(config.token?.colorInfo).not.toBe(config.token?.colorPrimary);
    expect(config.token?.colorError).toBe(dark.error);
    expect(config.token?.fontFamilyCode).toBe(MONO_FONT_FAMILY);
  });

  it('applies the AntD component idioms', () => {
    const p = getAppPalette('light');
    const config = getThemeConfig('light');

    // Table header and hover row fills, filled label column.
    expect(config.components?.Table?.headerBg).toBe(p.fill);
    expect(config.components?.Table?.rowHoverBg).toBe(p.fillAlt);
    expect(config.components?.Table?.borderColor).toBe(p.border);
    // The active menu item is a highlight pill with accent text.
    expect(config.components?.Menu?.itemSelectedBg).toBe(p.accentSoft);
    expect(config.components?.Menu?.itemSelectedColor).toBe(p.accentText);
    expect(config.components?.Descriptions?.labelBg).toBe(p.fill);
    expect(config.components?.Card?.headerHeight).toBe(56);
    expect(config.components?.Statistic?.contentFontSize).toBe(28);
    // The light-theme rail is its own palette role, not hardcoded #fff/#001529.
    expect(config.components?.Layout?.lightSiderBg).toBe(p.rail);
  });
});

// getPaletteCssVars exposes the palette as CSS variables for global.css: accent roles, mono
// stack and background, with the dark-theme selection falling back to the accent.
describe('theme tokens — CSS variables for global.css', () => {
  it('exposes the accent roles, mono stack and background', () => {
    const light = getAppPalette('light');
    const vars = getPaletteCssVars(light);

    expect(vars['--app-accent']).toBe(light.accent);
    expect(vars['--app-accent-text']).toBe(light.accentText);
    expect(vars['--app-accent-soft']).toBe(light.accentSoft);
    expect(vars['--app-accent-strong']).toBe(light.accentStrong);
    expect(vars['--app-accent-strong-ink']).toBe('#ffffff');
    expect(vars['--app-mono']).toBe(MONO_FONT_FAMILY);
    expect(vars['--app-bg-layout']).toBe(light.bg);
    // Light theme: the selection is neutral, not accent-coloured.
    expect(vars['--app-selection']).toBe(light.borderStrong);
    expect(vars['--app-selection']).not.toBe(light.accent);
  });

  it('falls back to the accent for selection in the dark theme', () => {
    const dark = getAppPalette('dark');
    const vars = getPaletteCssVars(dark);

    expect(vars['--app-selection']).toBe(dark.accent);
    expect(vars['--app-selection-ink']).toBe(dark.accentInk);
  });
});

