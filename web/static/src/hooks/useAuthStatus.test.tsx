/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach } from 'vitest';
import { renderHook, waitFor } from '@testing-library/react';
import { useAuthStatus } from './useAuthStatus';

const mockGetAuthStatus = vi.fn();

vi.mock('../api/client', () => ({
  apiClient: {
    getAuthStatus: (...args: unknown[]) => mockGetAuthStatus(...args),
  },
}));

// useAuthStatus exposes the server auth state as unknown until it answers, so the shell never
// treats a failed request as "auth disabled" and opens the UI anonymously.
describe('useAuthStatus', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it('is unknown until the server answers, then returns the status', async () => {
    mockGetAuthStatus.mockResolvedValue({ enabled: false, authenticated: true });

    const { result } = renderHook(() => useAuthStatus());

    // Until the response — "unknown": the shell does not show Logout until auth is confirmed.
    expect(result.current).toBeNull();

    await waitFor(() => {
      expect(result.current).toEqual({ enabled: false, authenticated: true });
    });
  });

  it('stays unknown when the status request fails', async () => {
    mockGetAuthStatus.mockRejectedValue(new Error('network'));

    const { result } = renderHook(() => useAuthStatus());

    await waitFor(() => {
      expect(mockGetAuthStatus).toHaveBeenCalled();
    });

    // An error does not turn on an extra button: "unknown" → Logout hidden.
    expect(result.current).toBeNull();
  });
});
