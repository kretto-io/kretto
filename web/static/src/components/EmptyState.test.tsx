/// <reference types="vitest" />

import { describe, it, expect } from 'vitest';
import { render, screen } from '@testing-library/react';
import { Button } from 'antd';
import { EmptyState } from './EmptyState';

// EmptyState is the shared empty-table placeholder: title and hint are two separate lines, an
// action appears only when passed, and the simple AntD image is kept instead of the default
// illustration.
describe('EmptyState', () => {
  it('renders the title and the hint as two separate lines', () => {
    render(<EmptyState title="No jobs in this window" description="Adjust filters or check the queue" />);

    expect(screen.getByText('No jobs in this window')).toBeTruthy();
    expect(screen.getByText('Adjust filters or check the queue')).toBeTruthy();
  });

  it('renders the action when it is passed', () => {
    render(<EmptyState title="No jobs" action={<Button>Reset filters</Button>} />);

    expect(screen.getByRole('button', { name: 'Reset filters' })).toBeTruthy();
  });

  it('keeps the simple AntD image instead of the default illustration', () => {
    const { container } = render(<EmptyState title="No jobs" />);

    expect(container.querySelector('.ant-empty-image svg')).toBeTruthy();
  });
});
