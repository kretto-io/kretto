import { theme as antdTheme } from 'antd';

/**
 * K6 mark geometry.
 *
 * The invariants are load-bearing — they must not be "tidied up":
 * - contour and frame gap 4.8 units: 4.4 px at 22px, 3.2 px at 16px (the only detail of the mark
 *   that survives at a small size);
 * - air on both sides of the seam 1.4 units (1.3 px at 22px): any less and the gap renders as a grey seam
 *   and merges with the stroke;
 * - the seam runs through and ends flush with the contour (1…23): protruding tips gave a 2 px nick
 *   on the edge — it read from above as "handlebars on a fork".
 * Line caps — butt (the default): rounding eats the gap.
 */
const FACE_AND_CONTOUR =
  'M9.6 1H4.6A1.6 1.6 0 0 0 3 2.6v18.8A1.6 1.6 0 0 0 4.6 23h5V1' +
  'M14.4 23h5a1.6 1.6 0 0 0 1.6-1.6V2.6A1.6 1.6 0 0 0 19.4 1h-5v22';

/** The inner `口` frame with a cut where the seam passes. */
const FRAME = 'M9.5 8.4H7.6V16h1.9M14.5 16h1.9V8.4h-1.9';

/** The seam between the IS (outer contour) and k8s (inner frame): through, flush with the contour. */
const SEAM = 'M12 1v22';

interface BrandMarkProps {
  /** Mark side in px. 22 in the rail, 48 on the login screen. */
  size?: number;
  /** Colour of the engraving and the seam; defaults to the theme accent. */
  color?: string;
  /**
   * `full` — tile face, hairline contour and accent engraving (the UI);
   * `mono` — a single ink (print, third-party backgrounds): the face is transparent, everything else is given by colour.
   */
  variant?: 'full' | 'mono';
}

/**
 * The `kretto` mark — a Hong Kong mahjong tile cut by a seam.
 *
 * Meaning: the open outer contour — the IS, the task customer; the inner `口` frame —
 * the k8s slot; the central line — the seam the service stands on and everything passes through. The face and contour
 * are drawn as a single shape: the gap reaches the background, otherwise the gap would show the face colour and stay merged.
 * The mark lives in one place: the rail and the login screen must not draw it differently.
 */
export function BrandMark({ size = 22, color, variant = 'full' }: BrandMarkProps) {
  const { token } = antdTheme.useToken();
  const accent = color ?? token.colorPrimary;
  const mono = variant === 'mono';

  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" aria-hidden="true">
      <path
        d={FACE_AND_CONTOUR}
        fill={mono ? 'none' : token.colorFillTertiary}
        stroke={mono ? accent : token.colorBorder}
        strokeWidth={1.6}
      />
      <path d={FRAME} stroke={accent} strokeWidth={1.6} />
      <path d={SEAM} stroke={accent} strokeWidth={1.7} />
    </svg>
  );
}

/** For guard tests: the geometry is a contract and must not change without re-measuring at 22px and 16px. */
export const BRAND_MARK_GEOMETRY = { FACE_AND_CONTOUR, FRAME, SEAM } as const;

