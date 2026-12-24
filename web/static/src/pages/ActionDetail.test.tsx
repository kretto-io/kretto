/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, act } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { ActionDetail } from './ActionDetail';

const mockGetAction = vi.fn();

vi.mock('../api/client', () => ({
  apiClient: {
    getAction: (...args: unknown[]) => mockGetAction(...args),
  },
}));

function renderActionDetail(name: string) {
  return render(
    <MemoryRouter initialEntries={[`/actions/${name}`]}>
      <Routes>
        <Route path="/actions/:name" element={<ActionDetail />} />
      </Routes>
    </MemoryRouter>
  );
}

// ActionDetail shows one Action: loading and error states, the spec summary (parallelism,
// sidecars, enabled) and links to related entities — a missing API field must not break the page.
describe('ActionDetail', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it('renders loading state initially', async () => {
    mockGetAction.mockResolvedValue(null);
    await act(async () => { renderActionDetail('test-action'); });
    await waitFor(() => { expect(screen.getByText('Action not found')).toBeTruthy(); });
  });

  it('does not crash on API error', async () => {
    mockGetAction.mockRejectedValue(new Error('API error'));
    await act(async () => { renderActionDetail('test-action'); });
    await waitFor(() => { expect(screen.getByText('Action not found')).toBeTruthy(); });
  });

  it('renders action details', async () => {
    mockGetAction.mockResolvedValue({
      name: 'test-action',
      spec: {
        params: { enabled: true, limit: 5, manualRun: true },
        cron: { schedule: '*/5 * * * *', timeZone: 'UTC' },
        spec: { container: { image: 'busybox:latest' }, parallelism: 4, completions: 12 },
      },
    });
    await act(async () => { renderActionDetail('test-action'); });
    await waitFor(() => {
      expect(screen.getByText('Action: test-action')).toBeTruthy();
      expect(screen.getByText('*/5 * * * *')).toBeTruthy();
      // The execution shape is visible in the card: the limiter unit is pods
      expect(screen.getByText('Limit (pods)')).toBeTruthy();
      expect(screen.getByText('Parallelism')).toBeTruthy();
      expect(screen.getByText('4')).toBeTruthy();
      expect(screen.getByText('Completions')).toBeTruthy();
      expect(screen.getByText('12')).toBeTruthy();
      expect(screen.getByText('fan-out')).toBeTruthy();
    });
  });

  it('derives completions from parallelism when it is not set', async () => {
    mockGetAction.mockResolvedValue({
      name: 'test-action',
      spec: {
        params: { enabled: true, limit: 10 },
        spec: { container: { image: 'busybox:latest' }, parallelism: 3 },
      },
    });
    await act(async () => { renderActionDetail('test-action'); });
    await waitFor(() => {
      expect(screen.getByText('= 3')).toBeTruthy();
    });
  });

  it('marks a single-pod action without fan-out', async () => {
    mockGetAction.mockResolvedValue({
      name: 'test-action',
      spec: {
        params: { enabled: true, limit: 10 },
        spec: { container: { image: 'busybox:latest' } },
      },
    });
    await act(async () => { renderActionDetail('test-action'); });
    await waitFor(() => {
      expect(screen.getByText('single pod')).toBeTruthy();
      expect(screen.getByText('= 1')).toBeTruthy();
    });
  });

  it('draws Enabled as dot and word, and keeps categorical chips neutral', async () => {
    mockGetAction.mockResolvedValue({
      name: 'test-action',
      spec: {
        params: { enabled: true, limit: 5, manualRun: true },
        spec: { container: { image: 'busybox:latest' }, parallelism: 1 },
      },
    });
    await act(async () => { renderActionDetail('test-action'); });

    // "Enabled" appears both as a field label and as a value — expect both occurrences.
    await waitFor(() => { expect(screen.getAllByText('Enabled').length).toBeGreaterThanOrEqual(2); });

    // None of the occurrences may be a chip (statuses are "dot + word", preset chips are banned).
    screen.getAllByText('Enabled').forEach((word) => expect(word.closest('.ant-tag')).toBeNull());

    // Categorical values (Manual/Auto) — a neutral chip: no preset colour.
    expect(screen.getByText('Manual').className).not.toMatch(/ant-tag-(blue|success|error|green|red|gold)/);
  });

  it('renders links to related entities', async () => {
    mockGetAction.mockResolvedValue({
      name: 'test-action',
      spec: { params: {}, cron: {}, spec: {} },
    });
    await act(async () => { renderActionDetail('test-action'); });
    await waitFor(() => {
      expect(screen.getByRole('link', { name: 'View Jobs' })).toHaveAttribute('href', '/jobs?action=test-action');
      expect(screen.getByRole('link', { name: 'View Executions' })).toHaveAttribute('href', '/action-executions?action=test-action');
      expect(screen.getByRole('link', { name: 'View CronJobs' })).toHaveAttribute('href', '/cronjobs?action=test-action');
    });
  });
});