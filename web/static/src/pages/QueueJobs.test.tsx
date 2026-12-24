/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, act, fireEvent } from '@testing-library/react';
import { QueueJobs } from './QueueJobs';

// Fixtures in the tests are arrays (convenient to write), while the client returns a page
// {messages,total,truncated,limit} — convert the array into a page, pass an object through as is.
const asQueuePage = (value: unknown) =>
  Array.isArray(value)
    ? { messages: value, total: value.length, truncated: false, limit: 200 }
    : value;

const mockGetQueueMessages = vi.fn();

vi.mock('../api/client', () => ({
  apiClient: {
    getQueueMessages: (...args: unknown[]) => mockGetQueueMessages(...args).then(asQueuePage),
  },
}));

function renderQueueJobs() {
  return render(<QueueJobs />);
}

// QueueJobs shows the main queue read-only: messages as id and neutral type chip, client-side
// filter by id/type, "N of M" paging hint, and no deletion of main-queue messages.
describe('QueueJobs', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockGetQueueMessages.mockResolvedValue([]);
  });

  it('loads the main queue messages', async () => {
    await act(async () => { renderQueueJobs(); });

    await waitFor(() => {
      expect(screen.getByRole('heading', { name: 'Queue Jobs' })).toBeTruthy();
      expect(mockGetQueueMessages).toHaveBeenCalledWith(
        'QueueJobs', undefined, expect.any(AbortSignal), 200, '',
      );
    });
  });

  it('renders queued messages as id and neutral type chip', async () => {
    mockGetQueueMessages.mockResolvedValue([{ id: 'task-1', type: 'job' }]);

    await act(async () => { renderQueueJobs(); });

    expect(await screen.findByText('task-1')).toBeTruthy();
    // The message type is a categorical value: a neutral chip without a preset colour.
    expect(screen.getByText('job').className).not.toMatch(/ant-tag-(blue|success|error|green|red|gold)/);
  });

  // The message payload carries user_id and source (contracts.JobTask); without these columns an
  // operator cannot tell whose task is stuck or which entry point produced it.
  it('renders user_id and source columns from the message payload', async () => {
    mockGetQueueMessages.mockResolvedValue([
      { id: 'task-1', type: 'job', user_id: 'user-42', source: 'api' },
      { id: 'task-2', type: 'job' },
    ]);

    await act(async () => { renderQueueJobs(); });

    expect(await screen.findByText('User ID')).toBeTruthy();
    expect(screen.getByText('Source')).toBeTruthy();
    expect(screen.getByText('user-42')).toBeTruthy();

    // source is categorical (api/manual/…): a neutral chip, like type.
    expect(screen.getByText('api').className).not.toMatch(/ant-tag-(blue|success|error|green|red|gold)/);
    // A message without user_id/source renders dashes, not an empty chip or "undefined".
    expect(screen.getAllByText('-')).toHaveLength(2);
  });

  // The column order is the operator's scan path in the read-only queue table: the message type
  // identifies a task before its owner does. Swapping Type and User ID silently changes what is
  // read first on every row, so the header order is part of the page contract.
  it('shows the type column before the user id column', async () => {
    mockGetQueueMessages.mockResolvedValue([
      { id: 'task-1', type: 'job', user_id: 'user-42', source: 'api' },
    ]);

    await act(async () => { renderQueueJobs(); });
    await screen.findByText('task-1');

    // The expandable row adds an untitled leading header cell, hence filter(Boolean).
    const headers = screen
      .getAllByRole('columnheader')
      .map((th) => th.textContent)
      .filter(Boolean);

    expect(headers).toEqual(['ID', 'Type', 'User ID', 'Source']);
  });

  it('does not offer deletion of main queue messages', async () => {
    mockGetQueueMessages.mockResolvedValue([{ id: 'task-1', type: 'job' }]);

    await act(async () => { renderQueueJobs(); });

    await screen.findByText('task-1');
    // Deleting from the main queue is a lost task: the screen only reads the queue.
    expect(screen.queryByRole('button', { name: /Delete/i })).toBeNull();
    expect(screen.queryByRole('button', { name: /Requeue/i })).toBeNull();
  });

  it('filters messages by id or type', async () => {
    mockGetQueueMessages.mockResolvedValue([
      { id: 'task-1', type: 'image-scan' },
      { id: 'task-2', type: 'report-build' },
    ]);

    await act(async () => { renderQueueJobs(); });
    await screen.findByText('image-scan');

    fireEvent.change(screen.getByPlaceholderText('Search...'), { target: { value: 'report' } });

    expect(screen.queryByText('image-scan')).toBeNull();
    expect(screen.getByText('report-build')).toBeTruthy();
  });

  it('shows «N of M» on a page when the queue is longer than one page', async () => {
    mockGetQueueMessages.mockResolvedValue({
      messages: [{ id: 'task-1', type: 'job' }],
      total: 900,
      truncated: true,
      limit: 200,
      next_cursor: 'cur-200',
    });

    await act(async () => { renderQueueJobs(); });

    expect(await screen.findByText('Showing 1 of 900 messages (page 1)')).toBeTruthy();
  });
});
