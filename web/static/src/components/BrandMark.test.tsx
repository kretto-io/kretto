/// <reference types="vitest" />

import { describe, it, expect } from 'vitest';
import { render } from '@testing-library/react';
import { BrandMark, BRAND_MARK_GEOMETRY } from './BrandMark';

const { FACE_AND_CONTOUR, FRAME, SEAM } = BRAND_MARK_GEOMETRY;

// BrandMark draws the kretto mark as SVG: the tests pin its geometry (broken face, seam
// through the frame), the mono variant and that it stays decorative next to the product name.
describe('BrandMark', () => {
  it('renders the mark as an svg of the requested size', () => {
    const { container } = render(<BrandMark size={48} />);
    const svg = container.querySelector('svg');

    expect(svg?.getAttribute('width')).toBe('48');
    expect(svg?.getAttribute('height')).toBe('48');
  });

  it('paints the engraving and the seam with the passed colour', () => {
    const { container } = render(<BrandMark color="#ffb020" />);
    const strokes = Array.from(container.querySelectorAll('path')).map((p) =>
      p.getAttribute('stroke'),
    );

    // Exactly two lines take the accent: the inner frame and the seam; the contour takes the theme hairline.
    expect(strokes.filter((s) => s === '#ffb020')).toHaveLength(2);
  });

  it('draws the face as a broken shape, not as a full rect', () => {
    // Guard for the defect: a full-rectangle face shows its own colour in the gap instead of the
    // background, and the "hole" disappears — while still compiling and looking almost the same.
    const { container } = render(<BrandMark />);
    const svg = container.querySelector('svg');
    const face = svg?.querySelector(`path[d="${FACE_AND_CONTOUR}"]`);

    expect(svg?.querySelector('rect')).toBeNull();
    expect(face?.getAttribute('fill')).not.toBe('none');
    expect(FACE_AND_CONTOUR.match(/M/g)).toHaveLength(2); // two halves: the gap goes through
  });

  it('breaks the frame where the seam passes', () => {
    // The full `口` frame is one subpath; with the cut — two. Otherwise the stem crosses it instead of passing through.
    expect(FRAME.match(/M/g)).toHaveLength(2);
  });

  it('keeps the seam flush with the contour', () => {
    // A protruding tip gave a 2 px nick on the edge — it read from above as "handlebars on a fork".
    const match = SEAM.match(/^M12 (\d+(?:\.\d+)?)v(\d+(?:\.\d+)?)$/);
    expect(match).not.toBeNull();

    const top = Number(match?.[1]);
    const bottom = top + Number(match?.[2]);
    expect(top).toBe(1);
    expect(bottom).toBe(23);
  });

  it('falls back to one colour in the mono variant', () => {
    const { container } = render(<BrandMark color="#ffb020" variant="mono" />);
    const paths = Array.from(container.querySelectorAll('path'));

    expect(paths).toHaveLength(3);
    expect(paths.every((p) => p.getAttribute('stroke') === '#ffb020')).toBe(true);
    expect(paths[0].getAttribute('fill')).toBe('none');
  });

  it('stays decorative: the product name next to it carries the meaning', () => {
    const { container } = render(<BrandMark />);

    expect(container.querySelector('svg')?.getAttribute('aria-hidden')).toBe('true');
  });
});

