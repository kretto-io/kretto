/// <reference types="vitest" />

import { describe, it, expect, vi, afterEach } from 'vitest';

// basePath is computed at module level, so each scenario imports it anew
async function loadBasePath(setup: () => void) {
  vi.resetModules();
  document.head.innerHTML = '';

  setup();

  return import('./basePath');
}

// basePath derives the router base and asset prefix from the <base href> the server injects,
// so the SPA works both at the root and behind an ingress prefix.
describe('basePath', () => {
  afterEach(() => {
    document.head.innerHTML = '';
  });

  it('takes the base from the <base href> the server injects', async () => {
    const { routerBasename, apiPath } = await loadBasePath(() => {
      document.head.innerHTML = '<base href="/dispatcher/">';
    });

    expect(routerBasename).toBe('/dispatcher');
    expect(apiPath('/api/v1/jobs')).toBe('/dispatcher/api/v1/jobs');
  });

  it('sets no basename and no path prefix for the root', async () => {
    const { routerBasename, apiPath } = await loadBasePath(() => {
      document.head.innerHTML = '<base href="/">';
    });

    expect(routerBasename).toBeUndefined();
    expect(apiPath('/api/v1/jobs')).toBe('/api/v1/jobs');
  });

  it('parses an absolute <base href>', async () => {
    const { routerBasename } = await loadBasePath(() => {
      document.head.innerHTML = '<base href="https://dispatcher.example.com/edge/">';
    });

    expect(routerBasename).toBe('/edge');
  });

  it('treats the root as the base without <base> (Vite dev mode)', async () => {
    const { routerBasename, apiPath } = await loadBasePath(() => {});

    expect(routerBasename).toBeUndefined();
    expect(apiPath('/api/v1/jobs')).toBe('/api/v1/jobs');
  });
});
