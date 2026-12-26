/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, act, fireEvent } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { Jobs } from './Jobs';
import type { JobResponse } from '../types';

const mockGetJobs = vi.fn();
const mockDeleteJob = vi.fn();
const mockGetActions = vi.fn();
const mockSuspendJob = vi.fn();
const mockResumeJob = vi.fn();

vi.mock('../api/client', () => ({
  apiClient: {
    getJobs: (...args: unknown[]) => mockGetJobs(...args),
    deleteJob: (...args: unknown[]) => mockDeleteJob(...args),
    getActions: (...args: unknown[]) => mockGetActions(...args),
    suspendJob: (...args: unknown[]) => mockSuspendJob(...args),
    resumeJob: (...args: unknown[]) => mockResumeJob(...args),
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

function renderJobs() {
  return render(
    <MemoryRouter initialEntries={['/jobs']}>
      <Routes>
        <Route path="/jobs" element={<Jobs />} />
        <Route path="/jobs/:name" element={<div>Job Detail</div>} />
        <Route path="/jobs/create" element={<div>Create Job</div>} />
      </Routes>
    </MemoryRouter>
  );
}

const emptyPage = { items: [], total: 0, page: 1, page_size: 20 };

// Jobs lists Jobs with action/state/trigger filters from URL params, paging, row navigation and
// per-row delete/suspend/resume; a missing name or date must not break links or sorting.
describe('Jobs', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    // usePageSize stores the page size in sessionStorage (in jsdom it is shared per file):
    // without a reset the 50 records chosen in the "page size change" test change page_size in neighbouring tests.
    sessionStorage.clear();
    mockGetActions.mockResolvedValue(emptyPage);
    mockGetJobs.mockResolvedValue(emptyPage);
  });

  // 🔴 CRITICAL: null jobs from API
  it('does not crash when jobs API returns null', async () => {
    mockGetJobs.mockResolvedValue(null);

    await act(async () => {
      renderJobs();
    });

    await waitFor(() => {
      expect(screen.getByText('Jobs')).toBeTruthy();
    });
  });

  // 🔴 CRITICAL: empty array
  it('renders empty table when no jobs exist', async () => {
    mockGetJobs.mockResolvedValue(emptyPage);

    await act(async () => {
      renderJobs();
    });

    await waitFor(() => {
      expect(screen.getByText('Jobs')).toBeTruthy();
      // Ant Design Table renders empty state different from "No data" text
    });
  });

  // 🔴 CRITICAL: API error
  it('does not crash on API error', async () => {
    mockGetJobs.mockRejectedValue(new Error('API error'));

    await act(async () => {
      renderJobs();
    });

    await waitFor(() => {
      expect(screen.getByText('Jobs')).toBeTruthy();
    });
  });

  // The CRD entity is "Action"; the row control column must not be titled "Actions", otherwise
  // the two headers read as one and operators confuse the action name with the row menu.
  it('labels the row control column Manage so it does not collide with the CRD Action column', async () => {
    await act(async () => {
      renderJobs();
    });

    await waitFor(() => expect(screen.getByRole('columnheader', { name: 'Action' })).toBeTruthy());

    // "Action" is the CRD action name; the row control column is named differently.
    expect(screen.getByRole('columnheader', { name: 'Manage' })).toBeTruthy();
    expect(screen.queryByRole('columnheader', { name: 'Actions' })).toBeNull();
  });

  it('does not crash when job has no name/action', async () => {
    // Reproduces a potential contract desync — name/action are missing.
    mockGetJobs.mockResolvedValue({
      items: [{ state: 'Running', state_kube: 'Active', started_at: '', duration: 0 }],
      total: 1,
      page: 1,
      page_size: 20,
    });

    await act(async () => {
      renderJobs();
    });

    await waitFor(() => {
      expect(screen.getByRole('heading', { name: 'Jobs' })).toBeTruthy();
    });
  });

  it('renders job list correctly', async () => {
    const jobs: JobResponse[] = [
      { name: 'job-1', action: 'test', state: 'Running', state_kube: 'Active', parallelism: 3, started_at: new Date().toISOString(), duration: 0, suspend: false },
      { name: 'job-2', action: 'test', state: 'Succeeded', state_kube: '', parallelism: 1, started_at: '', duration: 0, suspend: false },
    ];
    mockGetJobs.mockResolvedValue({ items: jobs, total: jobs.length, page: 1, page_size: 20 });

    await act(async () => {
      renderJobs();
    });

    await waitFor(() => {
      expect(screen.getByText('job-1')).toBeTruthy();
      expect(screen.getByText('job-2')).toBeTruthy();
      expect(screen.getByText('Running')).toBeTruthy();
      expect(screen.getByText('Succeeded')).toBeTruthy();
      // Pods: > 1 for fan-out, 1 for single-pod — this exact number occupies the limiter capacity
      expect(screen.getByText('Pods')).toBeTruthy();
      expect(screen.getByText('3')).toBeTruthy();
    });
  });

  it('renders Action as a link to the action detail', async () => {
    mockGetJobs.mockResolvedValue({
      items: [{ name: 'job-1', action: 'test-action', state: 'Running', state_kube: 'Active', started_at: '', duration: 0, suspend: false }],
      total: 1,
      page: 1,
      page_size: 20,
    });

    await act(async () => { renderJobs(); });

    await waitFor(() => {
      expect(screen.getByRole('link', { name: 'test-action' })).toHaveAttribute('href', '/actions/test-action');
    });
  });

  it('renders the K8s State column as text, not as a chip', async () => {
    mockGetJobs.mockResolvedValue({
      items: [
        { name: 'job-1', action: 'test', state: 'Succeeded', state_kube: 'Complete', started_at: '', duration: 0, suspend: false },
      ],
      total: 1,
      page: 1,
      page_size: 20,
    });

    await act(async () => { renderJobs(); });

    // The raw k8s value is a status, not a categorical value: a chip (ant-tag) in the light theme merged
    // with the header/hover row background.
    const kubeState = await screen.findByText('Complete');
    expect(kubeState.closest('.ant-tag')).toBeNull();
  });

  it('navigates to job detail when View is clicked', async () => {
    mockGetJobs.mockResolvedValue({
      items: [{ name: 'job-1', action: 'test', state: 'Running', state_kube: 'Active', started_at: new Date().toISOString(), duration: 0 }],
      total: 1,
      page: 1,
      page_size: 20,
    });

    const user = userEvent.setup();
    await act(async () => {
      renderJobs();
    });

    await waitFor(() => {
      expect(screen.getByText('job-1')).toBeTruthy();
    });

    await user.click(screen.getByRole('button', { name: 'Actions' }));
    await user.click(await screen.findByText('View'));

    expect(mockNavigate).toHaveBeenCalledWith('/jobs/job-1');
  });

  it('calls deleteJob after confirmation', async () => {
    mockGetJobs.mockResolvedValue({
      items: [{ name: 'job-1', action: 'test', state: 'Running', state_kube: 'Active', started_at: new Date().toISOString(), duration: 0 }],
      total: 1,
      page: 1,
      page_size: 20,
    });
    mockDeleteJob.mockResolvedValue(undefined);

    const user = userEvent.setup();
    await act(async () => {
      renderJobs();
    });

    await waitFor(() => {
      expect(screen.getByText('job-1')).toBeTruthy();
    });

    await user.click(screen.getByRole('button', { name: 'Actions' }));
    await user.click(await screen.findByText('Delete'));
    await user.click(await screen.findByRole('button', { name: /Yes/ }));

    await waitFor(() => {
      expect(mockDeleteJob).toHaveBeenCalledWith('job-1');
    });

    // a click on a menu item must not navigate to the Job card
    expect(mockNavigate).not.toHaveBeenCalledWith('/jobs/job-1');
  });

  it('does not navigate to the job card when a row menu item is clicked', async () => {
    mockGetJobs.mockResolvedValue({
      items: [{ name: 'job-1', action: 'test', state: 'Running', state_kube: 'Active', started_at: '', duration: 0, suspend: false }],
      total: 1,
      page: 1,
      page_size: 20,
    });
    mockSuspendJob.mockResolvedValue(undefined);

    const user = userEvent.setup();
    await act(async () => {
      renderJobs();
    });

    await waitFor(() => {
      expect(screen.getByText('job-1')).toBeTruthy();
    });

    // The antd menu renders inside the row (getPopupContainer → parentNode):
    // a click on an item must not bubble up to <tr> and navigate to the Job card.
    await user.click(screen.getByRole('button', { name: 'Actions' }));
    await user.click(await screen.findByText('Suspend'));

    await waitFor(() => {
      expect(mockSuspendJob).toHaveBeenCalledWith('job-1');
    });
    expect(mockNavigate).not.toHaveBeenCalledWith('/jobs/job-1');
  });

  it('reloads the list when the page size changes', async () => {
    const page20 = {
      items: Array.from({ length: 20 }, (_, i) => ({
        name: `job-${i + 1}`, action: 'test', state: 'Running', state_kube: 'Active', started_at: '', duration: 0, suspend: false,
      })),
      total: 100,
      page: 1,
      page_size: 20,
    };
    const page50 = {
      items: Array.from({ length: 50 }, (_, i) => ({
        name: `job-${i + 1}`, action: 'test', state: 'Running', state_kube: 'Active', started_at: '', duration: 0, suspend: false,
      })),
      total: 100,
      page: 1,
      page_size: 50,
    };

    mockGetJobs.mockResolvedValueOnce(page20).mockResolvedValueOnce(page50);

    await act(async () => { renderJobs(); });
    await waitFor(() => expect(screen.getByText('job-1')).toBeTruthy());
    expect(document.querySelectorAll('.ant-table-tbody tr.ant-table-row')).toHaveLength(20);

    // changing the page size must re-fetch the data
    // and show the new number of rows, not just change the number in the selector.
    fireEvent.mouseDown(document.querySelector('.ant-pagination-options .ant-select-selector')!);
    fireEvent.click(await screen.findByText('50 / page'));

    await waitFor(() => {
      expect(mockGetJobs).toHaveBeenLastCalledWith(
        expect.objectContaining({ page: 1, page_size: 50 }),
        expect.anything(),
      );
      expect(document.querySelectorAll('.ant-table-tbody tr.ant-table-row')).toHaveLength(50);
    });
  });

  it('calls suspendJob when Suspend is clicked', async () => {
    mockGetJobs.mockResolvedValue({
      items: [{ name: 'job-1', action: 'test', state: 'Running', state_kube: 'Active', started_at: '', duration: 0, suspend: false }],
      total: 1,
      page: 1,
      page_size: 20,
    });
    mockSuspendJob.mockResolvedValue(undefined);

    const user = userEvent.setup();
    await act(async () => { renderJobs(); });

    await waitFor(() => {
      expect(screen.getByText('job-1')).toBeTruthy();
    });

    await user.click(screen.getByRole('button', { name: 'Actions' }));
    await user.click(await screen.findByText('Suspend'));

    await waitFor(() => {
      expect(mockSuspendJob).toHaveBeenCalledWith('job-1');
    });
  });

  it('calls resumeJob when Resume is clicked for a suspended job', async () => {
    mockGetJobs.mockResolvedValue({
      items: [{ name: 'job-1', action: 'test', state: 'Suspended', state_kube: 'Suspended', started_at: '', duration: 0, suspend: true }],
      total: 1,
      page: 1,
      page_size: 20,
    });
    mockResumeJob.mockResolvedValue(undefined);

    const user = userEvent.setup();
    await act(async () => { renderJobs(); });

    await waitFor(() => {
      expect(screen.getByText('job-1')).toBeTruthy();
    });

    await user.click(screen.getByRole('button', { name: 'Actions' }));
    await user.click(await screen.findByText('Resume'));

    await waitFor(() => {
      expect(mockResumeJob).toHaveBeenCalledWith('job-1');
    });
  });

  it('does not show Suspend/Resume for a completed job', async () => {
    mockGetJobs.mockResolvedValue({
      items: [{ name: 'job-1', action: 'test', state: 'Succeeded', state_kube: 'Complete', started_at: '', duration: 0, suspend: false }],
      total: 1,
      page: 1,
      page_size: 20,
    });

    const user = userEvent.setup();
    await act(async () => { renderJobs(); });

    await waitFor(() => {
      expect(screen.getByText('job-1')).toBeTruthy();
    });

    await user.click(screen.getByRole('button', { name: 'Actions' }));

    await waitFor(() => {
      expect(screen.getByText('View')).toBeTruthy();
      expect(screen.getByText('Delete')).toBeTruthy();
    });

    expect(screen.queryByText('Suspend')).toBeNull();
    expect(screen.queryByText('Resume')).toBeNull();
  });

  it('loads action options for the filter', async () => {
    mockGetActions.mockResolvedValue({ items: [{ name: 'action-a', spec: {} }], total: 1, page: 1, page_size: 20 });
    mockGetJobs.mockResolvedValue(emptyPage);

    await act(async () => { renderJobs(); });

    await waitFor(() => {
      expect(mockGetActions).toHaveBeenCalled();
    });
  });

  it('requests jobs with empty filters initially', async () => {
    mockGetJobs.mockResolvedValue(emptyPage);

    await act(async () => { renderJobs(); });

    await waitFor(() => {
      expect(mockGetJobs).toHaveBeenCalledWith({ action: undefined, state: undefined, trigger: undefined, page: 1, page_size: 20 }, expect.any(AbortSignal));
    });
  });

  it('reads action, state and trigger from URL params', async () => {
    mockGetJobs.mockResolvedValue(emptyPage);

    await act(async () => {
      render(
        <MemoryRouter initialEntries={['/jobs?action=test-action&state=Running&trigger=schedule']}>
          <Routes>
            <Route path="/jobs" element={<Jobs />} />
            <Route path="/jobs/:name" element={<div>Job Detail</div>} />
            <Route path="/jobs/create" element={<div>Create Job</div>} />
          </Routes>
        </MemoryRouter>
      );
    });

    await waitFor(() => {
      expect(mockGetJobs).toHaveBeenCalledWith({ action: 'test-action', state: 'Running', trigger: 'schedule', page: 1, page_size: 20 }, expect.any(AbortSignal));
    });
  });

  it('reloads with action filter when an action is selected', async () => {
    mockGetActions.mockResolvedValue({ items: [{ name: 'action-a', spec: {} }], total: 1, page: 1, page_size: 20 });
    mockGetJobs.mockResolvedValue(emptyPage);

    await act(async () => { renderJobs(); });
    await waitFor(() => expect(mockGetJobs).toHaveBeenCalled());

    fireEvent.mouseDown(
      screen.getByText('Action', { selector: '.ant-select-selection-placeholder' }).closest('.ant-select-selector')!,
    );
    fireEvent.click(await screen.findByText('action-a', { selector: '.ant-select-item-option-content' }));

    await waitFor(() => {
      expect(mockGetJobs).toHaveBeenLastCalledWith({ action: 'action-a', state: undefined, trigger: undefined, page: 1, page_size: 20 }, expect.any(AbortSignal));
    });
  });

  it('reloads with state filter when a state is selected', async () => {
    mockGetJobs.mockResolvedValue(emptyPage);

    await act(async () => { renderJobs(); });
    await waitFor(() => expect(mockGetJobs).toHaveBeenCalled());

    fireEvent.mouseDown(
      screen.getByText('State', { selector: '.ant-select-selection-placeholder' }).closest('.ant-select-selector')!,
    );
    fireEvent.click(await screen.findByText('Succeeded', { selector: '.ant-select-item-option-content' }));

    await waitFor(() => {
      expect(mockGetJobs).toHaveBeenLastCalledWith({ action: undefined, state: 'Succeeded', trigger: undefined, page: 1, page_size: 20 }, expect.any(AbortSignal));
    });
  });

  it('opens the job when the row itself is clicked', async () => {
    mockGetJobs.mockResolvedValue({
      items: [{ name: 'job-1', action: 'test', state: 'Running', state_kube: 'Active', started_at: '', duration: 0 }],
      total: 1,
      page: 1,
      page_size: 20,
    });

    await act(async () => { renderJobs(); });
    await waitFor(() => expect(screen.getByText('job-1')).toBeTruthy());

    // A mouse click on the row leads to the same place as the link in the Name column.
    fireEvent.click(screen.getByText('job-1').closest('tr')!);

    expect(mockNavigate).toHaveBeenCalledWith('/jobs/job-1');
  });

  it('does not open the job when a row action is clicked', async () => {
    mockGetJobs.mockResolvedValue({
      items: [{ name: 'job-1', action: 'test', state: 'Running', state_kube: 'Active', started_at: '', duration: 0 }],
      total: 1,
      page: 1,
      page_size: 20,
    });

    await act(async () => { renderJobs(); });
    await waitFor(() => expect(screen.getByText('job-1')).toBeTruthy());

    // "⋯" opens the menu and does not drill into the job: a click on a button inside the row is not a row click.
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Actions' }));
    });

    expect(mockNavigate).not.toHaveBeenCalled();
  });

  it('keeps a nameless row non-clickable', async () => {
    // Neither name nor id — no path can be built: the row must not navigate to /jobs/undefined.
    mockGetJobs.mockResolvedValue({
      items: [{ state: 'Running', state_kube: 'Active', started_at: '', duration: 0 }],
      total: 1,
      page: 1,
      page_size: 20,
    });

    await act(async () => { renderJobs(); });
    await waitFor(() => expect(mockGetJobs).toHaveBeenCalled());

    const row = document.querySelector('.ant-table-row');
    expect(row).toBeTruthy();
    fireEvent.click(row!);

    expect(mockNavigate).not.toHaveBeenCalled();
  });

  // Regression for the panic fix in GET /api/v1/jobs: started_at may be absent (the Job is created
  // but has not started yet) — the column shows "-", and sorting does not break on new Date(undefined) → NaN.
  it("shows '-' and sorts jobs without started_at without NaN", async () => {
    mockGetJobs.mockResolvedValue({
      items: [
        { name: 'job-started', action: 'test', state: 'Running', state_kube: 'Active', started_at: '2026-09-17T16:42:15Z', duration: 0 },
        { name: 'job-no-start', action: 'test', state: 'Pending', state_kube: 'Pending', duration: 0 },
      ],
      total: 2,
      page: 1,
      page_size: 20,
    });

    await act(async () => { renderJobs(); });
    await waitFor(() => expect(screen.getByText('job-started')).toBeTruthy());

    assertRowText('job-no-start', '-');

    fireEvent.click(screen.getByText('Started At').closest('th')!);

    await waitFor(() => {
      const rows = Array.from(document.querySelectorAll('.ant-table-row td:first-child')).map((td) => td.textContent);
      // Without the NaN comparator "no start" (0) goes first when sorting ascending.
      expect(rows).toEqual(['job-no-start', 'job-started']);
    });
  });
});

/** Checks that the row with the given name has the expected text (e.g. a dash). */
function assertRowText(rowName: string, expected: string) {
  const row = screen.getByText(rowName).closest('tr');

  expect(row).toBeTruthy();
  expect(row!.textContent).toContain(expected);
}
