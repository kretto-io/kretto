/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, act, fireEvent } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { CronJobs } from './CronJobs';

const mockGetCronJobs = vi.fn();
const mockRunCronJob = vi.fn();
const mockGetActions = vi.fn();

vi.mock('../api/client', () => ({
  apiClient: {
    getCronJobs: (...args: unknown[]) => mockGetCronJobs(...args),
    runCronJob: (...args: unknown[]) => mockRunCronJob(...args),
    getActions: (...args: unknown[]) => mockGetActions(...args),
  },
}));

const mockNavigate = vi.fn();
vi.mock('react-router-dom', async () => {
  const actual = await vi.importActual('react-router-dom');
  return {
    ...actual,
    useNavigate: () => mockNavigate,
  };
});

function renderCronJobs(search = '') {
  return render(
    <MemoryRouter initialEntries={[`/cronjobs${search}`]}>
      <Routes>
        <Route path="/cronjobs" element={<CronJobs />} />
      </Routes>
    </MemoryRouter>
  );
}

const emptyPage = { items: [], total: 0, page: 1, page_size: 20 };

// CronJobs lists cronjobs with action/state filters, URL-driven filter state and paging; Run is
// confirmed before the API call, errors are reported without crashing, and action/job links lead
// to the related pages.
describe('CronJobs', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    // usePageSize stores the page size in sessionStorage (in jsdom it is shared per file).
    sessionStorage.clear();
    mockGetActions.mockResolvedValue(emptyPage);
    mockGetCronJobs.mockResolvedValue(emptyPage);
  });

  it('renders loading state initially', async () => {
    mockGetCronJobs.mockResolvedValue(emptyPage);
    await act(async () => { renderCronJobs(); });
    await waitFor(() => { expect(screen.getByText('CronJobs')).toBeTruthy(); });
  });

  it('does not crash on API error', async () => {
    mockGetCronJobs.mockRejectedValue(new Error('API error'));
    await act(async () => { renderCronJobs(); });
    await waitFor(() => { expect(screen.getByText('CronJobs')).toBeTruthy(); });
  });

  it('reloads the list when the page size changes', async () => {
    mockGetCronJobs.mockResolvedValue({
      items: [{ name: 'cron-1', action: 'test', state: 'Active', schedule: '*/5 * * * *' }],
      total: 100,
      page: 1,
      page_size: 20,
    });

    await act(async () => { renderCronJobs(); });
    await waitFor(() => expect(screen.getByText('cron-1')).toBeTruthy());

    // changing the page size must re-fetch the data.
    fireEvent.mouseDown(document.querySelector('.ant-pagination-options .ant-select-selector')!);
    fireEvent.click(await screen.findByText('50 / page'));

    await waitFor(() => {
      expect(mockGetCronJobs).toHaveBeenLastCalledWith(
        expect.objectContaining({ page: 1, page_size: 50 }),
        expect.anything(),
      );
    });
  });

  it('does not crash when cronjob has no name/action', async () => {
    mockGetCronJobs.mockResolvedValue({
      items: [
        {
          schedule: '* * * * *',
          last_schedule_time: '',
          state: 'Active',
        },
      ],
      total: 1,
      page: 1,
      page_size: 20,
    });

    await act(async () => { renderCronJobs(); });

    await waitFor(() => {
      expect(screen.getByRole('heading', { name: 'CronJobs' })).toBeTruthy();
    });
  });

  it('renders run action button and triggers run', async () => {
    mockGetCronJobs.mockResolvedValue({
      items: [
        {
          name: 'cronjob-test-action',
          action: 'test-action',
          schedule: '*/5 * * * *',
          suspend: false,
          last_schedule_time: '2026-08-12T12:00:00Z',
          state: 'Active',
        },
      ],
      total: 1,
      page: 1,
      page_size: 20,
    });
    mockRunCronJob.mockResolvedValue({ id: 'task-id', type: 'test-action', status: 'queued' });

    await act(async () => { renderCronJobs(); });

    await waitFor(() => {
      expect(screen.getByText('cronjob-test-action')).toBeTruthy();
    });
    expect(screen.getByRole('button', { name: 'Actions' })).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Actions' }));
    expect(await screen.findByText('Run')).toBeTruthy();
  });

  it('calls runCronJob and reloads list when Run is confirmed', async () => {
    mockGetCronJobs.mockResolvedValue({
      items: [
        {
          name: 'cronjob-test-action',
          action: 'test-action',
          schedule: '*/5 * * * *',
          suspend: false,
          last_schedule_time: '2026-08-12T12:00:00Z',
          state: 'Active',
        },
      ],
      total: 1,
      page: 1,
      page_size: 20,
    });
    mockRunCronJob.mockResolvedValue({
      cronjob: 'cronjob-test-action',
      type: 'test-action',
      requestedAt: '2026-09-17T12:00:00Z',
      status: 'queued',
      message: 'CronJob successfully triggered',
    });

    await act(async () => { renderCronJobs(); });

    await waitFor(() => {
      expect(screen.getByText('cronjob-test-action')).toBeTruthy();
    });

    const initialCalls = mockGetCronJobs.mock.calls.length;

    fireEvent.click(screen.getByRole('button', { name: 'Actions' }));
    fireEvent.click(await screen.findByText('Run'));
    fireEvent.click(await screen.findByRole('button', { name: /Yes/ }, { timeout: 5000 }));

    await waitFor(() => {
      expect(mockRunCronJob).toHaveBeenCalledWith('cronjob-test-action');
    });

    await waitFor(() => {
      expect(mockGetCronJobs.mock.calls.length).toBe(initialCalls + 1);
    });

    // The run receipt has a link to the CronJob runs
    fireEvent.click(await screen.findByText('View runs'));
    expect(mockNavigate).toHaveBeenCalledWith('/jobs?action=test-action&trigger=schedule,manual');
  });

  it('handles run error without crashing', async () => {
    mockGetCronJobs.mockResolvedValue({
      items: [
        {
          name: 'cronjob-test-action',
          action: 'test-action',
          schedule: '*/5 * * * *',
          suspend: false,
          last_schedule_time: '2026-08-12T12:00:00Z',
          state: 'Active',
        },
      ],
      total: 1,
      page: 1,
      page_size: 20,
    });
    mockRunCronJob.mockRejectedValue(new Error('run failed'));

    await act(async () => { renderCronJobs(); });

    await waitFor(() => {
      expect(screen.getByText('cronjob-test-action')).toBeTruthy();
    });

    fireEvent.click(screen.getByRole('button', { name: 'Actions' }));
    fireEvent.click(await screen.findByText('Run'));
    fireEvent.click(await screen.findByRole('button', { name: /Yes/ }, { timeout: 5000 }));

    await waitFor(() => {
      expect(mockRunCronJob).toHaveBeenCalledWith('cronjob-test-action');
    });

    // The component stays in place
    expect(screen.getByText('CronJobs')).toBeTruthy();
  });

  it('renders cronjob list', async () => {
    mockGetCronJobs.mockResolvedValue({
      items: [
        {
          name: 'cronjob-test-action',
          action: 'test-action',
          schedule: '*/5 * * * *',
          suspend: false,
          last_schedule_time: '2026-08-12T12:00:00Z',
          state: 'Active',
        },
        {
          name: 'cronjob-disabled',
          action: 'disabled-action',
          schedule: '0 0 * * *',
          suspend: true,
          last_schedule_time: '',
          state: 'Suspended',
        },
      ],
      total: 2,
      page: 1,
      page_size: 20,
    });
    await act(async () => { renderCronJobs(); });
    await waitFor(() => {
      expect(screen.getByText('cronjob-test-action')).toBeTruthy();
      expect(screen.getByText('cronjob-disabled')).toBeTruthy();
    });
  });

  it('renders Action as a link to the action detail', async () => {
    mockGetCronJobs.mockResolvedValue({
      items: [
        { name: 'cronjob-1', action: 'test-action', schedule: '*/5 * * * *', suspend: false, last_schedule_time: '', state: 'Active' },
      ],
      total: 1,
      page: 1,
      page_size: 20,
    });
    await act(async () => { renderCronJobs(); });

    await waitFor(() => {
      expect(screen.getByRole('link', { name: 'test-action' })).toHaveAttribute('href', '/actions/test-action');
    });
  });

  it('navigates to filtered jobs when View Jobs is clicked', async () => {
    mockGetCronJobs.mockResolvedValue({
      items: [
        { name: 'cronjob-1', action: 'test-action', schedule: '*/5 * * * *', suspend: false, last_schedule_time: '', state: 'Active' },
      ],
      total: 1,
      page: 1,
      page_size: 20,
    });
    await act(async () => { renderCronJobs(); });

    await waitFor(() => expect(screen.getByText('cronjob-1')).toBeTruthy());

    fireEvent.click(screen.getByRole('button', { name: 'Actions' }));
    fireEvent.click(await screen.findByText('View Jobs'));

    expect(mockNavigate).toHaveBeenCalledWith('/jobs?action=test-action&trigger=schedule,manual');
  });

  it('loads action options for the filter', async () => {
    mockGetActions.mockResolvedValue({ items: [{ name: 'action-a', spec: {} }], total: 1, page: 1, page_size: 20 });
    mockGetCronJobs.mockResolvedValue(emptyPage);

    await act(async () => { renderCronJobs(); });

    await waitFor(() => {
      expect(mockGetActions).toHaveBeenCalled();
    });
  });

  it('requests cronjobs with empty filters initially', async () => {
    mockGetCronJobs.mockResolvedValue(emptyPage);

    await act(async () => { renderCronJobs(); });

    await waitFor(() => {
      expect(mockGetCronJobs).toHaveBeenCalledWith({ action: undefined, state: undefined, page: 1, page_size: 20 }, expect.any(AbortSignal));
    });
  });

  it('initializes the action filter from the URL query', async () => {
    mockGetCronJobs.mockResolvedValue(emptyPage);

    await act(async () => { renderCronJobs('?action=test-action'); });

    await waitFor(() => {
      expect(mockGetCronJobs).toHaveBeenCalledWith({ action: 'test-action', state: undefined, page: 1, page_size: 20 }, expect.any(AbortSignal));
    });
  });

  it('reloads with state filter when a state is selected', async () => {
    mockGetCronJobs.mockResolvedValue(emptyPage);

    await act(async () => { renderCronJobs(); });
    await waitFor(() => expect(mockGetCronJobs).toHaveBeenCalled());

    fireEvent.mouseDown(
      screen.getByText('State', { selector: '.ant-select-selection-placeholder' }).closest('.ant-select-selector')!,
    );
    fireEvent.click(await screen.findByText('Suspended', { selector: '.ant-select-item-option-content' }));

    await waitFor(() => {
      expect(mockGetCronJobs).toHaveBeenLastCalledWith({ action: undefined, state: 'Suspended', page: 1, page_size: 20 }, expect.any(AbortSignal));
    });
  });
});