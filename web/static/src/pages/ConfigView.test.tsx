/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, act, fireEvent } from '@testing-library/react';
import { ConfigView } from './ConfigView';

const mockGetConfig = vi.fn();

vi.mock('../api/client', () => ({
  apiClient: {
    getConfig: (...args: unknown[]) => mockGetConfig(...args),
  },
}));

// Combined GET /config response: microservice config, the YAML document separator, then Actions.
const combinedConfig = [
  'server:',
  '  Port: 8080',
  '---',
  '',
  'demo-action:',
  '  spec:',
  '    enabled: true',
].join('\n');

function renderConfigView() {
  return render(<ConfigView />);
}

// ConfigView renders the server configuration report and shows a readable fallback when the
// API call fails, instead of an empty screen.
describe('ConfigView', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockGetConfig.mockResolvedValue(combinedConfig);
  });

  // GET /config returns the microservice config and Actions in one document; the page splits it
  // into two tabs with Actions first, because operators open this page to inspect Actions and
  // must not scroll past the config blob to find them.
  it('shows Actions first and microservice configuration in the second tab', async () => {
    await act(async () => { renderConfigView(); });

    await waitFor(() => {
      expect(screen.getByRole('heading', { name: 'Configuration' })).toBeTruthy();
    });

    const actionsTab = screen.getByRole('tab', { name: 'Actions' });
    const configTab = screen.getByRole('tab', { name: 'Configuration' });
    expect(actionsTab.getAttribute('aria-selected')).toBe('true');
    expect(configTab.getAttribute('aria-selected')).toBe('false');

    // The active Actions tab carries only the Actions section, the config section is not shown.
    expect(screen.getByText(/demo-action:/)).toBeTruthy();
    expect(screen.queryByText(/Port: 8080/)).toBeNull();

    fireEvent.click(configTab);

    await waitFor(() => {
      expect(screen.getByText(/Port: 8080/)).toBeTruthy();
    });
    // Switching tabs must not leak the Actions blob into the Configuration tab.
    expect(screen.queryByText(/demo-action:/)).not.toBeVisible();
  });

  // A document without the section separator (old backend or a stub response) must not lose the
  // data: everything stays in the Configuration tab and Actions renders a dash.
  it('treats a document without the section separator as configuration only', async () => {
    mockGetConfig.mockResolvedValue('version: 1.0.0');

    await act(async () => { renderConfigView(); });
    await screen.findByRole('tab', { name: 'Actions' });

    expect(screen.getByText('-')).toBeTruthy();

    fireEvent.click(screen.getByRole('tab', { name: 'Configuration' }));

    await waitFor(() => {
      expect(screen.getByText('version: 1.0.0')).toBeTruthy();
    });
  });

  it('shows fallback on API error', async () => {
    mockGetConfig.mockRejectedValue(new Error('API error'));
    await act(async () => { renderConfigView(); });
    await waitFor(() => {
      expect(screen.getByText('Failed to load configuration')).toBeTruthy();
    });
  });
});
