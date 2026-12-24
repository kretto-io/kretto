/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { render, screen, fireEvent, act } from '@testing-library/react';
import { CopyableId } from './CopyableId';

const originalClipboard = navigator.clipboard;

const writeText = vi.fn<(text: string) => Promise<void>>();

beforeEach(() => {
  writeText.mockReset();
  writeText.mockResolvedValue(undefined);

  // Clipboard API is the modern copy path; jsdom has none, so stub it with a spy.
  Object.defineProperty(navigator, 'clipboard', {
    value: { writeText },
    configurable: true,
  });
});

afterEach(() => {
  Object.defineProperty(navigator, 'clipboard', {
    value: originalClipboard,
    configurable: true,
  });
});

/**
 * CopyableId is the ID cell in queue tables. Copy must hand the operator the full id (even when
 * the cell truncates it visually), and the text and copy control must stay in one `.app-copy-id`
 * wrapper — the flex layout in global.css relies on that structure to keep the button on the
 * same row as the ID.
 */
describe('CopyableId', () => {
  it('copies the full id through the Clipboard API, not a truncated fragment', async () => {
    const longId = 'task-0123456789abcdef0123456789abcdef0123456789abcdef01234567';

    render(<CopyableId id={longId} />);

    expect(screen.getByText(longId)).toBeTruthy();

    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Copy' }));
    });

    expect(writeText).toHaveBeenCalledWith(longId);
    // A successful copy is confirmed by the check icon and the button label change.
    expect(screen.getByRole('button', { name: 'Copied' })).toBeTruthy();
  });

  it('keeps the id text and the copy control inside the app-copy-id wrapper', () => {
    render(<CopyableId id="task-1" />);

    const wrapper = document.querySelector('.app-copy-id');
    expect(wrapper).toBeTruthy();
    expect(wrapper?.querySelector('code')?.textContent).toBe('task-1');
    expect(wrapper?.querySelector('.app-copy-id__copy')).toBeTruthy();
  });

  // Clipboard access can be denied (insecure context, browser permission): the button must not
  // confirm a copy that never happened, otherwise the operator pastes an empty buffer.
  it('does not report success when the clipboard is unavailable', async () => {
    writeText.mockRejectedValue(new Error('clipboard denied'));

    render(<CopyableId id="task-1" />);

    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Copy' }));
    });

    expect(screen.getByRole('button', { name: 'Copy' })).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Copied' })).toBeNull();
  });

  it('shows a dash when the id is missing', () => {
    render(<CopyableId id={undefined} />);

    expect(screen.getByText('-')).toBeTruthy();
  });
});

