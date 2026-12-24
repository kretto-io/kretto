import type { CSSProperties } from 'react';

/**
 * Shared style for Descriptions.
 * Makes the labels (headings) more distinguishable from the values.
 */
export const descriptionsStyles: {
  label?: CSSProperties;
  content?: CSSProperties;
} = {
  label: {
    fontWeight: 600,
  },
  content: {
    fontWeight: 400,
  },
};
