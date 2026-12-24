/**
 * Theme palettes and tokens for the kretto UI on AntD 5.
 *
 * Rules:
 *  - role values are the single source of truth for the palette (`tokens.test.ts` freezes them);
 *  - components never hardcode colours: both React and CSS take them from here;
 *  - the dark theme is single (graphite + amber) and is the primary one; the light theme has two
 *    palettes (`azure-deep` default, `azure-blue` alternative).
 */
import { theme } from 'antd';
import type { ThemeConfig } from 'antd';
import { MONO_FONT_FAMILY, SANS_FONT_FAMILY } from './brand';

/** Theme mode. Single source of truth: `hooks/useTheme.ts` imports the type from here. */
export type ThemeMode = 'light' | 'dark';

/** Colour as `[r, g, b, alpha]`: accepts `#rgb`/`#rrggbb` and `rgb()`/`rgba()`. */
function parseColor(color: string): [number, number, number, number] {
  const rgba = color.match(/rgba?\(([^)]+)\)/);

  if (rgba) {
    const parts = rgba[1].split(',').map((value) => parseFloat(value.trim()));

    return [parts[0], parts[1], parts[2], parts.length > 3 ? parts[3] : 1];
  }

  const hex = color.replace('#', '');
  const full = hex.length === 3 ? hex.split('').map((c) => c + c).join('') : hex;

  return [
    parseInt(full.slice(0, 2), 16),
    parseInt(full.slice(2, 4), 16),
    parseInt(full.slice(4, 6), 16),
    1,
  ];
}

/**
 * Opaque colour: a translucent role composited over a base.
 *
 * Needed where CSS sets a fill rather than a label: an rgba role behaves differently on the canvas
 * and on a surface, which made a tonal button label on the canvas drop below the threshold
 * (measured defect: `#a9500a` on the soft accent background over `#e2ecf9` — 4.08:1 instead of 4.5:1).
 */
function solidOver(color: string, base: string): string {
  const [r, g, b, alpha] = parseColor(color);
  const [baseR, baseG, baseB] = parseColor(base);

  return `#${[r, g, b]
    .map((channel, index) => Math.round(channel * alpha + [baseR, baseG, baseB][index] * (1 - alpha)))
    .map((channel) => channel.toString(16).padStart(2, '0'))
    .join('')}`;
}

/** Light palettes. */
export type LightPalette = 'azure-deep' | 'azure-blue';

/** Default light-theme palette: an orange accent in two roles. */
export const DEFAULT_LIGHT_PALETTE: LightPalette = 'azure-deep';

/**
 * Palette roles. The parentheses hold the AntD token the role maps to in `getThemeConfig`.
 */
export interface AppPalette {
  /** application background (`colorBgLayout`) */
  bg: string;
  /** secondary surface: header, breadcrumb strip (`colorBgLayout` is bluer in light palettes) */
  bgAlt: string;
  /** blocks and inputs surface (`colorBgContainer`) */
  surface: string;
  /** surface inside a block: CodeBlock body, filled Descriptions column */
  surfaceAlt: string;
  /** left rail background — part of the palette, equals the surface in the dark theme */
  rail: string;
  /** hairline border (`colorBorderSecondary`, `colorSplit`) */
  border: string;
  /** stronger border for inputs and chips (`colorBorder`) */
  borderStrong: string;
  /** primary text (`colorText`) */
  text: string;
  /** secondary text (`colorTextSecondary`) */
  textSecondary: string;
  /** tertiary text: labels, time (`colorTextTertiary`) */
  textTertiary: string;
  /** accent for fills, markers, bars, dots and frames — 3:1 threshold */
  accent: string;
  /** accent TEXT: links, labels, active menu item — 4.5:1 threshold; fallback — `accent` */
  accentText: string;
  /** label on an accent fill */
  accentInk: string;
  /** soft accent background: primary button, active menu item */
  accentSoft: string;
  /** primary hover fill — tuned for a white label */
  accentStrong: string;
  /** label on the primary hover fill */
  accentStrongInk: string;
  /**
   * Links and clickable entities (`colorLink`). In the dark theme it equals the accent — amber is
   * the "clickable" colour; in light palettes it is a separate blue step, because accent text there
   * gives a "terracotta carpet" and drops to the very threshold on a hovered row.
   */
  link: string;
  /** link hover (`colorLinkHover`) */
  linkHover: string;
  /** soft background for a danger action */
  errorSoft: string;
  /** danger action hover fill */
  errorStrong: string;
  /** label on the danger action hover fill */
  errorStrongInk: string;
  /** table header fill (`colorFillAlter`) */
  fill: string;
  /** row hover, chips (`colorFillTertiary`) */
  fillAlt: string;
  /** "success" status (`colorSuccess`) */
  success: string;
  /** "running" status (`colorInfo`) — it has its own colour and is not painted with the accent */
  running: string;
  /** "pending" status (`colorWarning`) */
  warning: string;
  /** "error" status (`colorError`) */
  error: string;
  /** neutral status (`--idle`): dot colour; the text takes the secondary colour */
  idle: string;
  /** caret selection colour; not set in the dark theme — the accent fallback applies */
  selection?: string;
  /** text colour inside the selection */
  selectionInk?: string;
}

