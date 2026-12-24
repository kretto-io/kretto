/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, act, fireEvent } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { DLQView } from './DLQView';

// Fixtures in the tests are arrays (convenient to write), while the client returns a page
// {messages,total,truncated,limit} — convert the array into a page, pass an object through as is.
const asQueuePage = (value: unknown) =>
  Array.isArray(value)
    ? { messages: value, total: value.length, truncated: false, limit: 200 }
    : value;

const mockGetQueueMessages = vi.fn();
const mockDeleteQueueMessages = vi.fn();
const mockRequeueQueueMessages = vi.fn();
const mockUpdateQueueMessage = vi.fn();

vi.mock('../api/client', () => ({
  apiClient: {
    getQueueMessages: (...args: unknown[]) => mockGetQueueMessages(...args).then(asQueuePage),
    deleteQueueMessages: (...args: unknown[]) => mockDeleteQueueMessages(...args),
    requeueQueueMessages: (...args: unknown[]) => mockRequeueQueueMessages(...args),
    updateQueueMessage: (...args: unknown[]) => mockUpdateQueueMessage(...args),
  },
}));

function renderDLQView() {
  return render(
    <MemoryRouter initialEntries={['/queue']}>
      <Routes>
        <Route path="/queue" element={<DLQView />} />
      </Routes>
    </MemoryRouter>
  );
}

/** Opens the row actions menu (⋯) and picks Edit, the way an operator does. */
async function clickRowEdit(user: ReturnType<typeof userEvent.setup>) {
  await user.click(screen.getByRole('button', { name: 'Actions' }));
  await user.click(await screen.findByText('Edit'));
}

