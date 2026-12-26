/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, act } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router-dom';
import { ConfigProvider, message } from 'antd';
import { Login } from './Login';
import { ApiError } from '../api/client';

const mockLogin = vi.fn();
const mockGetAuthStatus = vi.fn();
const mockGetAuthProviders = vi.fn();

vi.mock('../api/client', async () => {
  const actual = await vi.importActual<typeof import('../api/client')>('../api/client');

  return {
    // ApiError is the real class: Login distinguishes refusals via instanceof
    ApiError: actual.ApiError,
    apiClient: {
      login: (...args: unknown[]) => mockLogin(...args),
      getAuthStatus: (...args: unknown[]) => mockGetAuthStatus(...args),
      getAuthProviders: (...args: unknown[]) => mockGetAuthProviders(...args),
    },
  };
});

const mockNavigate = vi.fn();
vi.mock('react-router-dom', async () => {
  const actual = await vi.importActual('react-router-dom');
  return {
    ...actual,
    useNavigate: () => mockNavigate,
  };
});

async function renderLogin(initialEntry = '/login') {
  await act(async () => {
    render(
      <ConfigProvider>
        <MemoryRouter initialEntries={[initialEntry]}>
          <Login />
        </MemoryRouter>
      </ConfigProvider>
    );
  });
}

/** Submits the login form (auth is on, no session — the form is already on screen). */
async function submitLogin(username: string, password: string) {
  const user = userEvent.setup();
  await user.type(await screen.findByPlaceholderText('Username'), username);
  await user.type(screen.getByPlaceholderText('Password'), password);
  await user.click(screen.getByRole('button', { name: /Sign In/i }));
}

/**
 * The text of the latest toast. antd renders message in its own portal, and closed
 * toasts of previous tests may still be animating — so we check the last one.
 */
function lastToastText(): string {
  const notices = document.querySelectorAll('.ant-message-notice');
  const last = notices[notices.length - 1];

  return last?.textContent ?? '';
}

/**
 * jsdom cannot navigate addresses: `window.location.assign` is replaced with a spy —
 * both the provider button and the external logout go through it.
 */
const mockAssign = vi.fn();

beforeEach(async () => {
  mockAssign.mockReset();
  // antd toasts live in a shared document portal: without a reset the "tail" of the previous test
  // gets into the current check.
  await act(async () => {
    message.destroy();
  });
  // Portal nodes live until the animation ends: remove them by hand, otherwise lastToastText()
  // will see the previous test's toast.
  document.querySelectorAll('.ant-message-notice').forEach((node) => node.remove());
  Object.defineProperty(window, 'location', {
    configurable: true,
    writable: true,
    value: {
      assign: mockAssign,
      pathname: '/login',
      search: '',
      href: 'http://localhost/login',
      origin: 'http://localhost',
    },
});
});