/**
 * The dark theme is primary: graphite + amber. `accentText` here equals the accent: a separate
 * dark step for text is not needed (amber on graphite gives the required contrast), so the
 * fallback matches the role.
 */
const DARK: AppPalette = {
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
  // Link = accent: in the dark theme amber reads as "clickable" both on backgrounds and on the canvas.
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
  // `selection` is not set: in the dark theme the selection works on the accent.
};

/**
 * Default light palette — `azure-deep`: blue-tinted backgrounds + an orange accent in two roles.
 * `accent` — fills and markers (3.58:1 on white, non-text threshold 3.0);
 * `accentText` — the dark step for text (5.47:1 on white); `accentStrong` = `accentText`
 * (a white label gives 5.47:1); `accentInk` — label on the orange fill (4.93:1).
 */
const AZURE_DEEP: AppPalette = {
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
  // Navigation blue: 6.16 on the surface, 5.07 on the tinted background, 5.16 on the layout background; hover — blue-8.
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
  // Text selection is neutral: the accent is too loud for highlighting in the light theme.
  selection: '#a8c4dc',
  selectionInk: '#0d1a24',
};

/**
 * Alternative — `azure-blue`: the same blue-tinted backgrounds, a solid blue accent (AntD blue-7).
 * There is no separate text step — the `accent` fallback applies;
 * the "running" status is moved to cyan so it does not clash with the accent.
 */
const AZURE_BLUE: AppPalette = {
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
  // In this palette the accent is already blue: the link role equals it, only hover differs.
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
  // Selection highlight is inherited from `azure-deep` but on this palette's own bounds.
  selection: '#b9cfe3',
  selectionInk: '#0f1b26',
};

/** Palettes per mode. The light mode is a table of variants with `azure-deep` as the default. */
const PALETTES: Record<ThemeMode, { default: AppPalette; variants?: Record<LightPalette, AppPalette> }> = {
  dark: { default: DARK },
  light: { default: AZURE_DEEP, variants: { 'azure-deep': AZURE_DEEP, 'azure-blue': AZURE_BLUE } },
};

/** Returns the palette for the mode and (for the light theme) the selected variant. */
export function getAppPalette(
  mode: ThemeMode,
  lightPalette: LightPalette = DEFAULT_LIGHT_PALETTE,
): AppPalette {
  if (mode === 'dark') return PALETTES.dark.default;

  return PALETTES.light.variants?.[lightPalette] ?? AZURE_DEEP;
}

/**
 * CSS variables that `ThemeCssVars` (`src/App.tsx`) sets on `<html>`.
 *
 * Needed by the rules in `styles/global.css` (tonal buttons, status dot, selection, mono):
 * where AntD has no token or component, CSS takes the colour from here rather than a literal —
 * so the palette stays in one place.
 */
export function getPaletteCssVars(palette: AppPalette): Record<string, string> {
  return {
    '--app-bg-layout': palette.bg,
    '--app-text': palette.text,
    '--app-accent': palette.accent,
    '--app-accent-text': palette.accentText,
    '--app-accent-soft': palette.accentSoft,
    // Opaque button fills: composed against the surface, so the label keeps contrast
    // on the canvas too (see `solidOver`). The `*-soft` roles stay for AntD (`Menu.itemSelectedBg`).
    '--app-accent-soft-solid': solidOver(palette.accentSoft, palette.surface),
    '--app-accent-strong': palette.accentStrong,
    '--app-accent-strong-ink': palette.accentStrongInk,
    '--app-error': palette.error,
    '--app-error-soft': palette.errorSoft,
    '--app-error-soft-solid': solidOver(palette.errorSoft, palette.surface),
    '--app-error-strong': palette.errorStrong,
    '--app-error-strong-ink': palette.errorStrongInk,
    '--app-mono': MONO_FONT_FAMILY,
    // In the dark theme there is no selection role — the accent and its label fallback apply.
    '--app-selection': palette.selection ?? palette.accent,
    '--app-selection-ink': palette.selectionInk ?? palette.accentInk,
  };
}

