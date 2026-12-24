/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, act, fireEvent } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { Actions } from './Actions';

const mockGetActions = vi.fn();

vi.mock('../api/client', () => ({
  apiClient: {
    getActions: (...args: unknown[]) => mockGetActions(...args),
  },
}));

function renderActions() {
  return render(
    <MemoryRouter initialEntries={['/actions']}>
      <Routes>
        <Route path="/actions" element={<Actions />} />
        <Route path="/actions/:name" element={<div>Action detail page</div>} />
      </Routes>
    </MemoryRouter>
  );
}

const emptyPage = { items: [], total: 0, page: 1, page_size: 20 };

// Actions lists Actions with the enabled filter and paging; raw K8s-shaped objects and nameless
// entries are tolerated instead of crashing the page, and a row opens the action on click.
describe('Actions', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    // usePageSize stores the page size in sessionStorage (in jsdom it is shared per file).
    sessionStorage.clear();
  });

  it('renders loading state initially', async () => {
    mockGetActions.mockResolvedValue(emptyPage);
    await act(async () => { renderActions(); });
    await waitFor(() => { expect(screen.getByRole('heading', { name: 'Actions' })).toBeTruthy(); });
  });

  it('does not crash on API error', async () => {
    mockGetActions.mockRejectedValue(new Error('API error'));
    await act(async () => { renderActions(); });
    await waitFor(() => { expect(screen.getByRole('heading', { name: 'Actions' })).toBeTruthy(); });
  });

  it('reloads the list when the page size changes', async () => {
    mockGetActions.mockResolvedValue({
      items: [{ name: 'test-action', spec: { params: { enabled: true } } }],
      total: 100,
      page: 1,
      page_size: 20,
    });

    await act(async () => { renderActions(); });
    await waitFor(() => expect(screen.getByText('test-action')).toBeTruthy());

    // changing the page size must re-fetch the data,
    // not just change the number in the selector.
    fireEvent.mouseDown(document.querySelector('.ant-pagination-options .ant-select-selector')!);
    fireEvent.click(await screen.findByText('50 / page'));

    await waitFor(() => {
      expect(mockGetActions).toHaveBeenLastCalledWith(
        expect.objectContaining({ page: 1, page_size: 50 }),
        expect.anything(),
      );
    });
  });

  it('renders actions list', async () => {
    mockGetActions.mockResolvedValue({
      items: [
        {
          name: 'test-action',
          spec: {
            params: { enabled: true, limit: 5, manualRun: false },
            cron: { schedule: '*/5 * * * *' },
            spec: { container: { image: 'busybox:latest' } },
          },
        },
        {
          name: 'disabled-action',
          spec: {
            params: { enabled: false, limit: 10, manualRun: true },
          },
        },
      ],
      total: 2,
      page: 1,
      page_size: 20,
    });
    await act(async () => { renderActions(); });
    await waitFor(() => {
      expect(screen.getByText('test-action')).toBeTruthy();
      expect(screen.getByText('disabled-action')).toBeTruthy();
    });
  });

  it('does not crash when backend returns raw K8s action objects (metadata.name)', async () => {
    // Reproduces a contract desync: the backend returned raw K8s objects,
    // where metadata.name sits instead of the flat { name, spec }.
    mockGetActions.mockResolvedValue({
      items: [
        {
          metadata: { name: 'raw-action' },
          spec: {
            params: { enabled: true, limit: 5 },
          },
        },
      ],
      total: 1,
      page: 1,
      page_size: 20,
    });

    await act(async () => { renderActions(); });

    await waitFor(() => {
      // The app must not crash with a white screen — the header is rendered.
      expect(screen.getByRole('heading', { name: 'Actions' })).toBeTruthy();
    });
  });

  it('does not crash when backend returns object without name', async () => {
    mockGetActions.mockResolvedValue({
      items: [
        {
          spec: { params: { enabled: true } },
        },
      ],
      total: 1,
      page: 1,
      page_size: 20,
    });

    await act(async () => { renderActions(); });

    await waitFor(() => {
      expect(screen.getByRole('heading', { name: 'Actions' })).toBeTruthy();
    });
  });

  it('requests actions with empty filters initially', async () => {
    mockGetActions.mockResolvedValue(emptyPage);

    await act(async () => { renderActions(); });

    await waitFor(() => {
      expect(mockGetActions).toHaveBeenCalledWith({ enabled: undefined, page: 1, page_size: 20 }, expect.any(AbortSignal));
    });
  });

  it('reloads with enabled filter when a value is selected', async () => {
    mockGetActions.mockResolvedValue(emptyPage);

    await act(async () => { renderActions(); });
    await waitFor(() => expect(mockGetActions).toHaveBeenCalled());

    fireEvent.mouseDown(
      screen.getByText('Enabled', { selector: '.ant-select-selection-placeholder' }).closest('.ant-select-selector')!,
    );
    fireEvent.click(await screen.findByText('Disabled', { selector: '.ant-select-item-option-content' }));

    await waitFor(() => {
      expect(mockGetActions).toHaveBeenLastCalledWith({ enabled: false, page: 1, page_size: 20 }, expect.any(AbortSignal));
    });
  });

  it('opens the action when the row itself is clicked', async () => {
    mockGetActions.mockResolvedValue({
      items: [{ name: 'test-action', spec: { params: { enabled: true, limit: 5 } } }],
      total: 1,
      page: 1,
      page_size: 20,
    });

    await act(async () => { renderActions(); });
    await waitFor(() => expect(screen.getByText('test-action')).toBeTruthy());

    // A mouse click on the row leads to the same place as the link in the Name column.
    fireEvent.click(screen.getByText('test-action').closest('tr')!);

    expect(await screen.findByText('Action detail page')).toBeTruthy();
  });
});
