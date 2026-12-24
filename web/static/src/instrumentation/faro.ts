import { apiClient } from '../api/client';

/**
 * Initialises Faro when the server returned a non-empty `faro_url`.
 *
 * The SDK + instrumentations (~225 KB of minified JS) are loaded via dynamic import
 * AFTER the config check: on environments without Faro this chunk is never downloaded, and on
 * environments with Faro it is not part of the initial bundle and does not delay the first paint.
 *
 * The contract for the caller has not changed: `initFaro()` can still be
 * called without await (as in `main.tsx`) — telemetry errors do not affect the UI.
 */
export async function initFaro(): Promise<void> {
  const cfg = await apiClient.getFrontendConfig().catch(() => null);
  if (!cfg?.faro_url) {
    return;
  }

  const { setupFaro } = await import('./faroSetup');
  setupFaro(cfg);
}
