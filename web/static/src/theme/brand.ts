/**
 * The kretto brand core in code — the single source of truth for the product name and fonts.
 *
 * The name and fonts are never hardcoded per component or page: change the values here.
 */

/** Product name. Lowercase Latin only — including at the start of a sentence. */
export const APP_NAME = 'kretto';

/**
 * Font family stacks. Only system stacks are bundled for now: no vendor woff2 files
 * are included (the font sources are not available offline).
 * The names start with the target OFL families, so embedding the fonts does not change the values.
 */
export const SANS_FONT_FAMILY =
  '"IBM Plex Sans","Segoe UI",Roboto,"Helvetica Neue",system-ui,sans-serif';

export const MONO_FONT_FAMILY =
  '"IBM Plex Mono","JetBrains Mono","SFMono-Regular",Menlo,Consolas,monospace';
