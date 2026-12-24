/// <reference types="vitest" />

import { describe, it, expect, vi } from 'vitest';
import { render, screen, fireEvent } from '@testing-library/react';
import { AutoRefreshButton } from './AutoRefreshButton';

// AutoRefreshButton is the shared interval selector of list pages: it calls onRefresh on
// schedule, reports the chosen interval, and keeps the active interval readable (not a pale
// disabled label that merges with the header background).
describe('AutoRefreshButton', () => {
  it('renders refresh button', () => {
    render(<AutoRefreshButton value={0} onChange={() => {}} onRefresh={() => {}} />);
    expect(screen.getByRole('button', { name: /Refresh/ })).toBeTruthy();
  });

  it('calls onRefresh when refresh is clicked', () => {
    const onRefresh = vi.fn();
    render(<AutoRefreshButton value={0} onChange={() => {}} onRefresh={onRefresh} />);

    fireEvent.click(screen.getByRole('button', { name: /Refresh/ }));
    expect(onRefresh).toHaveBeenCalledTimes(1);
  });

  it('renders interval label when value is set', () => {
    render(<AutoRefreshButton value={60} onChange={() => {}} onRefresh={() => {}} />);
    expect(screen.getByText('1m')).toBeTruthy();
  });

  it('renders the selected interval as a readable segment, not a disabled button', () => {
    render(<AutoRefreshButton value={60} onChange={() => {}} onRefresh={() => {}} />);

    // `disabled` gave a pale label on a pale background — the interval merged with the page background.
    expect(screen.getByText('1m').closest('button')?.hasAttribute('disabled')).toBe(false);
  });

  it('does not render interval label when value is zero', () => {
    render(<AutoRefreshButton value={0} onChange={() => {}} onRefresh={() => {}} />);
    expect(screen.queryByText('Off')).toBeNull();
  });

  it('calls onChange when an option is selected', async () => {
    const onChange = vi.fn();
    render(<AutoRefreshButton value={0} onChange={onChange} onRefresh={() => {}} />);

    fireEvent.click(screen.getByRole('button', { name: 'Open refresh options' }));
    fireEvent.click(await screen.findByText('30s'));

    expect(onChange).toHaveBeenCalledWith(30);
  });
});
