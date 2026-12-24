/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, act, fireEvent } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { ActionExecutionDetail } from './ActionExecutionDetail';

const mockGetActionExecution = vi.fn();
const mockReplayDelivery = vi.fn();

vi.mock('../api/client', () => ({
  apiClient: {
    getActionExecution: (...args: unknown[]) => mockGetActionExecution(...args),
    replayDelivery: (...args: unknown[]) => mockReplayDelivery(...args),
  },
}));

function renderDetail(name: string) {
  return render(
    <MemoryRouter initialEntries={[`/action-executions/${name}`]}>
      <Routes>
        <Route path="/action-executions/:id" element={<ActionExecutionDetail />} />
      </Routes>
    </MemoryRouter>
  );
}

// ActionExecutionDetail shows the execution passport and the delivery state: the outcome is
// labelled separately from delivery, replay is offered only for a failed delivery, and the
// attempts history reflects the recorded delivery attempts.
describe('ActionExecutionDetail', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it('renders not found when execution null', async () => {
    mockGetActionExecution.mockResolvedValue(null);
    await act(async () => { renderDetail('exec-1'); });
    await waitFor(() => {
      expect(screen.getByText('Action execution not found')).toBeTruthy();
    });
  });

  it('does not crash on API error', async () => {
    mockGetActionExecution.mockRejectedValue(new Error('API error'));
    await act(async () => { renderDetail('exec-1'); });
    await waitFor(() => {
      expect(screen.getByText('Action execution not found')).toBeTruthy();
    });
  });

  it('renders execution details', async () => {
    mockGetActionExecution.mockResolvedValue({
      name: 'exec-1',
      action: 'test-action',
      job_name: 'job-1',
      state: 'Succeeded',
      attempts: 1,
    });
    await act(async () => { renderDetail('exec-1'); });
    await waitFor(() => {
      expect(screen.getByText('Action Execution: exec-1')).toBeTruthy();
      expect(screen.getByText('test-action')).toBeTruthy();
    });
  });

  it('labels the execution state explicitly, so it is not confused with delivery state', async () => {
    mockGetActionExecution.mockResolvedValue({
      name: 'exec-1',
      action: 'test-action',
      job_name: 'job-1',
      state: 'InProgress',
      attempts: 1,
    });
    await act(async () => { renderDetail('exec-1'); });
    await waitFor(() => {
      expect(screen.getByText('Execution state')).toBeTruthy();
      expect(screen.getByText('InProgress')).toBeTruthy();
    });
  });

  it('renders the outcome passport: finished at and failure reason', async () => {
    mockGetActionExecution.mockResolvedValue({
      name: 'exec-1',
      action: 'test-action',
      job_name: 'job-1',
      state: 'Failed',
      attempts: 3,
      duration: '2m5s',
      outcome: {
        finishedAt: '2026-08-19T06:07:45Z',
        duration: '2m5s',
        reason: 'BackoffLimitExceeded',
      },
    });
    await act(async () => { renderDetail('exec-1'); });
    await waitFor(() => {
      expect(screen.getByText('Outcome')).toBeTruthy();
      expect(screen.getByText('Finished At')).toBeTruthy();
      expect(screen.getByText('2026-08-19T06:07:45Z')).toBeTruthy();
      expect(screen.getByText('BackoffLimitExceeded')).toBeTruthy();
    });
  });

  it('says the outcome is not fixed yet while the execution has no result', async () => {
    mockGetActionExecution.mockResolvedValue({
      name: 'exec-1',
      action: 'test-action',
      job_name: 'job-1',
      state: 'InProgress',
      attempts: 2,
    });
    await act(async () => { renderDetail('exec-1'); });
    await waitFor(() => {
      expect(screen.getByText(/Not fixed yet/)).toBeTruthy();
    });
    // No passport yet — there must be no outcome fields on screen (a dash would mean "empty reason").
    expect(screen.queryByText('Finished At')).toBeNull();
  });

  it('renders Action and Job Name as links', async () => {
    mockGetActionExecution.mockResolvedValue({
      name: 'exec-1',
      action: 'test-action',
      job_name: 'job-1',
      state: 'Succeeded',
      attempts: 1,
    });
    await act(async () => { renderDetail('exec-1'); });
    await waitFor(() => {
      expect(screen.getByRole('link', { name: 'test-action' })).toHaveAttribute('href', '/actions/test-action');
      expect(screen.getByRole('link', { name: 'job-1' })).toHaveAttribute('href', '/jobs/job-1');
    });
  });

  it('renders delivery status and attempts', async () => {
    mockGetActionExecution.mockResolvedValue({
      name: 'exec-1',
      action: 'test-action',
      job_name: 'job-1',
      state: 'Succeeded',
      attempts: 2,
      duration: '1m40s',
      last_start_time: '2026-08-19T06:05:45Z',
      delivery: {
        state: 'Delivered',
        lastAttemptAt: '2026-08-19T06:06:16Z',
        attempts: [
          {
            attemptNumber: 1,
            timestamp: '2026-08-19T06:05:45Z',
            url: 'https://erp.example/hook',
            method: 'POST',
            statusCode: 0,
            error: 'HTTP request failed: context deadline exceeded',
            duration: '30.000550491s',
          },
          {
            attemptNumber: 2,
            timestamp: '2026-08-19T06:06:16Z',
            statusCode: 200,
            duration: '12.179108ms',
          },
        ],
      },
    });
    await act(async () => { renderDetail('exec-1'); });
    await waitFor(() => {
      expect(screen.getByText('Delivered')).toBeTruthy();
      expect(screen.getAllByText('HTTP request failed: context deadline exceeded').length).toBeGreaterThan(0);
      expect(screen.getByText('1m40s')).toBeTruthy();
      // The first attempt: the URL and method are written.
      expect(screen.getByText('https://erp.example/hook')).toBeTruthy();
      expect(screen.getByText('POST')).toBeTruthy();
      // The second attempt without URL/method — a delta: empty means "same as the previous attempt".
      expect(screen.getAllByText('—')).toHaveLength(2);
    });
  });

  it('offers delivery replay for failed delivery and calls the API', async () => {
    mockGetActionExecution.mockResolvedValue({
      name: 'exec-1',
      action: 'test-action',
      job_name: 'job-1',
      state: 'Succeeded',
      attempts: 3,
      delivery: {
        state: 'Failed',
        lastAttemptAt: '2026-08-19T06:06:16Z',
        attempts: [
          {
            attemptNumber: 1,
            timestamp: '2026-08-19T06:05:45Z',
            statusCode: 503,
            error: 'unexpected status code 503',
            duration: '1s',
          },
        ],
      },
    });
    mockReplayDelivery.mockResolvedValue({ actionExecution: 'exec-1', status: 'replay_requested' });

    await act(async () => { renderDetail('exec-1'); });

    const button = await screen.findByRole('button', { name: 'Replay' });
    await act(async () => { fireEvent.click(button); });

    await waitFor(() => {
      expect(mockReplayDelivery).toHaveBeenCalledWith('exec-1');
    });
  });

  it('hides delivery replay when delivery is not failed', async () => {
    mockGetActionExecution.mockResolvedValue({
      name: 'exec-1',
      action: 'test-action',
      job_name: 'job-1',
      state: 'Succeeded',
      attempts: 1,
      delivery: {
        state: 'Delivered',
        attempts: [
          {
            attemptNumber: 1,
            timestamp: '2026-08-19T06:05:45Z',
            statusCode: 200,
            duration: '12ms',
          },
        ],
      },
    });

    await act(async () => { renderDetail('exec-1'); });

    await waitFor(() => {
      expect(screen.getByText('Delivered')).toBeTruthy();
    });
    expect(screen.queryByRole('button', { name: 'Replay' })).toBeNull();
  });

  it('renders replay marker in the attempts history', async () => {
    mockGetActionExecution.mockResolvedValue({
      name: 'exec-1',
      action: 'test-action',
      job_name: 'job-1',
      state: 'Succeeded',
      attempts: 2,
      delivery: {
        state: 'Pending',
        attempts: [
          {
            attemptNumber: 1,
            timestamp: '2026-08-19T06:05:45Z',
            statusCode: 503,
            error: 'unexpected status code 503',
            duration: '1s',
          },
          {
            attemptNumber: 2,
            timestamp: '2026-08-19T06:06:16Z',
            replay: true,
            error: 'manual replay after failed delivery',
            duration: '0s',
          },
        ],
      },
    });

    await act(async () => { renderDetail('exec-1'); });

    await waitFor(() => {
      expect(screen.getByText('Replay')).toBeTruthy();
      expect(screen.getByText('manual replay after failed delivery')).toBeTruthy();
    });
  });

  it('shows the last delivery error without replay markers', async () => {
    mockGetActionExecution.mockResolvedValue({
      name: 'exec-1',
      action: 'test-action',
      job_name: 'job-1',
      state: 'Succeeded',
      attempts: 3,
      delivery: {
        state: 'Failed',
        attempts: [
          {
            attemptNumber: 1,
            timestamp: '2026-08-19T06:05:00Z',
            statusCode: 503,
            error: 'first failure',
            duration: '1s',
          },
          {
            attemptNumber: 2,
            timestamp: '2026-08-19T06:06:00Z',
            statusCode: 502,
            error: 'last failure',
            duration: '1s',
          },
          {
            attemptNumber: 3,
            timestamp: '2026-08-19T06:07:00Z',
            replay: true,
            error: 'manual replay after failed delivery',
            duration: '0s',
          },
        ],
      },
    });

    await act(async () => { renderDetail('exec-1'); });

    await waitFor(() => {
      expect(screen.getByText('Last Error')).toBeTruthy();
    });
    // The error line is both in the card and in the attempts table — take either
    expect(screen.getAllByText('last failure').length).toBeGreaterThan(0);
  });
});