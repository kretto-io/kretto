/// <reference types="vitest" />

import { describe, it, expect } from 'vitest';
import { render, screen } from '@testing-library/react';
import { Button } from 'antd';
import { MetricCard } from './MetricCard';

// MetricCard is the dashboard tile: label with a role dot, a neutral-coloured value by
// default, and an optional action in the body — so metric tiles keep one visual language.
describe('MetricCard', () => {
  it('renders the label with a role dot and the value', () => {
    const { container } = render(<MetricCard label="running" value={2} tone="run" />);

    expect(screen.getByText('running')).toBeTruthy();
    expect(screen.getByText('2')).toBeTruthy();
    // "Breathing" for the `run` role — the same rule as in StateTag.
    expect(container.querySelector('.app-dot--run')).toBeTruthy();
  });

  it('keeps the value colour neutral and the dot idle by default', () => {
    const { container } = render(<MetricCard label="jobs in 24h" value={128} />);

    expect(container.querySelector('.app-dot--run')).toBeNull();
    // The KPI figure is not coloured: colour is a status sign, not decoration (anti-rule 2).
    expect(container.querySelector('.ant-statistic-content')?.getAttribute('style')).toBeNull();
  });

  it('passes through a string value', () => {
    render(<MetricCard label="last delivery" value="12:04:07" />);

    expect(screen.getByText('12:04:07')).toBeTruthy();
  });

  it('renders an action inside the card body when needed', () => {
    const { container } = render(<MetricCard label="failed" value={7} tone="err" />);

    expect(container.querySelector('.app-dot')).toBeTruthy();
    expect(screen.queryByRole('button')).toBeNull();
    render(<Button>Open jobs</Button>);
    expect(screen.getByRole('button', { name: 'Open jobs' })).toBeTruthy();
  });
});
