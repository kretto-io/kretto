/// <reference types="vitest" />

import { describe, it, expect, vi, afterEach } from 'vitest';
import { act } from 'react';
import { message } from 'antd';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import {
  ERROR_TOAST_DURATION_SECONDS,
  SUCCESS_TOAST_DURATION_SECONDS,
  showErrorToast,
  showSuccessToast,
} from './toast';

/**
 * Toast helpers render page errors and action results: both must stay longer than antd's 3 s
 * (an operator needs to read a Redis outage or a "Deleted 1 message(s)" confirmation), and the
 * close button must dismiss only its own toast — a plain message.destroy() would also wipe the
 * neighbouring toast.
 *
 * Toast DOM removal is not asserted: in jsdom antd's css-motion never finishes the leave
 * animation and the notice node stays in the document until cleaned manually. The contract is
 * checked through API calls: message.open with the longer duration and message.destroy(key).
 */
describe('toast helpers', () => {
  afterEach(async () => {
    vi.restoreAllMocks();
    await act(async () => {
      message.destroy();
    });
    document.querySelectorAll('.ant-message-notice').forEach((node) => node.remove());
  });

  it('opens a longer-lived error toast whose close button destroys only that toast', async () => {
    const openSpy = vi.spyOn(message, 'open');
    const destroySpy = vi.spyOn(message, 'destroy').mockImplementation(() => {});

    act(() => {
      showErrorToast('Failed to load: Redis is unavailable');
    });

    await waitFor(() => {
      expect(screen.getByText('Failed to load: Redis is unavailable')).toBeTruthy();
    });

    const config = openSpy.mock.calls[0]?.[0];
    expect(config?.duration).toBe(ERROR_TOAST_DURATION_SECONDS);
    expect(config?.duration).toBeGreaterThan(3);
    expect(config?.key).toBeTruthy();

    fireEvent.click(screen.getByRole('button', { name: 'Close' }));

    expect(destroySpy).toHaveBeenCalledWith(config?.key);
  });

  it('keeps a success toast longer than the default and closes only that toast', async () => {
    const openSpy = vi.spyOn(message, 'open');
    const destroySpy = vi.spyOn(message, 'destroy').mockImplementation(() => {});

    act(() => {
      showSuccessToast('Deleted 1 message(s)');
    });

    await waitFor(() => {
      expect(screen.getByText('Deleted 1 message(s)')).toBeTruthy();
    });

    const config = openSpy.mock.calls[0]?.[0];
    expect(config?.type).toBe('success');
    expect(config?.duration).toBe(SUCCESS_TOAST_DURATION_SECONDS);
    expect(config?.duration).toBeGreaterThan(3);
    expect(config?.key).toBeTruthy();

    fireEvent.click(screen.getByRole('button', { name: 'Close' }));

    expect(destroySpy).toHaveBeenCalledWith(config?.key);
  });
});
