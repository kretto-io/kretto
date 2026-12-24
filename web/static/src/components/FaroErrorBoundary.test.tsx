/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import { FaroErrorBoundary } from './FaroErrorBoundary';

const mockPushError = vi.fn();

// The SDK is loaded by a dynamic import at error time — the mock covers that path.
vi.mock('@grafana/faro-web-sdk', () => ({
  faro: { api: { pushError: (...args: unknown[]) => mockPushError(...args) } },
}));

function Broken(): never {
  throw new Error('boom');
}

// FaroErrorBoundary localises a render failure to its subtree: the broken part is hidden
// instead of blanking the page, and the error is reported to Faro for diagnosis.
describe('FaroErrorBoundary', () => {
  let consoleError: ReturnType<typeof vi.spyOn>;

  beforeEach(() => {
    vi.clearAllMocks();
    // React prints a caught error to stderr — that is noise in a test.
    consoleError = vi.spyOn(console, 'error').mockImplementation(() => {});
  });

  afterEach(() => {
    consoleError.mockRestore();
  });

  it('renders children when there is no error', () => {
    render(<FaroErrorBoundary><div>content</div></FaroErrorBoundary>);

    expect(screen.getByText('content')).toBeTruthy();
    expect(mockPushError).not.toHaveBeenCalled();
  });

  it('hides the broken subtree and reports the error to Faro', async () => {
    render(<FaroErrorBoundary><Broken /></FaroErrorBoundary>);

    // The previous behaviour of the SDK component without a fallback: null is rendered on error.
    expect(screen.queryByText('content')).toBeNull();

    await vi.waitFor(() => expect(mockPushError).toHaveBeenCalledTimes(1));

    const reported = mockPushError.mock.calls[0][0] as Error;
    expect(reported.name).toContain('React ErrorBoundary');
    expect(reported.message).toBe('boom');
  });
});
