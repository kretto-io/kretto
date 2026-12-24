/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, fireEvent } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router-dom';
import { CreateJob } from './CreateJob';

const mockCreateJob = vi.fn();
const mockGetActions = vi.fn();

vi.mock('../api/client', () => ({
  apiClient: {
    createJob: (...args: unknown[]) => mockCreateJob(...args),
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

function renderCreateJob() {
  return render(
    <MemoryRouter>
      <CreateJob />
    </MemoryRouter>
  );
}

/** Job type is a choice from the Actions list only: open the select and pick an option from the dropdown. */
async function selectJobType(user: ReturnType<typeof userEvent.setup>, name = 'test-action') {
  await waitFor(() => expect(mockGetActions).toHaveBeenCalled());

  fireEvent.mouseDown(screen.getByText('Select an action').closest('.ant-select-selector')!);
  await user.click(await screen.findByText(name, { selector: '.ant-select-item-option-content' }));
}

async function fillRequiredFields(user: ReturnType<typeof userEvent.setup>) {
  await selectJobType(user);
  await user.type(screen.getByPlaceholderText('Unique job identifier'), 'job-1');
}

// CreateJob validates the form before the request (ID required and well-formed, action picked
// from the server list, JSON payload), reports a duplicate as "already accepted" instead of a
// new job, and navigates to /jobs only on success.
describe('CreateJob', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockGetActions.mockResolvedValue({
      items: [{ name: 'test-action' }],
      total: 1,
      page: 1,
      page_size: 20,
    });
  });

  it('shows validation error when ID is empty', async () => {
    const user = userEvent.setup();
    renderCreateJob();

    await selectJobType(user);
    await user.click(screen.getByRole('button', { name: /Create Job/i }));

    await waitFor(() => {
      expect(screen.getByText('Job ID is required')).toBeTruthy();
      expect(mockCreateJob).not.toHaveBeenCalled();
    });
  });

  it('does not call createJob when payload JSON is invalid', async () => {
    const user = userEvent.setup();
    renderCreateJob();

    await fillRequiredFields(user);
    const payloadInput = screen.getAllByPlaceholderText('{"key": "value"}')[0];
    await user.click(payloadInput);
    await user.paste('{invalid json');
    await user.click(screen.getByRole('button', { name: /Create Job/i }));

    await waitFor(() => {
      expect(screen.getByText('Invalid JSON in Payload field')).toBeTruthy();
      expect(mockCreateJob).not.toHaveBeenCalled();
    });
  });

  it('creates a job and navigates on success', async () => {
    mockCreateJob.mockResolvedValue({ id: 'job-1', status: 'queued' });

    const user = userEvent.setup();
    renderCreateJob();

    await fillRequiredFields(user);
    await user.click(screen.getByRole('button', { name: /Create Job/i }));

    await waitFor(() => {
      expect(mockCreateJob).toHaveBeenCalledWith({
        id: 'job-1',
        user_id: undefined,
        type: 'test-action',
        payload: undefined,
        meta: undefined,
      });
      expect(mockNavigate).toHaveBeenCalledWith('/jobs');
    });
  });

  // duplicate: true means "the id was already accepted, there will be no new execution" — the UI must not
  // say "Job created" (the acceptance contract).
  it('reports a duplicate instead of claiming a new job was created', async () => {
    mockCreateJob.mockResolvedValue({ id: 'job-1', status: 'queued', duplicate: true });

    const user = userEvent.setup();
    renderCreateJob();

    await fillRequiredFields(user);
    await user.click(screen.getByRole('button', { name: /Create Job/i }));

    await waitFor(() => {
      expect(screen.getByText(/was already accepted earlier/)).toBeTruthy();
      expect(mockNavigate).toHaveBeenCalledWith('/jobs');
    });
  });
  it('shows validation error when ID has invalid format', async () => {
    const user = userEvent.setup();
    renderCreateJob();

    await selectJobType(user);
    await user.type(screen.getByPlaceholderText('Unique job identifier'), 'ORDER-123');
    await user.click(screen.getByRole('button', { name: /Create Job/i }));

    await waitFor(() => {
      expect(
        screen.getByText('Only lowercase letters, digits and dashes; must start and end with a letter or digit')
      ).toBeTruthy();
      expect(mockCreateJob).not.toHaveBeenCalled();
    });
  });

  it('does not accept a job type typed by hand', async () => {
    const user = userEvent.setup();
    renderCreateJob();

    await waitFor(() => expect(mockGetActions).toHaveBeenCalled());

    // Type into the type field something that is not among the cluster Actions.
    fireEvent.mouseDown(screen.getByText('Select an action').closest('.ant-select-selector')!);
    await user.type(screen.getByRole('combobox'), 'custom-action');
    await user.keyboard('{Enter}');

    await user.type(screen.getByPlaceholderText('Unique job identifier'), 'job-1');
    await user.click(screen.getByRole('button', { name: /Create Job/i }));

    // Free text did not become a value: the form complains about the missing type, no request is sent.
    await waitFor(() => {
      expect(screen.getByText('Job type is required')).toBeTruthy();
      expect(mockCreateJob).not.toHaveBeenCalled();
    });
  });

});