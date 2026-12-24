/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, act, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { ConfigProvider } from 'antd';
import { MainLayout } from './MainLayout';

const mockLogout = vi.fn();
const mockGetFrontendConfig = vi.fn();
const mockGetStatuses = vi.fn();
const mockGetAuthStatus = vi.fn();

/**
 * jsdom cannot navigate addresses: `window.location.assign` is replaced with a spy —
 * both the local sign-out and the external one (IdP/proxy) go through it.
 */
const mockAssign = vi.fn();

vi.mock('../api/client', () => ({
  apiClient: {
    logout: (...args: unknown[]) => mockLogout(...args),
    getFrontendConfig: (...args: unknown[]) => mockGetFrontendConfig(...args),
    getStatuses: (...args: unknown[]) => mockGetStatuses(...args),
    getAuthStatus: (...args: unknown[]) => mockGetAuthStatus(...args),
  },
}));

function renderLayout(initialPath = '/') {
  return render(
    <ConfigProvider>
      <MemoryRouter initialEntries={[initialPath]}>
        <Routes>
          <Route element={<MainLayout />}>
            <Route path="/" element={<div>Dashboard page</div>} />
            <Route path="/jobs" element={<div>Jobs page</div>} />
            <Route path="/jobs/:name" element={<div>Job detail page</div>} />
            <Route path="/queue" element={<div>Queue jobs page</div>} />
          </Route>
        </Routes>
      </MemoryRouter>
    </ConfigProvider>
  );
}

/**
 * A menu item by label: the accessible name of `menuitem` includes the icon's `aria-label`
 * (`appstore Jobs`), so we look it up by visible text.
 */
function getMenuItem(label: string) {
  const item = screen.getAllByRole('menuitem').find((node) => node.textContent?.trim() === label);
  if (!item) throw new Error(`Menu item not found: ${label}`);
  return item;
}

