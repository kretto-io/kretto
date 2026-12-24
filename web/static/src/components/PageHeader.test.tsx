/// <reference types="vitest" />

import { describe, it, expect } from 'vitest';
import { render, screen } from '@testing-library/react';
import { Button } from 'antd';
import { PageHeader } from './PageHeader';

// PageHeader renders the page title, subtitle and action strip; the tests pin which optional
// parts appear and that the header publishes nothing outside itself (the interval indicator
// lives in the pages, not in the shared header).
describe('PageHeader', () => {
  it('renders title and subtitle', () => {
    render(<PageHeader title="Jobs" subtitle="128 records · newest first" />);

    expect(screen.getByText('Jobs')).toBeTruthy();
    expect(screen.getByText('128 records · newest first')).toBeTruthy();
  });

  it('renders actions passed as extra', () => {
    render(<PageHeader title="Jobs" extra={<Button>Refresh</Button>} />);

    expect(screen.getByRole('button', { name: 'Refresh' })).toBeTruthy();
  });

  it('keeps the action strip from shrinking into per-character wrapping', () => {
    const { container } = render(<PageHeader title="Jobs" extra={<Button>Refresh</Button>} />);

    // `.app-page-actions` (global.css): items do not shrink but wrap whole.
    expect(container.querySelector('.app-page-actions')?.className).toContain('ant-space');
  });

  it('omits optional parts when they are not passed', () => {
    const { container } = render(<PageHeader title="Dashboard" />);

    expect(screen.getByText('Dashboard')).toBeTruthy();
    expect(container.querySelectorAll('button')).toHaveLength(0);
  });

  it('omits the action strip when extra is not passed', () => {
    const { container } = render(<PageHeader title="Jobs" />);

    // No actions passed — the strip is not rendered at all (not even an empty container).
    expect(container.querySelector('.app-page-actions')).toBeNull();
  });
});
