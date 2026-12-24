import { useEffect, useState } from 'react';
import { apiClient } from '../api/client';
import type { AuthStatus } from '../types';

/**
 * Authentication status for the application shell (`GET /api/v1/auth/status`).
 *
 * The shell needs a single flag — `enabled` ("is web-auth on"): with no configured credentials
 * and no external provider the server has nothing to clear on sign-out (`/api/v1/auth/logout`
 * clears a missing cookie), and the login page redirects straight to `/` — the `Logout` item
 * in the user menu would be an empty button.
 *
 * `null` — no response yet or it failed: the consumer does not show logout until
 * auth is confirmed to be enabled. A request error does not break the shell: the login page
 * and route protection are handled by `ProtectedRoute` in `App.tsx`, not by this hook.
 */
export function useAuthStatus(): AuthStatus | null {
  const [status, setStatus] = useState<AuthStatus | null>(null);

  useEffect(() => {
    let cancelled = false;

    apiClient
      .getAuthStatus()
      .then((s) => {
        if (!cancelled) setStatus(s);
      })
      .catch(() => {
        if (!cancelled) setStatus(null);
      });

    return () => {
      cancelled = true;
    };
  }, []);

  return status;
}