/**
 * AntD theme config for the mode: palette + typography + `components.*`.
 *
 * Shadows are not disabled: flatness is about blocks (AntD Card/Table has none anyway —
 * only a hairline), while floating layers (Dropdown, Tooltip, Modal) keep their standard shadow.
 */
export function getThemeConfig(
  mode: ThemeMode,
  lightPalette: LightPalette = DEFAULT_LIGHT_PALETTE,
): ThemeConfig {
  const p = getAppPalette(mode, lightPalette);

  return {
    algorithm: mode === 'dark' ? theme.darkAlgorithm : theme.defaultAlgorithm,
    token: {
      borderRadius: 6,
      fontFamily: SANS_FONT_FAMILY,
      fontFamilyCode: MONO_FONT_FAMILY,
      fontSize: 13.5,
      fontSizeSM: 12,
      fontSizeLG: 15,
      colorPrimary: p.accent,
      colorPrimaryBg: p.accentSoft,
      colorPrimaryBorder: p.accent,
      // Link — a separate role: matches the accent in the dark theme, a blue step in light ones.
      colorLink: p.link,
      colorLinkHover: p.linkHover,
      colorInfo: p.running,
      colorSuccess: p.success,
      colorWarning: p.warning,
      colorError: p.error,
      colorText: p.text,
      colorTextSecondary: p.textSecondary,
      colorTextTertiary: p.textTertiary,
      colorTextDescription: p.textTertiary,
      colorBgLayout: p.bg,
      colorBgContainer: p.surface,
      colorBgElevated: p.surface,
      colorBorder: p.borderStrong,
      colorBorderSecondary: p.border,
      colorSplit: p.border,
      colorFill: p.fill,
      colorFillSecondary: p.fill,
      colorFillTertiary: p.fillAlt,
      colorFillQuaternary: p.fill,
      colorFillAlter: p.fill,
    },
    components: {
      Layout: {
        headerBg: p.surface,
        headerHeight: 64,
        headerPadding: 24,
        siderBg: p.rail,
        bodyBg: p.bg,
        // The rail is `Sider theme="light"`: the collapse trigger colour comes from its tokens,
        // not from hardcoded #001529/#002140.
        lightSiderBg: p.rail,
        lightTriggerBg: p.fill,
        lightTriggerColor: p.textTertiary,
      },
      Menu: {
        itemHeight: 40,
        itemBorderRadius: 6,
        itemMarginInline: 8,
        itemPaddingInline: 12,
        itemBg: 'transparent',
        itemColor: p.textSecondary,
        itemHoverBg: p.fillAlt,
        itemHoverColor: p.text,
        // The active item is a highlight pill with accent text (idiom 05), no left bar.
        itemSelectedBg: p.accentSoft,
        itemSelectedColor: p.accentText,
        activeBarWidth: 0,
        iconSize: 15,
        collapsedIconSize: 18,
      },
      Card: {
        headerBg: p.surface,
        headerFontSize: 15,
        headerHeight: 56,
        headerPadding: 20,
        bodyPadding: 20,
      },
      Table: {
        headerBg: p.fill,
        headerColor: p.text,
        headerSplitColor: 'transparent',
        borderColor: p.border,
        rowHoverBg: p.fillAlt,
        cellFontSizeMD: 13.5,
        // 11px + 22px line ≈ 44–46px: the target row density at size="middle".
        cellPaddingBlockMD: 11,
        cellPaddingInlineMD: 16,
        headerBorderRadius: 0,
      },
      Descriptions: {
        labelBg: p.fill,
        labelColor: p.textSecondary,
        titleColor: p.text,
        itemPaddingBottom: 8,
      },
      Statistic: {
        titleFontSize: 12.5,
        // Large KPI figures — 28px/500; the colour is neutral, the role dot lives in MetricCard.
        contentFontSize: 28,
      },
      Tag: {
        defaultBg: p.fillAlt,
        defaultColor: p.textSecondary,
      },
      Progress: {
        defaultColor: p.accent,
        remainingColor: p.fillAlt,
        lineBorderRadius: 2,
      },
      Button: {
        primaryColor: p.accentText,
        primaryShadow: 'none',
        defaultShadow: 'none',
        dangerShadow: 'none',
        // Functional buttons (Refresh, Back, Suspend…) are visible plates on the surface, not
        // a transparent outline: on flat content the `borderStrong` frame gives only ~1.5–1.9:1
        // against the background, and the button "blends" into the canvas. The surface background
        // plus the `fillAlt` hover fill bring the shape back.
        defaultBg: p.surface,
        defaultColor: p.text,
        defaultBorderColor: p.borderStrong,
        defaultHoverBg: p.fillAlt,
        defaultHoverColor: p.accentText,
        defaultHoverBorderColor: p.accent,
        contentFontSize: 13,
      },
    },
  };
}
