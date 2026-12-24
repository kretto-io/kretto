/// <reference types="vitest" />

import { describe, it, expect } from 'vitest';
import { render, screen } from '@testing-library/react';
import { LastUpdated } from './LastUpdated';

// LastUpdated prints the auto-refresh timestamp in the page header: a missing value is a dash,
// and the timestamp never wraps per character in a narrow header.
describe('LastUpdated', () => {
  it('renders dash when value is null', () => {
    render(<LastUpdated value={null} />);
    expect(screen.getByText('Last updated: -')).toBeTruthy();
  });

  it('renders formatted timestamp when value is set', () => {
    render(<LastUpdated value={new Date('2026-08-19T06:00:00Z')} />);
    expect(
      screen.getByText((content) => content.startsWith('Last updated:') && content !== 'Last updated: -'),
    ).toBeTruthy();
  });

  it('keeps the timestamp on one line so a narrow header cannot break it per character', () => {
    render(<LastUpdated value={null} />);

    expect(screen.getByText('Last updated: -').style.whiteSpace).toBe('nowrap');
  });
});