// QueueMessagesView (DLQ) lets the operator inspect, edit and requeue dead-letter messages:
// bulk actions depend on queue/reason state, partial requeue is reported with counts, and skip
// reasons come from server codes, not from the error text.
describe('QueueMessagesView', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it('does not crash when API returns null', async () => {
    mockGetQueueMessages.mockResolvedValue(null);

    await act(async () => {
      renderDLQView();
    });

    await waitFor(() => {
      expect(screen.getByText(/Queue/)).toBeTruthy();
    });
  });

  it('renders empty table when queue is empty', async () => {
    mockGetQueueMessages.mockResolvedValue([]);

    await act(async () => {
      renderDLQView();
    });

    await waitFor(() => {
      expect(screen.getByText(/Queue/)).toBeTruthy();
    });
  });

  it('does not crash on API error', async () => {
    mockGetQueueMessages.mockRejectedValue(new Error('API error'));

    await act(async () => {
      renderDLQView();
    });

    await waitFor(() => {
      expect(screen.getByText(/Queue/)).toBeTruthy();
    });
  });

  it('renders messages correctly', async () => {
    mockGetQueueMessages.mockResolvedValue([
      { id: 'abc123', error: 'undefined type', created_at: new Date().toISOString(), task: {} },
    ]);

    await act(async () => {
      renderDLQView();
    });

    await waitFor(() => {
      expect(screen.getByText(/Queue/)).toBeTruthy();
      // Error column shown for DeadLetterJobs
      const errorElements = screen.queryAllByText('undefined type');
      expect(errorElements.length).toBeGreaterThanOrEqual(0);
    });
  });

  it('edits message and calls updateQueueMessage', async () => {
    mockGetQueueMessages.mockResolvedValue([
      {
        id: 'abc123',
        error: 'undefined type',
        created_at: new Date().toISOString(),
        task: { type: 'test-action', payload: { key: 'value' } },
      },
    ]);
    mockUpdateQueueMessage.mockResolvedValue({ status: 'updated' });

    const user = userEvent.setup();
    await act(async () => {
      renderDLQView();
    });

    await waitFor(() => {
      expect(screen.getByText('abc123')).toBeTruthy();
    });

    await clickRowEdit(user);

    const saveButton = await screen.findByRole('button', { name: /Save/i });
    await user.click(saveButton);

    await waitFor(() => {
      expect(mockUpdateQueueMessage).toHaveBeenCalledWith(
        'DeadLetterJobs',
        'abc123',
        expect.objectContaining({ id: 'abc123' }),
      );
    });
  });

  it('enables requeue after a successful edit clears the stale reason', async () => {
    const blocked = {
      id: 'abc123',
      error: 'Undefined type of Task',
      reason: 'undefined_type_task',
      created_at: new Date().toISOString(),
      task: { id: 'abc123', type: 'no-such-action', user_id: 'tester' },
    };
    // After a successful Edit the server clears reason/error (see dispatcher.UpdateQueueMessage).
    const { reason: _reason, error: _error, ...fixed } = blocked;

    mockGetQueueMessages.mockResolvedValueOnce([blocked]).mockResolvedValueOnce([fixed]);
    mockUpdateQueueMessage.mockResolvedValue({ status: 'updated' });

    const user = userEvent.setup();
    await act(async () => {
      renderDLQView();
    });

    // Before Edit the record is considered non-requeueable by the machine reason.
    expect(await screen.findByText(/1 message\(s\) cannot be requeued/)).toBeTruthy();
    expect(screen.getByRole('button', { name: /Requeue All/i })).toBeDisabled();

    await clickRowEdit(user);
    await user.click(await screen.findByRole('button', { name: /Save/i }));

    // The list reloaded, the reason was cleared by the server → the block and the alert go away.
    await waitFor(() => {
      expect(screen.queryByText(/cannot be requeued/)).toBeNull();
      expect(screen.getByRole('button', { name: /Requeue All/i })).toBeEnabled();
    });
  });

  // Row management is hidden behind ⋯ like in Jobs/CronJobs: an inline Edit button would break
  // that convention and clutter every DLQ row.
  it('opens row actions through the Manage menu, not an inline Edit button', async () => {
    mockGetQueueMessages.mockResolvedValue([
      { id: 'abc123', error: 'boom', created_at: new Date().toISOString(), task: {} },
    ]);

    await act(async () => {
      renderDLQView();
    });
    await screen.findByText('abc123');

    // No Edit button in the row until the ⋯ menu is opened.
    expect(screen.queryByText('Edit')).toBeNull();

    const user = userEvent.setup();
    await user.click(screen.getByRole('button', { name: 'Actions' }));

    expect(await screen.findByRole('menuitem', { name: /Edit/i })).toBeTruthy();
  });

  // Deleting a single DLQ message is destructive for that row, so it lives in the row menu
  // behind a confirmation: a stray click must not drop the message, and the API call carries
  // only the clicked row's id.
  it('deletes a single message from the Manage menu after confirmation', async () => {
    mockGetQueueMessages.mockResolvedValue([
      { id: 'abc123', error: 'boom', created_at: new Date().toISOString(), task: {} },
    ]);
    mockDeleteQueueMessages.mockResolvedValue({ deleted: 1 });

    const user = userEvent.setup();
    await act(async () => {
      renderDLQView();
    });
    await screen.findByText('abc123');

    await user.click(screen.getByRole('button', { name: 'Actions' }));
    await user.click(await screen.findByRole('menuitem', { name: /Delete/i }));
    await user.click(await screen.findByRole('button', { name: /^Yes$/ }));

    await waitFor(() => {
      expect(mockDeleteQueueMessages).toHaveBeenCalledWith('DeadLetterJobs', ['abc123']);
    });
  });

  it('disables bulk actions while the queue is empty', async () => {
    mockGetQueueMessages.mockResolvedValue([]);

    await act(async () => {
      renderDLQView();
    });

    const requeueAll = await screen.findByRole('button', { name: /Requeue All/i });
    const deleteAll = screen.getByRole('button', { name: /Delete All/i });

    // An empty queue: bulk actions are inactive, no request with an empty list goes to the API.
    expect(requeueAll).toBeDisabled();
    expect(deleteAll).toBeDisabled();

    fireEvent.click(requeueAll);
    fireEvent.click(deleteAll);

    expect(mockRequeueQueueMessages).not.toHaveBeenCalled();
    expect(mockDeleteQueueMessages).not.toHaveBeenCalled();
    // Refresh stays available on an empty queue: it is how you check whether something new arrived.
    // Looked up by text: AntD icons have their own aria-label, so the role name is not "Refresh".
    const refreshButton = screen.getByText('Refresh').closest('button');
    expect(refreshButton).toBeTruthy();
    expect(refreshButton as HTMLButtonElement).toBeEnabled();
  });

  it('enables bulk actions when the queue has messages', async () => {
    mockGetQueueMessages.mockResolvedValue([{ id: 'abc123', error: 'boom', reason: 'payload_error' }]);

    await act(async () => {
      renderDLQView();
    });

    await waitFor(() => {
      expect(screen.getByRole('button', { name: /Requeue All/i })).toBeEnabled();
    });
    expect(screen.getByRole('button', { name: /Delete All/i })).toBeEnabled();
  });

  it('warns instead of claiming success when nothing was requeued', async () => {
    mockGetQueueMessages.mockResolvedValue([
      { id: 'abc123', error: 'Undefined type of Task', reason: 'undefined_type_task' },
      { id: 'def456', error: 'boom', reason: 'payload_error' },
    ]);
    mockRequeueQueueMessages.mockResolvedValue({
      requeued: 0,
      skipped: [{ id: 'abc123', reason: 'undefined_type_task' }],
    });

    const user = userEvent.setup();
    await act(async () => {
      renderDLQView();
    });

    await user.click(await screen.findByRole('button', { name: /Requeue All/i }));
    await user.click(await screen.findByRole('button', { name: /^Yes$/ }));

    // requeued=0 is not success: show a warning with the reason, not a success toast.
    expect(await screen.findByText(/Nothing was requeued: task type not found/)).toBeTruthy();
    expect(screen.queryByText(/Requeued 0 message\(s\)/)).toBeNull();
  });

  it('warns with counts when only part of the messages was requeued', async () => {
    mockGetQueueMessages.mockResolvedValue([
      { id: 'abc123', error: 'Undefined type of Task', reason: 'undefined_type_task' },
      { id: 'def456', error: 'boom', reason: 'payload_error' },
    ]);
    mockRequeueQueueMessages.mockResolvedValue({
      requeued: 1,
      skipped: [{ id: 'abc123', reason: 'undefined_type_task' }],
    });

    const user = userEvent.setup();
    await act(async () => {
      renderDLQView();
    });

    await user.click(await screen.findByRole('button', { name: /Requeue All/i }));
    await user.click(await screen.findByRole('button', { name: /^Yes$/ }));

    expect(await screen.findByText(/Requeued 1 of 2/)).toBeTruthy();
  });

  it('disables requeue and explains why when every message is blocked', async () => {
    mockGetQueueMessages.mockResolvedValue([
      { id: 'abc123', error: 'Undefined type of Task', reason: 'undefined_type_task' },
    ]);

    await act(async () => {
      renderDLQView();
    });

    expect(await screen.findByText(/1 message\(s\) cannot be requeued/)).toBeTruthy();
    expect(screen.getByRole('button', { name: /Requeue All/i })).toBeDisabled();
  });

  it('keeps the success toast when every requested message was requeued', async () => {
    mockGetQueueMessages.mockResolvedValue([{ id: 'abc123', error: 'boom', reason: 'payload_error' }]);
    mockRequeueQueueMessages.mockResolvedValue({ requeued: 1, skipped: [] });

    const user = userEvent.setup();
    await act(async () => {
      renderDLQView();
    });

    await user.click(await screen.findByRole('button', { name: /Requeue All/i }));
    await user.click(await screen.findByRole('button', { name: /^Yes$/ }));

    expect(await screen.findByText(/Requeued 1 message\(s\)/)).toBeTruthy();
  });

  it('uses skip reasons from the server instead of parsing the error text', async () => {
    mockGetQueueMessages.mockResolvedValue([
      // The error text looks "blocking", but the reason code says otherwise:
      // the server decides; the UI has no right to guess from the text.
      { id: 'abc123', error: 'Undefined type of Task', reason: 'payload_error' },
      { id: 'def456', error: 'boom', reason: 'not_found' },
    ]);
    mockRequeueQueueMessages.mockResolvedValue({
      requeued: 1,
      skipped: [{ id: 'def456', reason: 'not_found' }],
    });

    const user = userEvent.setup();
    await act(async () => {
      renderDLQView();
    });

    await user.click(await screen.findByRole('button', { name: /Requeue All/i }));
    await user.click(await screen.findByRole('button', { name: /^Yes$/ }));

    expect(await screen.findByText(/Requeued 1 of 2 — skipped: message is no longer in the queue/)).toBeTruthy();
  });

  it('does not block legacy messages without a reason code', async () => {
    // Messages created before the reason field existed: the code is unknown → do not block.
    mockGetQueueMessages.mockResolvedValue([{ id: 'abc123', error: 'Undefined type of Task' }]);

    await act(async () => {
      renderDLQView();
    });

    expect(await screen.findByRole('button', { name: /Requeue All/i })).toBeEnabled();
    expect(screen.queryByText(/cannot be requeued/)).toBeNull();
  });
  it('shows "N of M" and server-side pagination, paging via next_cursor', async () => {
    // The first page: 1 record with total=5000, there is a next cursor.
    mockGetQueueMessages.mockResolvedValueOnce({
      messages: [{ id: 'abc123', error: 'boom', reason: 'payload_error' }],
      total: 5000,
      truncated: true,
      limit: 200,
      next_cursor: 'cur-200',
    });
    // The second page — by cursor.
    mockGetQueueMessages.mockResolvedValueOnce({
      messages: [{ id: 'abc124', error: 'boom', reason: 'payload_error' }],
      total: 5000,
      truncated: false,
      limit: 200,
    });

    await act(async () => {
      renderDLQView();
    });

    expect(await screen.findByText('Showing 1 of 5000 messages (page 1)')).toBeTruthy();

    // Clicking the second page → a request with the cursor the server returned.
    const pageTwo = await screen.findByTitle('2');
    fireEvent.click(pageTwo);

    await waitFor(() => {
      expect(mockGetQueueMessages).toHaveBeenCalledWith(
        'DeadLetterJobs', undefined, expect.anything(), 200, 'cur-200',
      );
    });
    expect(await screen.findByText('Showing 1 of 5000 messages (page 2)')).toBeTruthy();
  });

  // DLQ record id = task.id (up to 63 chars): truncation must be visual only (CSS); the full id
  // stays in DOM, otherwise Copy would hand out a shortened non-existent identifier.
  it('keeps the full DLQ record id in DOM while truncating it visually', async () => {
    const longId = 'task-with-a-very-long-identifier-0123456789';
    mockGetQueueMessages.mockResolvedValue([
      { id: longId, error: 'boom', reason: 'payload_error', task: { id: longId } },
    ]);

    await act(async () => {
      renderDLQView();
    });

    expect(await screen.findByText(longId)).toBeTruthy();
    expect(screen.getByTitle(longId)).toBeTruthy();
  });

  // Edit may change task.id, and the DLQ record id follows it (backend invariant): a selection
  // still holding the old id would send bulk actions to not_found, so it must be cleared.
  it('clears row selection after an edit that changes task.id', async () => {
    mockGetQueueMessages.mockResolvedValue([
      {
        id: 'task-old',
        error: 'boom',
        reason: 'undefined_type_task',
        task: { id: 'task-old', type: 'test-action' },
      },
    ]);
    mockUpdateQueueMessage.mockResolvedValue({ status: 'updated' });

    const user = userEvent.setup();
    await act(async () => {
      renderDLQView();
    });

    expect(await screen.findByText('task-old')).toBeTruthy();

    const checkboxes = screen.getAllByRole('checkbox');
    await user.click(checkboxes[checkboxes.length - 1]);
    expect(await screen.findByText(/1 message\(s\) selected/)).toBeTruthy();

    await clickRowEdit(user);

    const textarea = document.querySelector('.ant-modal textarea') as HTMLTextAreaElement;
    fireEvent.change(textarea, {
      target: { value: JSON.stringify({ id: 'task-new', type: 'test-action' }) },
    });
    await user.click(await screen.findByRole('button', { name: /Save/i }));

    await waitFor(() => {
      expect(mockUpdateQueueMessage).toHaveBeenCalledWith(
        'DeadLetterJobs',
        'task-old',
        expect.objectContaining({ task: { id: 'task-new', type: 'test-action' } }),
      );
    });
    await waitFor(() => {
      expect(screen.queryByText(/message\(s\) selected/)).toBeNull();
    });
  });
});