// Login handles the password form: a successful login navigates, invalid credentials show the
// server message, a 429 shows the Retry-After pause, and an already-authenticated or auth-off
// session goes home.
describe('Login', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    sessionStorage.clear();
    // By default auth is on, no session — show the form
    mockGetAuthStatus.mockResolvedValue({ enabled: true, authenticated: false });
    // OSS behaviour: no providers, password sign-in only
    mockGetAuthProviders.mockResolvedValue({ providers: [], passwordEnabled: true });
  });

  it('shows the login form when auth is required and not authenticated', async () => {
    await renderLogin();

    expect(await screen.findByPlaceholderText('Username')).toBeTruthy();
    expect(screen.getByPlaceholderText('Password')).toBeTruthy();
  });

  it('calls login with credentials and navigates on success', async () => {
    mockLogin.mockResolvedValue(undefined);

    const user = userEvent.setup();
    await renderLogin();

    const username = await screen.findByPlaceholderText('Username');
    const password = screen.getByPlaceholderText('Password');
    const signIn = screen.getByRole('button', { name: /Sign In/i });

    await user.type(username, 'admin');
    await user.type(password, 'secret');
    await user.click(signIn);

    await waitFor(() => {
      expect(mockLogin).toHaveBeenCalledWith('admin', 'secret');
      expect(mockNavigate).toHaveBeenCalledWith('/', { replace: true });
    });
  });

  it('shows error and does not navigate when credentials are invalid', async () => {
    mockLogin.mockRejectedValue(new ApiError('Invalid credentials', 401));

    const user = userEvent.setup();
    await renderLogin();

    const username = await screen.findByPlaceholderText('Username');
    const password = screen.getByPlaceholderText('Password');
    const signIn = screen.getByRole('button', { name: /Sign In/i });

    await user.type(username, 'admin');
    await user.type(password, 'wrong');
    await user.click(signIn);

    await waitFor(() => {
      expect(screen.getByText('Invalid credentials')).toBeTruthy();
      expect(mockNavigate).not.toHaveBeenCalled();
    });
  });

  it('reports the login rate limit with the Retry-After pause instead of invalid credentials', async () => {
    mockLogin.mockRejectedValue(
      new ApiError('Too many login attempts, try again later', 429, 30),
    );

    await renderLogin();
    await submitLogin('admin', 'secret');

    await waitFor(() => {
      expect(lastToastText()).toBe('Too many login attempts, try again in ~30s');
      expect(mockNavigate).not.toHaveBeenCalled();
    });
  });

  it('reports the login rate limit when Retry-After is missing', async () => {
    mockLogin.mockRejectedValue(new ApiError('Too many login attempts, try again later', 429));

    await renderLogin();
    await submitLogin('admin', 'secret');

    await waitFor(() => {
      expect(lastToastText()).toBe('Too many login attempts, try again later');
    });
  });

  it('shows the server text for other login failures', async () => {
    mockLogin.mockRejectedValue(new ApiError('Auth is not configured', 404));

    await renderLogin();
    await submitLogin('admin', 'secret');

    await waitFor(() => {
      expect(lastToastText()).toBe('Login failed: Auth is not configured');
    });
  });

  it('shows the network error text when the login request fails', async () => {
    mockLogin.mockRejectedValue(new Error('Failed to fetch'));

    await renderLogin();
    await submitLogin('admin', 'secret');

    await waitFor(() => {
      expect(lastToastText()).toBe('Login failed: Failed to fetch');
    });
  });

  it('navigates home when auth is disabled', async () => {
    mockGetAuthStatus.mockResolvedValue({ enabled: false, authenticated: true });

    await renderLogin();

    await waitFor(() => {
      expect(mockNavigate).toHaveBeenCalledWith('/', { replace: true });
    });
  });

  it('navigates home when already authenticated', async () => {
    mockGetAuthStatus.mockResolvedValue({ enabled: true, authenticated: true });

    await renderLogin();

    await waitFor(() => {
      expect(mockNavigate).toHaveBeenCalledWith('/', { replace: true });
    });
  });


  // sign-in methods (C2): the provider buttons and password availability come from the API; an
  // external provider hands the browser over with `rd`, the password form disappears when the
  // server disables it, and `?auth_error=` is explained instead of showing a bare code.
  describe('sign-in methods (C2)', () => {

  /**
   * Sign-in methods come from the API (C2): a server without sign-in methods is silent about them,
   * a server with a provider returns the provider and the password availability flag. The UI does not know which build it is.
   */
  it('shows a provider button and hands the browser over with rd', async () => {
    mockGetAuthProviders.mockResolvedValue({
      providers: [{ id: 'oidc', name: 'Keycloak', loginURL: '/api/v1/auth/providers/oidc/login' }],
      passwordEnabled: true,
    });

    const user = userEvent.setup();
    await renderLogin();

    const ssoButton = await screen.findByRole('button', { name: /Sign in with Keycloak/i });
    await user.click(ssoButton);

    // rd — the login page path is replaced by the console root, otherwise after sign-in we return here
    expect(mockAssign).toHaveBeenCalledWith('/api/v1/auth/providers/oidc/login?rd=%2F');
    // The password stays available: local sign-in is kept as break-glass
    expect(screen.getByPlaceholderText('Password')).toBeTruthy();
  });

  it('hides the password form when the server disables it', async () => {
    mockGetAuthProviders.mockResolvedValue({
      providers: [{ id: 'oidc', name: 'Keycloak', loginURL: '/api/v1/auth/providers/oidc/login' }],
      passwordEnabled: false,
    });

    await renderLogin();

    expect(await screen.findByRole('button', { name: /Sign in with Keycloak/i })).toBeTruthy();
    expect(screen.queryByPlaceholderText('Password')).toBeNull();
    expect(screen.queryByRole('button', { name: /^Sign In$/i })).toBeNull();
  });

  it('says so when neither a provider nor a password is available', async () => {
    mockGetAuthProviders.mockResolvedValue({ providers: [], passwordEnabled: false });

    await renderLogin();

    expect(await screen.findByText(/No sign-in methods are configured/i)).toBeTruthy();
    expect(screen.queryByPlaceholderText('Password')).toBeNull();
  });

  it('explains a provider failure that came back as ?auth_error=', async () => {
    await renderLogin('/login?auth_error=state_expired');

    await waitFor(() => {
      expect(lastToastText()).toBe('Sign-in session expired, please try again');
    });
  });

  it('falls back to a generic text for an unknown ?auth_error code', async () => {
    await renderLogin('/login?auth_error=something_new');

    await waitFor(() => {
      expect(lastToastText()).toBe('Sign-in failed, please try again');
    });
  });

  it('does not show an error toast on a plain login page', async () => {
    await renderLogin();

    await screen.findByPlaceholderText('Username');

    expect(lastToastText()).toBe('');
  });

  });
});