// MainLayout is the app shell: navigation, breadcrumbs, rail status and version, logout and
// the hidden-but-routable pages are pinned here so the shell keeps its layout and routing
// contract.
describe('MainLayout', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockAssign.mockReset();
    Object.defineProperty(window, 'location', {
      configurable: true,
      writable: true,
      value: { assign: mockAssign, pathname: '/', search: '', href: 'http://localhost/', origin: 'http://localhost' },
    });
    // Local sign-out by default: the server does not report an external address
    mockLogout.mockResolvedValue({ authenticated: false });
    // The default environment profile has web-auth enabled: Logout is available.
    mockGetAuthStatus.mockResolvedValue({ enabled: true, authenticated: true });
    mockGetFrontendConfig.mockResolvedValue({
      faro_url: '',
      faro_environment: 'production',
      version: '1.2.3',
      commit: 'abc123',
      build_time: '2026-08-21T07:34:52Z',
    });
    mockGetStatuses.mockResolvedValue({
      components: { dispatcher: 'healthy', k8s_controller: 'unhealthy' },
      overall: 'unhealthy',
      redis: { state: 'serving', checked_at: '2026-10-12T11:00:00Z' },
    });
  });

  it('renders navigation menu and nested route content', async () => {
    await act(async () => {
      renderLayout('/');
    });

    // The breadcrumbs in the header carry the same labels, so the menu is looked up by role.
    expect(getMenuItem('Dashboard')).toBeTruthy();
    expect(getMenuItem('Jobs')).toBeTruthy();
    expect(getMenuItem('Configuration')).toBeTruthy();
    expect(screen.getByText('Dashboard page')).toBeTruthy();
  });

  it('navigates when a menu item is clicked', async () => {
    const user = userEvent.setup();
    renderLayout('/');

    await user.click(getMenuItem('Jobs'));

    expect(screen.getByText('Jobs page')).toBeTruthy();
  });

  it('keeps the parent menu item selected on a detail sub-route', async () => {
    await act(async () => {
      renderLayout('/jobs/job-1');
    });

    expect(screen.getByText('Job detail page')).toBeTruthy();
    const jobsItem = getMenuItem('Jobs');
    expect(jobsItem?.className).toContain('ant-menu-item-selected');
  });

  it('logs out and returns to the console login page', async () => {
    const user = userEvent.setup();
    renderLayout('/');

    const userButton = screen.getByRole('button', { name: /user/i });
    await user.click(userButton);

    const logoutItem = await screen.findByText('Logout');
    await user.click(logoutItem);

    expect(mockLogout).toHaveBeenCalled();
    await waitFor(() => {
      expect(mockAssign).toHaveBeenCalledWith('/login');
    });
  });

  /**
   * External sign-out (C3): when the server sends logoutURL, the browser goes to the IdP/proxy
   * rather than the console login page — otherwise the provider session stays alive.
   */
  it('follows the server logoutURL when an external logout is configured', async () => {
    mockLogout.mockResolvedValue({ authenticated: false, logoutURL: 'https://idp.example/logout' });

    const user = userEvent.setup();
    renderLayout('/');

    await user.click(screen.getByRole('button', { name: /user/i }));
    await user.click(await screen.findByText('Logout'));

    await waitFor(() => {
      expect(mockAssign).toHaveBeenCalledWith('https://idp.example/logout');
    });
  });

  it('renders the kretto brand with version in the rail', async () => {
    await act(async () => {
      renderLayout('/');
    });

    expect(screen.getByText('kretto')).toBeTruthy();
    // The version tag is printed as is: "1.2.3", without a "v" prefix.
    expect(await screen.findByText('1.2.3')).toBeTruthy();
  });

  it('shows the redis and k8s readout in the rail footer', async () => {
    await act(async () => {
      renderLayout('/');
    });

    expect(await screen.findByText('redis')).toBeTruthy();
    expect(screen.getByText('k8s')).toBeTruthy();
    // redis: the `redis` section = serving → "ok"; k8s: the `k8s_controller` health component → the status word.
    expect(screen.getByText('ok')).toBeTruthy();
    expect(screen.getByText('unhealthy')).toBeTruthy();
  });

  it('labels an unavailable redis as "unavailable" (not just "error")', async () => {
    mockGetStatuses.mockResolvedValue({
      components: { dispatcher: 'healthy' },
      overall: 'healthy',
      redis: {
        state: 'unreachable',
        checked_at: '2026-10-12T11:00:00Z',
        reason: 'connection refused',
      },
    });

    await act(async () => {
      renderLayout('/');
    });

    expect(await screen.findByText('unavailable')).toBeTruthy();
  });

  it('falls back to n/a when the server reports neither components nor redis (older backend)', async () => {
    mockGetStatuses.mockResolvedValue({ components: {}, overall: 'healthy' });

    await act(async () => {
      renderLayout('/');
    });

    // Both indicators are neutral: no data — no alarm (not a red error).
    expect(await screen.findAllByText('n/a')).toHaveLength(2);
  });

  it('shows breadcrumbs with a clickable section on a detail route', async () => {
    await act(async () => {
      renderLayout('/jobs/job-1');
    });

    expect(screen.getByText('job-1')).toBeTruthy();
    expect(screen.getByRole('link', { name: 'Jobs' })).toBeTruthy();
    // The current screen is not a link: otherwise hover would highlight navigation that is not there.
    expect(screen.queryByRole('link', { name: 'job-1' })).toBeNull();
    expect(screen.getByText('job-1').getAttribute('aria-current')).toBe('page');
  });

  it('does not render breadcrumbs on a section root (duplicate of the screen title)', async () => {
    await act(async () => {
      renderLayout('/jobs');
    });

    // A section root: the page H1 already gives the title, and the single crumb would link to itself.
    expect(screen.queryByRole('navigation', { name: 'Breadcrumbs' })).toBeNull();
  });

  it('keeps the shell header free of the auto-refresh indicator', async () => {
    await act(async () => {
      renderLayout('/');
    });

    // The auto-refresh interval is shown by the Refresh group on the page itself, not the shell header.
    expect(screen.queryByText(/auto-refresh/i)).toBeNull();
  });

  it('keeps the product menu order and puts the queues group last', async () => {
    await act(async () => {
      renderLayout('/');
    });

    // Queues are one block at the very bottom of the menu: the main queue (Queue Jobs), delayed and dead
    // letter; the working sections (CronJobs, Actions, Action Executions, Configuration) are above.
    expect(screen.getAllByRole('menuitem').map((item) => item.textContent?.trim())).toEqual([
      'Dashboard',
      'Jobs',
      'CronJobs',
      'Actions',
      'Action Executions',
      'Configuration',
      'Queue Jobs',
      'Delayed Messages',
      'Dead Letter Queue',
    ]);
    // The block heading is a group label, not a menu item.
    expect(screen.getByText('Queues')).toBeTruthy();
  });

  it('navigates to the main queue list from the menu', async () => {
    const user = userEvent.setup();
    renderLayout('/');

    await user.click(getMenuItem('Queue Jobs'));

    // The main queue opens as a message list, like DLQ and Delayed Messages.
    expect(screen.getByText('Queue jobs page')).toBeTruthy();
    expect(getMenuItem('Queue Jobs')?.className).toContain('ant-menu-item-selected');
  });

  // Debug is a diagnostics route without a menu item: it must stay reachable by direct URL,
  // but never appear in the navigation rail.
  it('keeps the hidden Debug page out of the menu', async () => {
    await act(async () => {
      renderLayout('/');
    });

    expect(screen.queryByRole('menuitem', { name: 'Debug' })).toBeNull();
  });

  /**
   * Without credentials and an external provider (`/api/v1/auth/status` → `enabled=false`) there is
   * nowhere to sign out to: the server has nothing to clear, and `/login` returns to `/` immediately.
   * The `Logout` item in the user menu would be an empty button.
   */
  it('hides Logout when web auth is not configured', async () => {
    mockGetAuthStatus.mockResolvedValue({ enabled: false, authenticated: true });

    const user = userEvent.setup();
    renderLayout('/');

    await waitFor(() => {
      expect(mockGetAuthStatus).toHaveBeenCalled();
    });

    await user.click(screen.getByRole('button', { name: /user/i }));

    // The theme stays available — it is the only menu item without auth.
    expect(await screen.findByText('Dark Mode')).toBeTruthy();
    expect(screen.queryByText('Logout')).toBeNull();
  });

  /**
   * The shell is limited to the window height: otherwise a long list (100 AE records) grows the document,
   * `Sider` stretches with it and the left menu scrolls away with the page:
   * the rail is exactly 100vh, the footer is visible without scrolling.
   */
  it('keeps the app shell at viewport height and scrolls only the content', async () => {
    await act(async () => {
      renderLayout('/');
    });

    const shell = document.querySelector('.ant-layout') as HTMLElement | null;
    // jsdom recalculates `100vh` into window pixels, so we check the declared value.
    expect(shell?.style.height).toBe('100vh');
    expect(shell?.style.overflow).toBe('hidden');
    expect(document.querySelector('.ant-layout-content')).toHaveStyle({ overflow: 'auto' });
  });

  /**
   * The readout dot sits at the left edge of the rail: the tooltip must open to the right.
   * With the default `top` ("redis: <reason>") it was centred over the dot and went
   * past the left edge of the screen.
   */
  it('opens the rail status tooltip to the right so it stays on screen', async () => {
    const user = userEvent.setup();
    renderLayout('/');

    const dot = await waitFor(() => {
      const dots = document.querySelectorAll('.app-dot');
      expect(dots.length).toBeGreaterThan(0);

      return dots[0] as HTMLElement;
    });

    await user.hover(dot);

    await waitFor(() => {
      expect(document.querySelector('.ant-tooltip-placement-right')).toBeTruthy();
    });
  });
});