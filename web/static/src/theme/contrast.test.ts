/// <reference types="vitest" />

import { describe, it, expect } from 'vitest';
import { theme } from 'antd';
import { DEFAULT_LIGHT_PALETTE, getAppPalette, getPaletteCssVars, getThemeConfig } from './tokens';
import type { LightPalette, ThemeMode } from './tokens';

/**
 * Contrast guard on the REAL AntD tokens.
 *
 * `tokens.test.ts` freezes the palette values, but does not answer "what does this look like after
 * the AntD generator": AntD derives its own `*Bg`/`*Border` from the seed tokens, and that is how
 * "green on green" in the light theme (chip `Tag color="success"` = 2.64:1) slipped through.
 * Here we compute WCAG on what `getDesignToken` actually returns (seed → algorithm → map tokens).
 */

type RGB = [number, number, number];

function parse(color: string): { rgb: RGB; alpha: number } {
  const rgba = color.match(/rgba?\(([^)]+)\)/);

  if (rgba) {
    const parts = rgba[1].split(',').map((value) => parseFloat(value.trim()));

    return { rgb: [parts[0], parts[1], parts[2]], alpha: parts.length > 3 ? parts[3] : 1 };
  }

  const hex = color.replace('#', '');
  const full = hex.length === 3 ? hex.split('').map((c) => c + c).join('') : hex;

  return {
    rgb: [0, 2, 4].map((i) => parseInt(full.slice(i, i + 2), 16)) as RGB,
    alpha: 1,
  };
}

/** A translucent colour over an opaque base → hex. */
function flatten(color: string, base: string): string {
  const fg = parse(color);
  const bg = parse(base);
  const rgb = fg.rgb.map((c, i) => Math.round(c * fg.alpha + bg.rgb[i] * (1 - fg.alpha)));

  return `#${rgb.map((c) => c.toString(16).padStart(2, '0')).join('')}`;
}

function luminance(color: string): number {
  const channels = parse(color).rgb.map((c) => {
    const s = c / 255;

    return s <= 0.03928 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
  });

  return 0.2126 * channels[0] + 0.7152 * channels[1] + 0.0722 * channels[2];
}

/** WCAG contrast: `fg` — text (may be translucent), `bg` — an opaque background. */
function contrast(fg: string, bg: string): number {
  const f = luminance(flatten(fg, bg));
  const b = luminance(bg);
  const [hi, lo] = f > b ? [f, b] : [b, f];

  return (hi + 0.05) / (lo + 0.05);
}

/** Tokens that AntD returns for our theme config. */
function designTokens(mode: ThemeMode, palette: LightPalette = DEFAULT_LIGHT_PALETTE) {
  return theme.getDesignToken(getThemeConfig(mode, palette));
}

const CASES: Array<{ mode: ThemeMode; palette: LightPalette; title: string }> = [
  { mode: 'dark', palette: 'azure-deep', title: 'dark' },
  { mode: 'light', palette: 'azure-deep', title: 'light / azure-deep' },
  { mode: 'light', palette: 'azure-blue', title: 'light / azure-blue' },
];

