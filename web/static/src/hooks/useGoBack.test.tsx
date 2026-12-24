/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach } from 'vitest';
import { renderHook } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import type { ReactNode } from 'react';
import { useGoBack } from './useGoBack';

const mockNavigate = vi.fn();
vi.mock('react-router-dom', async () => {
  const actual = await vi.importActual('react-router-dom');
  return {
    ...actual,
    useNavigate: () => mockNavigate,
  };
});

function makeWrapper(entries: string[], index?: number) {
  return function Wrapper({ children }: { children: ReactNode }) {
    return (
      <MemoryRouter initialEntries={entries} initialIndex={index}>
        {children}
      </MemoryRouter>
    );
  };
}

// useGoBack returns to the previous page when there is history and otherwise to the list path,
// so a deep-linked detail screen never strands the user.
describe('useGoBack', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it('navigates back when there is history', () => {
    const { result } = renderHook(() => useGoBack('/jobs'), {
      wrapper: makeWrapper(['/jobs', '/jobs/job-1'], 1),
    });

    result.current();

    expect(mockNavigate).toHaveBeenCalledWith(-1);
  });

  it('falls back to the list path when there is no history', () => {
    const { result } = renderHook(() => useGoBack('/jobs'), {
      wrapper: makeWrapper(['/jobs/job-1']),
    });

    result.current();

    expect(mockNavigate).toHaveBeenCalledWith('/jobs');
  });
});
