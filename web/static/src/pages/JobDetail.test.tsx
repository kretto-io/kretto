/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, act, fireEvent } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { JobDetail } from './JobDetail';

const mockGetJob = vi.fn();
const mockDeleteJob = vi.fn();
const mockSuspendJob = vi.fn();
const mockResumeJob = vi.fn();

vi.mock('../api/client', () => ({
  apiClient: {
    getJob: (...args: unknown[]) => mockGetJob(...args),
    deleteJob: (...args: unknown[]) => mockDeleteJob(...args),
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

function renderJobDetail(name: string) {
  return render(
    <MemoryRouter initialEntries={[`/jobs/${name}`]}>
      <Routes>
        <Route path="/jobs/:id" element={<JobDetail />} />
      </Routes>
    </MemoryRouter>
  );
}

const job = {
  name: 'job-1',
  action: 'test-action',
  state: 'Running',
  state_kube: 'Active',
  // how many pods the Job holds: > 1 for fan-out
  parallelism: 3,
  started_at: '2026-08-19T06:00:00Z',
  duration: 1_000_000_000,
  suspend: false,
};

// The duration arrives as a ready string (`duration_text`): the UI does not format it itself
const durationCases: Array<[string | undefined, string]> = [
  [undefined, '-'],
  ['500ms', '500ms'],
  ['1m30s', '1m30s'],
  ['2h3m', '2h3m'],
];

// JobDetail renders a Job card: status reason and Kubernetes State (as text, not a chip),
// duration_text formatting, links to Action and ActionExecution, Back/history navigation,
// delete and suspend/resume actions.
describe('JobDetail', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockGetJob.mockResolvedValue(job);
  });

  it('renders not found when job is null', async () => {
    mockGetJob.mockResolvedValue(null);
    await act(async () => { renderJobDetail('job-1'); });
    await waitFor(() => {
      expect(screen.getByText('Job not found')).toBeTruthy();
    });
  });

  it('does not crash on API error', async () => {
    mockGetJob.mockRejectedValue(new Error('API error'));
    await act(async () => { renderJobDetail('job-1'); });
    await waitFor(() => {
      expect(screen.getByText('Job not found')).toBeTruthy();
    });
  });

  it('renders job details', async () => {
    await act(async () => { renderJobDetail('job-1'); });
    await waitFor(() => {
      expect(screen.getByText('Job: job-1')).toBeTruthy();
      expect(screen.getByText('test-action')).toBeTruthy();
      expect(screen.getByText('Running')).toBeTruthy();
      expect(screen.getByText('Pods')).toBeTruthy();
      expect(screen.getByText('3')).toBeTruthy();
    });
  });

  it('renders the status reason when the API returns one', async () => {
    mockGetJob.mockResolvedValue({ ...job, state: 'FailedInfra', state_kube: 'Created', reason: 'Unschedulable' });
    await act(async () => { renderJobDetail('job-1'); });
    await waitFor(() => {
      expect(screen.getByText('Reason')).toBeTruthy();
      expect(screen.getByText('Unschedulable')).toBeTruthy();
    });
  });

  it('renders a dash when there is no reason', async () => {
    await act(async () => { renderJobDetail('job-1'); });
    await waitFor(() => {
      expect(screen.getByText('Reason')).toBeTruthy();
      expect(screen.queryByText('Unschedulable')).toBeNull();
    });
  });

  it('renders the Kubernetes State as text, not as a chip', async () => {
    // The raw k8s value is a status: statuses are not drawn as chips, and a neutral chip in the light theme
    // merged with the header cell background.
    mockGetJob.mockResolvedValue({ ...job, state_kube: 'Complete' });

    await act(async () => { renderJobDetail('job-1'); });

    const kubeState = await screen.findByText('Complete');
    expect(kubeState.closest('.ant-tag')).toBeNull();
  });

  it('renders Action as a link to the action detail', async () => {
    await act(async () => { renderJobDetail('job-1'); });
    await waitFor(() => {
      expect(screen.getByRole('link', { name: 'test-action' })).toHaveAttribute('href', '/actions/test-action');
    });
  });

  it.each(durationCases)('renders duration_text %s as %s', async (durationText, expected) => {
    mockGetJob.mockResolvedValue({ ...job, duration_text: durationText });
    await act(async () => { renderJobDetail('job-1'); });
    await waitFor(() => {
      // Refine the cell: "-" is now also in the Reason field, so take the value from the Duration block
      const label = screen.getByText('Duration');
      const item = label.closest('.ant-descriptions-item, tr');
      const content = item?.querySelector('.ant-descriptions-item-content');

      expect(content?.textContent).toBe(expected);
    });
  });

  it('navigates to /jobs when Back is clicked', async () => {
    await act(async () => { renderJobDetail('job-1'); });
    await waitFor(() => expect(screen.getByText('Job: job-1')).toBeTruthy());

    fireEvent.click(screen.getByRole('button', { name: /Back/ }));
    expect(mockNavigate).toHaveBeenCalledWith('/jobs');
  });

  it('opens the ActionExecution of this job directly', async () => {
    mockGetJob.mockResolvedValue(job);
    await act(async () => { renderJobDetail('job-1'); });
    await waitFor(() => expect(screen.getByText('Job: job-1')).toBeTruthy());

    // The ActionExecution name equals the Job name (`job_event_handler.go`: `Name: event.Name`),
    // so from the Job card we link to the specific record, not to the filtered list.
    fireEvent.click(screen.getByRole('button', { name: /Open Execution/i }));

    expect(mockNavigate).toHaveBeenCalledWith('/action-executions/job-1');
  });

  it('keeps a path to the filtered executions list', async () => {
    mockGetJob.mockResolvedValue(job);
    await act(async () => { renderJobDetail('job-1'); });
    await waitFor(() => expect(screen.getByText('Job: job-1')).toBeTruthy());

    fireEvent.click(screen.getByRole('button', { name: /All Executions/i }));

    expect(mockNavigate).toHaveBeenCalledWith('/action-executions?action=test-action&id=job-1');
  });

  it('goes back to the previous page when there is history', async () => {
    await act(async () => {
      render(
        <MemoryRouter initialEntries={['/jobs', '/jobs/job-1']} initialIndex={1}>
          <Routes>
            <Route path="/jobs" element={<div>Jobs</div>} />
            <Route path="/jobs/:id" element={<JobDetail />} />
          </Routes>
        </MemoryRouter>
      );
    });
    await waitFor(() => expect(screen.getByText('Job: job-1')).toBeTruthy());

    fireEvent.click(screen.getByRole('button', { name: /Back/ }));
    expect(mockNavigate).toHaveBeenCalledWith(-1);
  });

  it('deletes job after confirmation', async () => {
    mockDeleteJob.mockResolvedValue(undefined);
    await act(async () => { renderJobDetail('job-1'); });
    await waitFor(() => expect(screen.getByText('Job: job-1')).toBeTruthy());

    fireEvent.click(screen.getByRole('button', { name: /Delete/ }));
    fireEvent.click(await screen.findByRole('button', { name: /Yes/ }));

    await waitFor(() => {
      expect(mockDeleteJob).toHaveBeenCalledWith('job-1');
      expect(mockNavigate).toHaveBeenCalledWith('/jobs');
    });
  });

  it('shows Suspend and calls suspendJob when job is not suspended', async () => {
    mockGetJob.mockResolvedValue({ ...job, suspend: false });
    mockSuspendJob.mockResolvedValue(undefined);

    await act(async () => { renderJobDetail('job-1'); });
    await waitFor(() => expect(screen.getByText('Job: job-1')).toBeTruthy());

    expect(screen.getByRole('button', { name: /Suspend/ })).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: /Suspend/ }));

    await waitFor(() => {
      expect(mockSuspendJob).toHaveBeenCalledWith('job-1');
    });
  });

  it('shows Resume and calls resumeJob when job is suspended', async () => {
    mockGetJob.mockResolvedValue({ ...job, suspend: true });
    mockResumeJob.mockResolvedValue(undefined);

    await act(async () => { renderJobDetail('job-1'); });
    await waitFor(() => expect(screen.getByText('Job: job-1')).toBeTruthy());

    expect(screen.getByRole('button', { name: /Resume/ })).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: /Resume/ }));

    await waitFor(() => {
      expect(mockResumeJob).toHaveBeenCalledWith('job-1');
    });
  });
});