// contrast on real AntD tokens freezes the WCAG contrast of the shipped theme palettes — text,
// chips/rows/headers, brand roles and tonal buttons — so a palette tweak cannot make the UI
// unreadable.
describe('contrast on real AntD tokens', () => {
  it.each(CASES)('keeps text roles readable on the surface ($title)', ({ mode, palette }) => {
    const t = designTokens(mode, palette);
    const surface = t.colorBgContainer;
    const pairs: Array<[string, string]> = [
      ['primary text', t.colorText],
      ['secondary text', t.colorTextSecondary],
      ['tertiary text', t.colorTextTertiary],
      ['ok role (status)', t.colorSuccess],
      ['run role (status)', t.colorInfo],
      ['warn role (status)', t.colorWarning],
      ['err role (status)', t.colorError],
      ['link', t.colorLink],
    ];

    pairs.forEach(([name, color]) => {
      expect(contrast(color, surface), `${name} on the surface (${mode}/${palette})`).toBeGreaterThanOrEqual(4.5);
    });
  });

  it.each(CASES)('keeps chips, rows and the table header readable ($title)', ({ mode, palette }) => {
    const t = designTokens(mode, palette);
    const surface = t.colorBgContainer;
    // The neutral chip (categorical values) and the hover row background are the same fill.
    const chipBg = flatten(t.colorFillTertiary, surface);

    expect(contrast(t.colorTextSecondary, chipBg), `neutral chip (${mode}/${palette})`).toBeGreaterThanOrEqual(4.5);
    expect(contrast(t.colorLink, chipBg), `link on a hovered row (${mode}/${palette})`).toBeGreaterThanOrEqual(4.5);
    // Table header — the colorFillAlter fill.
    expect(
      contrast(t.colorText, flatten(t.colorFillAlter, surface)),
      `table header text (${mode}/${palette})`,
    ).toBeGreaterThanOrEqual(4.5);
  });

  it.each(CASES)('keeps the brand roles readable ($title)', ({ mode, palette }) => {
    const p = getAppPalette(mode, palette);
    const surface = designTokens(mode, palette).colorBgContainer;

    // Active menu item: accent text on the soft accent background.
    expect(
      contrast(p.accentText, flatten(p.accentSoft, surface)),
      `active menu item (${mode}/${palette})`,
    ).toBeGreaterThanOrEqual(4.5);
    // The resting tonal button and the hover fill under a white label.
    expect(contrast(p.error, flatten(p.errorSoft, surface)), `danger at rest (${mode}/${palette})`).toBeGreaterThanOrEqual(4.5);
    expect(contrast(p.accentStrongInk, p.accentStrong), `primary hover (${mode}/${palette})`).toBeGreaterThanOrEqual(4.5);
    expect(contrast(p.errorStrongInk, p.errorStrong), `danger hover (${mode}/${palette})`).toBeGreaterThanOrEqual(4.5);
    // Text selection: in the dark theme the accent fallback applies.
    expect(
      contrast(p.selectionInk ?? p.accentInk, p.selection ?? p.accent),
      `text selection (${mode}/${palette})`,
    ).toBeGreaterThanOrEqual(4.5);
  });

  it.each(CASES)('keeps the tonal button readable on any backdrop ($title)', ({ mode, palette }) => {
    const p = getAppPalette(mode, palette);
    const vars = getPaletteCssVars(p);

    // The tonal button fill in CSS is opaque (composed against the surface), so the label does not
    // "drift" when the button sits on the canvas rather than on a surface: the measured defect —
    // `#a9500a` on the soft accent background over the `#e2ecf9` canvas gave 4.08:1 (norm — 4.5:1).
    expect(vars['--app-accent-soft-solid']).toBe(flatten(p.accentSoft, p.surface));
    expect(
      contrast(p.accentText, vars['--app-accent-soft-solid']),
      `primary at rest (${mode}/${palette})`,
    ).toBeGreaterThanOrEqual(4.5);
    expect(
      contrast(p.error, vars['--app-error-soft-solid']),
      `danger at rest (${mode}/${palette})`,
    ).toBeGreaterThanOrEqual(4.5);
  });

  // The measurement that the ban on preset status chips grew from: the test documents the
  // reason and will fail if the palette changes enough for the rule to be revisited.
  it('shows why preset status chips are banned in the light theme', () => {
    const light = designTokens('light');
    const dark = designTokens('dark');

    expect(
      contrast(light.colorSuccess, flatten(light.colorSuccessBg, light.colorBgContainer)),
      'chip Tag color="success" in the light theme',
    ).toBeLessThan(4.5);
    // In the dark theme the same chip is readable — the ban comes from the light themes, not uniformity.
    expect(
      contrast(dark.colorSuccess, flatten(dark.colorSuccessBg, dark.colorBgContainer)),
      'the same chip in the dark theme',
    ).toBeGreaterThanOrEqual(4.5);
    // Our replacement — "dot + word": the role colour directly on the surface passes in both themes.
    expect(contrast(light.colorSuccess, light.colorBgContainer)).toBeGreaterThanOrEqual(4.5);
    expect(contrast(dark.colorSuccess, dark.colorBgContainer)).toBeGreaterThanOrEqual(4.5);
  });
});
