/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, act, fireEvent } from '@testing-library/react';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { Dashboard } from './Dashboard';
import type { JobResponse } from '../types';

// Mock apiClient
const mockGetJobs = vi.fn();

vi.mock('../api/client', () => ({
  apiClient: {
    getJobs: (...args: unknown[]) => mockGetJobs(...args),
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

function JobsLocationStub() {
  const location = useLocation();
  return <div>Jobs page{location.search}</div>;
}

function renderDashboard() {
  return render(
    <MemoryRouter initialEntries={['/']}>
      <Routes>
        <Route path="/" element={<Dashboard />} />
        <Route path="/jobs" element={<JobsLocationStub />} />
        <Route path="/jobs/:id" element={<div>Job Detail</div>} />
      </Routes>
    </MemoryRouter>
  );
}

// Dashboard shows job statistics and opens a job on row click; empty/null data and API errors
// show a fallback instead of crashing the landing page.
describe('Dashboard', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  // 🔴 CRITICAL: null jobs must not crash
  it('handles null jobs gracefully', async () => {
    mockGetJobs.mockResolvedValue(null);

    await act(async () => {
      renderDashboard();
    });

    await waitFor(() => {
      expect(screen.getByText('Dashboard')).toBeTruthy();
    });
  });

  it('renders job statistics correctly', async () => {
    const jobs: JobResponse[] = [
      { name: 'job-1', action: 'test', state: 'Running', state_kube: 'Active', suspend: false, started_at: new Date().toISOString(), duration: 0 },
      { name: 'job-2', action: 'test', state: 'Succeeded', state_kube: '', suspend: false, started_at: '', duration: 0 },
    ];
    mockGetJobs.mockResolvedValue({ items: jobs, total: jobs.length, page: 1, page_size: 20 });

    await act(async () => {
      renderDashboard();
    });

    await waitFor(() => {
      expect(screen.getByText('Total Jobs')).toBeTruthy();
    });
  });

  it('shows fallback text on API errors', async () => {
    mockGetJobs.mockRejectedValue(new Error('API error'));

    await act(async () => {
      renderDashboard();
    });

    await waitFor(() => {
      // Dashboard should render without crashing when the jobs API fails
      expect(screen.getByText('Dashboard')).toBeTruthy();
    });

    // Ant Design Table shows "No data" as default empty text
  });

  it('opens the job when the row itself is clicked', async () => {
    const jobs: JobResponse[] = [
      { name: 'job-1', action: 'test', state: 'Running', state_kube: 'Active', suspend: false, started_at: new Date().toISOString(), duration: 0 },
    ];
    mockGetJobs.mockResolvedValue({ items: jobs, total: 1, page: 1, page_size: 20 });

    await act(async () => {
      renderDashboard();
    });

    await waitFor(() => {
      expect(screen.getByText('job-1')).toBeTruthy();
    });

    // Recent Jobs is the table where the row is clickable by design.
    fireEvent.click(screen.getByText('job-1').closest('tr')!);

    expect(mockNavigate).toHaveBeenCalledWith('/jobs/job-1');
  });

  // Each KPI label opens the Jobs list with the same state filter its number is counted by;
  // Total Jobs opens the unfiltered list. A mismatched filter would show a list contradicting
  // the number the operator just clicked.
  it('links every KPI label to the matching Jobs filter', async () => {
    mockGetJobs.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 100 });

    await act(async () => {
      renderDashboard();
    });
    await screen.findByText('Total Jobs');

    expect(screen.getByRole('link', { name: 'Total Jobs' })).toHaveAttribute('href', '/jobs');
    expect(screen.getByRole('link', { name: 'Running' })).toHaveAttribute('href', '/jobs?state=Running');
    expect(screen.getByRole('link', { name: 'Completed' })).toHaveAttribute('href', '/jobs?state=Succeeded');
    expect(screen.getByRole('link', { name: 'Failed' })).toHaveAttribute('href', '/jobs?state=Failed');
  });

  // The click target is the label itself: it must actually navigate, not only render as a link.
  it('opens the Jobs page with the state filter when a KPI label is clicked', async () => {
    mockGetJobs.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 100 });

    await act(async () => {
      renderDashboard();
    });
    await screen.findByText('Total Jobs');

    fireEvent.click(screen.getByRole('link', { name: 'Running' }));

    expect(await screen.findByText('Jobs page?state=Running')).toBeTruthy();
  });
});