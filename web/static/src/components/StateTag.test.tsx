/// <reference types="vitest" />

import { describe, it, expect } from 'vitest';
import { render, screen } from '@testing-library/react';
import { StateTag } from './StateTag';

// StateTag renders a state word next to its role dot: only the running role animates, and an
// empty state falls back to the idle role and a dash.
describe('StateTag', () => {
  it('renders the state word next to a role dot', () => {
    const { container } = render(<StateTag state="Succeeded" />);

    expect(screen.getByText('Succeeded')).toBeTruthy();
    expect(container.querySelector('.app-dot')).toBeTruthy();
  });

  it('animates the dot only for the running role', () => {
    const running = render(<StateTag state="Running" />).container.querySelector('.app-dot');
    const succeeded = render(<StateTag state="Succeeded" />).container.querySelector('.app-dot');

    // "Breathing" is the only motion in the UI, and it belongs to the `run` role.
    expect(running?.classList.contains('app-dot--run')).toBe(true);
    expect(succeeded?.classList.contains('app-dot--run')).toBe(false);
  });

  it('falls back to the idle role and a dash for an empty state', () => {
    const { container } = render(<StateTag state="" />);

    expect(screen.getByText('-')).toBeTruthy();
    expect(container.querySelector('.app-dot--run')).toBeNull();
  });
});
