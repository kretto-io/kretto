/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, act, fireEvent } from '@testing-library/react';
import { Debug } from './Debug';

const mockGetDebugLimiter = vi.fn();
const mockGetDebugKubernetes = vi.fn();
const mockGetStatuses = vi.fn();

vi.mock('../api/client', () => ({
  apiClient: {
    getDebugLimiter: (...args: unknown[]) => mockGetDebugLimiter(...args),
    getDebugKubernetes: (...args: unknown[]) => mockGetDebugKubernetes(...args),
    getStatuses: (...args: unknown[]) => mockGetStatuses(...args),
  },
}));

function renderDebug() {
  return render(<Debug />);
}

// Debug shows the limiter and Kubernetes debug dumps in tabs and survives API errors, so the
// operator can still read what is available.
describe('Debug', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockGetDebugLimiter.mockResolvedValue('limiter data');
    mockGetDebugKubernetes.mockResolvedValue('k8s data');
    mockGetStatuses.mockResolvedValue({ components: { dispatcher: 'healthy' }, overall: 'healthy' });
  });

  it('renders limiter data in default tab', async () => {
    await act(async () => { renderDebug(); });
    await waitFor(() => {
      expect(screen.getByRole('heading', { name: 'Debug Information' })).toBeTruthy();
      expect(screen.getByText('limiter data')).toBeTruthy();
    });
  });

  it('does not crash on API error', async () => {
    mockGetDebugLimiter.mockRejectedValue(new Error('API error'));
    mockGetDebugKubernetes.mockRejectedValue(new Error('API error'));
    mockGetStatuses.mockRejectedValue(new Error('API error'));
    await act(async () => { renderDebug(); });
    await waitFor(() => {
      expect(screen.getByRole('heading', { name: 'Debug Information' })).toBeTruthy();
      expect(screen.getByText('No data')).toBeTruthy();
    });
  });

  it('shows kubernetes data after switching tab', async () => {
    await act(async () => { renderDebug(); });
    await waitFor(() => expect(screen.getByText('limiter data')).toBeTruthy());

    fireEvent.click(screen.getByText('Kubernetes State'));

    await waitFor(() => {
      expect(screen.getByText('k8s data')).toBeTruthy();
    });
  });

  // /statuses is exposed on its own Debug tab; the raw JSON must render through CodeBlock
  // instead of being dropped or shown as [object Object].
  it('shows /statuses JSON on its own tab', async () => {
    await act(async () => { renderDebug(); });
    await waitFor(() => expect(screen.getByText('limiter data')).toBeTruthy());

    fireEvent.click(screen.getByText('Statuses'));

    await waitFor(() => {
      // CodeBlock prints the /statuses response as indented JSON.
      expect(screen.getByText(/"dispatcher": "healthy"/)).toBeTruthy();
      expect(screen.getByText('GET /statuses')).toBeTruthy();
    });
  });
});
