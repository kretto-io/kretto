/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, act, fireEvent, within } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { ActionExecutions, STATE_OPTIONS } from './ActionExecutions';

const mockGetActionExecutions = vi.fn();
const mockGetActions = vi.fn();

vi.mock('../api/client', () => ({
  apiClient: {
    getActionExecutions: (...args: unknown[]) => mockGetActionExecutions(...args),
    getActions: (...args: unknown[]) => mockGetActions(...args),
  },
}));

function renderActionExecutions(search = '') {
  return render(
    <MemoryRouter initialEntries={[`/action-executions${search}`]}>
      <Routes>
        <Route path="/action-executions" element={<ActionExecutions />} />
        <Route path="/action-executions/:id" element={<div>Execution detail page</div>} />
      </Routes>
    </MemoryRouter>
  );
}

const emptyPage = { items: [], total: 0, page: 1, page_size: 20 };

// ActionExecutions lists executions with server-side filters (action, job, outcome, delivery),
// URL-driven filter state, paging, row navigation and links to Action and Job.
describe('ActionExecutions', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    // usePageSize stores the page size in sessionStorage (in jsdom it is shared per file).
    sessionStorage.clear();
    mockGetActions.mockResolvedValue(emptyPage);
    mockGetActionExecutions.mockResolvedValue(emptyPage);
  });

  it('renders loading state initially', async () => {
    mockGetActionExecutions.mockResolvedValue(emptyPage);
    await act(async () => { renderActionExecutions(); });
    await waitFor(() => {
      expect(screen.getByRole('heading', { name: 'Action Executions' })).toBeTruthy();
    });
  });

  it('does not crash on API error', async () => {
    mockGetActionExecutions.mockRejectedValue(new Error('API error'));
    await act(async () => { renderActionExecutions(); });
    await waitFor(() => {
      expect(screen.getByRole('heading', { name: 'Action Executions' })).toBeTruthy();
    });
  });

  it('reloads the list when the page size changes', async () => {
    mockGetActionExecutions.mockResolvedValue({
      items: [{ name: 'exec-1', action: 'test', job_name: 'job-1', state: 'Succeeded' }],
      total: 100,
      page: 1,
      page_size: 20,
    });

    await act(async () => { renderActionExecutions(); });
    await waitFor(() => expect(screen.getByText('exec-1')).toBeTruthy());

    // changing the page size must re-fetch the data.
    fireEvent.mouseDown(document.querySelector('.ant-pagination-options .ant-select-selector')!);
    fireEvent.click(await screen.findByText('50 / page'));

    await waitFor(() => {
      expect(mockGetActionExecutions).toHaveBeenLastCalledWith(
        expect.objectContaining({ page: 1, page_size: 50 }),
        expect.anything(),
      );
    });
  });

  it('does not crash when execution has no name/action', async () => {
    mockGetActionExecutions.mockResolvedValue({
      items: [{ state: 'Succeeded', job_name: 'job-1' }],
      total: 1,
      page: 1,
      page_size: 20,
    });
    await act(async () => { renderActionExecutions(); });
    await waitFor(() => {
      expect(screen.getByRole('heading', { name: 'Action Executions' })).toBeTruthy();
    });
  });

  it('renders executions list', async () => {
    mockGetActionExecutions.mockResolvedValue({
      items: [
        {
          name: 'exec-1',
          action: 'test-action',
          job_name: 'job-1',
          state: 'Succeeded',
          attempts: 1,
        },
        {
          name: 'exec-2',
          action: 'test-action',
          job_name: 'job-2',
          state: 'Failed',
          attempts: 2,
        },
      ],
      total: 2,
      page: 1,
      page_size: 20,
    });
    await act(async () => { renderActionExecutions(); });
    await waitFor(() => {
      expect(screen.getByText('exec-1')).toBeTruthy();
      expect(screen.getByText('exec-2')).toBeTruthy();
    });
  });

  // The row links point to the related Action and to the execution itself. Job Name is no longer
  // a column: an ActionExecution name is the Job name, so that link duplicated the Name cell.
  it('renders Action and Name as links', async () => {
    mockGetActionExecutions.mockResolvedValue({
      items: [
        { name: 'exec-1', action: 'test-action', job_name: 'job-1', state: 'Succeeded', attempts: 1 },
      ],
      total: 1,
      page: 1,
      page_size: 20,
    });
    await act(async () => { renderActionExecutions(); });

    await waitFor(() => {
      expect(screen.getByRole('link', { name: 'test-action' })).toHaveAttribute('href', '/actions/test-action');
      expect(screen.getByRole('link', { name: 'exec-1' })).toHaveAttribute('href', '/action-executions/exec-1');
    });
  });

  // The list shows the ActionExecution creation date instead of the redundant Job Name column
  // (the execution name equals the Job name). A missing created_at must render a dash rather
  // than "Invalid Date" or the epoch, while a present one is localized like other dates.
  it('replaces the Job Name column with the ActionExecution creation date', async () => {
    const created = '2026-12-19T10:15:00Z';
    mockGetActionExecutions.mockResolvedValue({
      items: [
        { name: 'exec-1', action: 'test-action', job_name: 'job-1', state: 'Succeeded', created_at: created },
        { name: 'exec-2', action: 'test-action', job_name: 'job-2', state: 'Failed' },
      ],
      total: 2,
      page: 1,
      page_size: 20,
    });

    await act(async () => { renderActionExecutions(); });

    expect(await screen.findByRole('columnheader', { name: 'Created At' })).toBeTruthy();
    expect(screen.queryByRole('columnheader', { name: 'Job Name' })).toBeNull();
    expect(screen.queryByRole('link', { name: 'job-1' })).toBeNull();
    expect(screen.getByText(new Date(created).toLocaleString())).toBeTruthy();

    // Columns: Name, Action, Created At, State, Attempts, Delivery, Manage.
    const missingRow = screen.getByText('exec-2').closest('tr')!;
    expect(within(missingRow).getAllByRole('cell')[2].textContent).toBe('-');
  });

  it('loads action options for the filter', async () => {
    mockGetActions.mockResolvedValue({ items: [{ name: 'action-a', spec: {} }], total: 1, page: 1, page_size: 20 });
    mockGetActionExecutions.mockResolvedValue(emptyPage);

    await act(async () => { renderActionExecutions(); });

    await waitFor(() => {
      expect(mockGetActions).toHaveBeenCalled();
    });
  });

  // Actions deleted from the CRD still exist in AE history; the filter must offer them,
  // otherwise their executions cannot be found by Action at all.
  it('offers actions from execution history in the filter, including deleted CRD Actions', async () => {
    // The CRD list does not know the deleted Action; the full list comes with the history in `actions`.
    mockGetActions.mockResolvedValue({ items: [{ name: 'live-action', spec: {} }], total: 1, page: 1, page_size: 20 });
    mockGetActionExecutions.mockResolvedValue({
      items: [{ name: 'exec-1', action: 'deleted-action', job_name: 'job-1', state: 'Succeeded', attempts: 1 }],
      total: 1,
      page: 1,
      page_size: 20,
      actions: ['deleted-action', 'live-action'],
    });

    await act(async () => { renderActionExecutions(); });
    await waitFor(() => expect(screen.getByText('exec-1')).toBeTruthy());

    fireEvent.mouseDown(
      screen.getByText('Action', { selector: '.ant-select-selection-placeholder' }).closest('.ant-select-selector')!,
    );

    fireEvent.click(
      await screen.findByText('deleted-action', { selector: '.ant-select-item-option-content' }),
    );

    await waitFor(() => {
      expect(mockGetActionExecutions).toHaveBeenLastCalledWith(
        expect.objectContaining({ action: 'deleted-action', page: 1 }),
        expect.any(AbortSignal),
      );
    });
  });

  it('requests executions with empty filters initially', async () => {
    mockGetActionExecutions.mockResolvedValue(emptyPage);

    await act(async () => { renderActionExecutions(); });

    await waitFor(() => {
      expect(mockGetActionExecutions).toHaveBeenCalledWith({ action: undefined, state: undefined, delivery: undefined, page: 1, page_size: 20 }, expect.any(AbortSignal));
    });
  });

  it('initializes the action filter from the URL query', async () => {
    mockGetActionExecutions.mockResolvedValue(emptyPage);

    await act(async () => { renderActionExecutions('?action=test-action'); });

    await waitFor(() => {
      expect(mockGetActionExecutions).toHaveBeenCalledWith({ action: 'test-action', state: undefined, delivery: undefined, page: 1, page_size: 20 }, expect.any(AbortSignal));
    });
  });

  it('initializes the job filter from the URL query', async () => {
    mockGetActionExecutions.mockResolvedValue(emptyPage);

    await act(async () => { renderActionExecutions('?id=job-1'); });

    await waitFor(() => {
      expect(mockGetActionExecutions).toHaveBeenCalledWith({ action: undefined, state: undefined, delivery: undefined, id: 'job-1', page: 1, page_size: 20 }, expect.any(AbortSignal));
    });
  });

  it('reloads with state filter when a state is selected', async () => {
    mockGetActionExecutions.mockResolvedValue(emptyPage);

    await act(async () => { renderActionExecutions(); });
    await waitFor(() => expect(mockGetActionExecutions).toHaveBeenCalled());

    fireEvent.mouseDown(
      screen.getByText('State', { selector: '.ant-select-selection-placeholder' }).closest('.ant-select-selector')!,
    );
    fireEvent.click(await screen.findByText('Succeeded', { selector: '.ant-select-item-option-content' }));

    await waitFor(() => {
      expect(mockGetActionExecutions).toHaveBeenLastCalledWith({ action: undefined, state: 'Succeeded', delivery: undefined, page: 1, page_size: 20 }, expect.any(AbortSignal));
    });
  });

  it('filters by execution outcome, not by Job phases', () => {
    // For an AE `status.state` is an outcome: "no result yet" (InProgress), results and "no result will come".
    const values = STATE_OPTIONS.map((o) => o.value);

    expect(values).toEqual(['Succeeded', 'Failed', 'FailedDeadline', 'FailedInfra', 'InProgress', 'Unknown']);
    // There are no Job phases in the filter: the live state is looked up on the Jobs page.
    expect(values).not.toContain('Running');
    expect(values).not.toContain('PendingError');
    expect(values).not.toContain('Deleted');
  });

  it('reloads with delivery filter when failed delivery is selected', async () => {
    mockGetActionExecutions.mockResolvedValue(emptyPage);

    await act(async () => { renderActionExecutions(); });
    await waitFor(() => expect(mockGetActionExecutions).toHaveBeenCalled());

    fireEvent.mouseDown(
      screen.getByText('Delivery', { selector: '.ant-select-selection-placeholder' }).closest('.ant-select-selector')!,
    );
    fireEvent.click(await screen.findByText('Delivery: Failed', { selector: '.ant-select-item-option-content' }));

    await waitFor(() => {
      expect(mockGetActionExecutions).toHaveBeenLastCalledWith({
        action: undefined,
        state: undefined,
        delivery: 'failed',
        page: 1,
        page_size: 20,
      }, expect.any(AbortSignal));
    });
  });

  it('opens the execution when the row itself is clicked', async () => {
    mockGetActionExecutions.mockResolvedValue({
      items: [{ name: 'exec-1', action: 'test-action', job_name: 'job-1', state: 'Succeeded', attempts: 1 }],
      total: 1,
      page: 1,
      page_size: 20,
    });

    await act(async () => { renderActionExecutions(); });
    await waitFor(() => expect(screen.getByText('exec-1')).toBeTruthy());

    // A mouse click on the row leads to the same place as the link in the Name column.
    fireEvent.click(screen.getByText('exec-1').closest('tr')!);

    expect(await screen.findByText('Execution detail page')).toBeTruthy();
  });
});