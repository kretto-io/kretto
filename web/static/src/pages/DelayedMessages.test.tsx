/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, act, fireEvent } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { DelayedMessages } from './DelayedMessages';

const mockGetActions = vi.fn();
// Fixtures in the tests are arrays (convenient to write), while the client returns a page
// {messages,total,truncated,limit} — convert the array into a page, pass an object through as is.
const asQueuePage = (value: unknown) =>
  Array.isArray(value)
    ? { messages: value, total: value.length, truncated: false, limit: 200 }
    : value;

const mockGetQueueMessages = vi.fn();
const mockDeleteQueueMessages = vi.fn();

vi.mock('../api/client', () => ({
  apiClient: {
    getActions: (...args: unknown[]) => mockGetActions(...args),
    getQueueMessages: (...args: unknown[]) => mockGetQueueMessages(...args).then(asQueuePage),
    deleteQueueMessages: (...args: unknown[]) => mockDeleteQueueMessages(...args),
  },
}));

function renderDelayedMessages() {
  return render(
    <MemoryRouter initialEntries={['/delayed']}>
      <DelayedMessages />
    </MemoryRouter>,
  );
}

// DelayedMessages requires selecting an Action before loading the delayed queue, enables bulk
// delete only when messages exist, and shows "N of M" when the queue is longer than one page.
describe('DelayedMessages', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockGetActions.mockResolvedValue({
      items: [{ name: 'action-a', spec: {} }],
      total: 1,
      page: 1,
      page_size: 20,
    });
    mockGetQueueMessages.mockResolvedValue([]);
  });

  it('renders and loads action options', async () => {
    await act(async () => { renderDelayedMessages(); });

    await waitFor(() => {
      expect(screen.getByRole('heading', { name: 'Delayed Messages' })).toBeTruthy();
      expect(mockGetActions).toHaveBeenCalled();
    });
  });

  it('shows a hint until an action is selected', async () => {
    await act(async () => { renderDelayedMessages(); });

    await waitFor(() => {
      expect(screen.getByText('Select an action to view delayed messages')).toBeTruthy();
    });
  });

  it('requests delayed messages for the selected action', async () => {
    await act(async () => { renderDelayedMessages(); });

    await waitFor(() => expect(mockGetActions).toHaveBeenCalled());
    await waitFor(() => expect(mockGetQueueMessages).toHaveBeenCalledWith(
      'DelayJobs', undefined, expect.any(AbortSignal), 200, '',
    ));

    fireEvent.mouseDown(
      screen.getByText('Action', { selector: '.ant-select-selection-placeholder' }).closest('.ant-select-selector')!,
    );
    fireEvent.click(await screen.findByText('action-a', { selector: '.ant-select-item-option-content' }));

    await waitFor(() => {
      expect(mockGetQueueMessages).toHaveBeenLastCalledWith('DelayJobs', 'action-a', expect.any(AbortSignal), 200, '');
    });
  });

  it('disables bulk delete while the queue is empty', async () => {
    mockGetQueueMessages.mockResolvedValue([]);

    await act(async () => { renderDelayedMessages(); });

    const deleteAll = await screen.findByRole('button', { name: /Delete All/i });

    // An empty queue: the button is inactive and no confirmation opens — nothing goes to the API.
    expect(deleteAll).toBeDisabled();
    fireEvent.click(deleteAll);
    expect(mockDeleteQueueMessages).not.toHaveBeenCalled();
  });

  it('enables bulk delete when messages are loaded', async () => {
    mockGetQueueMessages.mockResolvedValue([{ id: 'msg-1', type: 'job' }]);

    await act(async () => { renderDelayedMessages(); });

    await waitFor(() => {
      expect(screen.getByRole('button', { name: /Delete All/i })).toBeEnabled();
    });

    // The message type is a categorical value: a neutral chip without a preset colour.
    expect(screen.getByText('job').className).not.toMatch(/ant-tag-(blue|success|error|green|red|gold)/);
  });
  it('shows "N of M" on the page when the queue is longer than a page', async () => {
    mockGetQueueMessages.mockResolvedValue({
      messages: [{ id: 'msg-1', type: 'job' }],
      total: 900,
      truncated: true,
      limit: 200,
      next_cursor: 'cur-200',
    });

    await act(async () => { renderDelayedMessages(); });

    expect(await screen.findByText('Showing 1 of 900 messages (page 1)')).toBeTruthy();
  });
});
