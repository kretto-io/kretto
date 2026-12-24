import { useEffect } from 'react';
import { getPaletteCssVars } from './tokens';
import type { AppPalette } from './tokens';

/**
 * Pushes the current palette roles into CSS variables on `<html>`.
 *
 * Needed by rules that live in CSS rather than AntD (`src/styles/global.css`): the `body`
 * background before Layout renders, tonal buttons, the status dot, text selection, the mono stack.
 * Variable names and values come from the tokens (`src/theme/tokens.ts`), so the palette stays
 * in one place. Renders nothing — side effect only.
 */
export function ThemeCssVars({ palette }: { palette: AppPalette }) {
  useEffect(() => {
    const root = document.documentElement.style;

    Object.entries(getPaletteCssVars(palette)).forEach(([name, value]) => {
      root.setProperty(name, value);
    });
  }, [palette]);

  return null;
}
