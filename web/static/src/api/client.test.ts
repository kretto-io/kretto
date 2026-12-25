/// <reference types="vitest" />

import { describe, it, expect, beforeEach, vi } from 'vitest';
import { http, HttpResponse } from 'msw';
import { apiClient, ApiError } from './client';
import { server } from '../mocks/server';

type CapturedRequest = {
  url: string;
  method: string;
  headers: Record<string, string>;
  body: string | null;
};

async function captureRequest(request: Request): Promise<CapturedRequest> {
  return {
    url: new URL(request.url).pathname + new URL(request.url).search,
    method: request.method,
    headers: Object.fromEntries(
      [...request.headers.entries()].map(([k, v]) => [k.toLowerCase(), v]),
    ),
    body: request.body ? await request.clone().text() : null,
  };
}

/** Waits for the request to fail and returns the ApiError (otherwise the test fails with a clear reason). */
async function captureApiError(promise: Promise<unknown>): Promise<ApiError> {
  try {
    await promise;
  } catch (err) {
    if (err instanceof ApiError) {
      return err;
    }

    throw err;
  }

  throw new Error('expected the request to fail');
}

// ApiClient holds the HTTP contract with the backend: URLs, query params, Accept headers,
// credentials and error mapping. A silent change here breaks the UI against the real server,
// so MSW asserts the request the client actually sends.
describe('ApiClient (contract via MSW)', () => {
  beforeEach(() => {
    sessionStorage.clear();
    server.resetHandlers();
  });

  it('getStatuses sends Accept: application/json header', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.get('/statuses', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({ components: {}, overall: 'Healthy' });
      }),
    );

    const result = await apiClient.getStatuses();

    expect(result.overall).toBe('Healthy');
    expect(captured?.url).toBe('/statuses');
    expect(captured?.headers['accept']).toBe('application/json');
  });

  it('getConfig sends Accept: text/plain header', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.get('/config', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.text('version: 1.0.0\n');
      }),
    );

    const result = await apiClient.getConfig();

    expect(result).toBe('version: 1.0.0\n');
    expect(captured?.url).toBe('/config');
    expect(captured?.headers['accept']).toBe('text/plain');
  });

  it('getQueueLength uses query param type', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.get('/api/v1/queue/length', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({ queue_type: 'QueueJobs', length: 0, timestamp: '' });
      }),
    );

    const result = await apiClient.getQueueLength('QueueJobs');

    expect(result.queue_type).toBe('QueueJobs');
    expect(captured?.url).toContain('type=QueueJobs');
  });

  it('getJob requests /api/v1/jobs/:id', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.get('/api/v1/jobs/:id', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({ name: 'test-job', action: 'test' });
      }),
    );

    const job = await apiClient.getJob('test-job');

    expect(job.name).toBe('test-job');
    expect(captured?.url).toBe('/api/v1/jobs/test-job');
  });

  it('runCronJob POSTs to /api/v1/cronjobs/:name/run', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.post('/api/v1/cronjobs/:name/run', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({
          cronjob: 'cronjob-test-action',
          type: 'test-action',
          requestedAt: '2026-09-17T12:00:00Z',
          status: 'queued',
          message: 'CronJob successfully triggered',
        });
      }),
    );

    const result = await apiClient.runCronJob('cronjob-test-action');

    expect(result.type).toBe('test-action');
    expect(result.status).toBe('queued');
    expect(captured?.method).toBe('POST');
    expect(captured?.url).toBe('/api/v1/cronjobs/cronjob-test-action/run');
  });

  it('deleteJob sends DELETE request', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.delete('/api/v1/jobs/:id', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({});
      }),
    );

    await apiClient.deleteJob('test-job');

    expect(captured?.method).toBe('DELETE');
    expect(captured?.url).toBe('/api/v1/jobs/test-job');
  });

  it('createJob sends POST with JSON body', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.post('/api/v1/jobs', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({ id: 'new-job', status: 'queued' });
      }),
    );

    const result = await apiClient.createJob({
      id: 'new-job',
      user_id: 'user1',
      type: 'cronjob',
      payload: { key: 'value' },
      meta: { source: 'ui' },
    });

    expect(result.id).toBe('new-job');
    expect(captured?.method).toBe('POST');
    expect(captured?.url).toBe('/api/v1/jobs');
    expect(captured?.headers['content-type']).toBe('application/json');
    expect(captured?.body).toBe(
      JSON.stringify({
        id: 'new-job',
        user_id: 'user1',
        type: 'cronjob',
        payload: { key: 'value' },
        meta: { source: 'ui' },
      }),
    );
  });

  it('getDebugLimiter returns text from /debug/limiter', async () => {
    server.use(http.get('/debug/limiter', () => HttpResponse.text('limiter data')));

    const result = await apiClient.getDebugLimiter();

    expect(result).toBe('limiter data');
  });

  it('getDebugKubernetes returns text from /debug/kubernetes', async () => {
    server.use(http.get('/debug/kubernetes', () => HttpResponse.text('k8s data')));

    const result = await apiClient.getDebugKubernetes();

    expect(result).toBe('k8s data');
  });

  it('request sends credentials: include', async () => {
    // msw 3 normalises `credentials` in the handler's Request (it arrives as `same-origin`),
    // so the client contract is checked on the fetch call, while the answer comes from the normal handler.
    const fetchSpy = vi.spyOn(globalThis, 'fetch');

    try {
      await apiClient.getJobs();

      expect(fetchSpy).toHaveBeenCalled();
      const init = fetchSpy.mock.calls[0]?.[1] as RequestInit | undefined;
      expect(init?.credentials).toBe('include');
    } finally {
      fetchSpy.mockRestore();
    }
  });

  it('login POSTs credentials to /api/v1/auth/login', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.post('/api/v1/auth/login', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({ authenticated: true, username: 'admin' });
      }),
    );

    const ok = await apiClient.login('admin', 'secret');

    expect(ok).toBeUndefined();
    expect(captured?.method).toBe('POST');
    expect(captured?.url).toBe('/api/v1/auth/login');
    expect(captured?.headers['content-type']).toBe('application/json');
    expect(captured?.body).toBe(JSON.stringify({ username: 'admin', password: 'secret' }));
  });

  it('login throws ApiError with the server message on invalid credentials', async () => {
    server.use(
      http.post('/api/v1/auth/login', () =>
        HttpResponse.json(
          { error: 'Unauthorized', message: 'Invalid credentials', code: 401 },
          { status: 401 },
        ),
      ),
    );

    const err = await captureApiError(apiClient.login('admin', 'wrong'));

    expect(err.status).toBe(401);
    expect(err.message).toBe('Invalid credentials');
    expect(err.retryAfterSec).toBeUndefined();
  });

  it('login exposes 429 status and Retry-After when brute-force protection triggers', async () => {
    server.use(
      http.post('/api/v1/auth/login', () =>
        HttpResponse.json(
          { error: 'Too Many Requests', message: 'Too many login attempts, try again later', code: 429 },
          { status: 429, headers: { 'Retry-After': '42' } },
        ),
      ),
    );

    const err = await captureApiError(apiClient.login('admin', 'secret'));

    expect(err.status).toBe(429);
    expect(err.message).toBe('Too many login attempts, try again later');
    expect(err.retryAfterSec).toBe(42);
  });

  it('login parses Retry-After sent as an HTTP date', async () => {
    server.use(
      http.post('/api/v1/auth/login', () =>
        HttpResponse.json(
          { error: 'Too Many Requests', message: 'Too many login attempts, try again later', code: 429 },
          { status: 429, headers: { 'Retry-After': new Date(Date.now() + 60_000).toUTCString() } },
        ),
      ),
    );

    const err = await captureApiError(apiClient.login('admin', 'secret'));

    expect(err.retryAfterSec).toBeGreaterThan(50);
    expect(err.retryAfterSec).toBeLessThanOrEqual(60);
  });

  it('login falls back to the status text when the error body is not JSON', async () => {
    server.use(
      http.post('/api/v1/auth/login', () =>
        HttpResponse.text('gateway error', {
          status: 502,
          statusText: 'Bad Gateway',
          headers: { 'Retry-After': 'soon' },
        }),
      ),
    );

    const err = await captureApiError(apiClient.login('admin', 'secret'));

    expect(err.status).toBe(502);
    expect(err.message).toBe('Bad Gateway');
    expect(err.retryAfterSec).toBeUndefined();
  });

  it('getAuthStatus returns status from /api/v1/auth/status', async () => {
    server.use(
      http.get('/api/v1/auth/status', () =>
        HttpResponse.json({ enabled: true, authenticated: true, method: 'session', username: 'admin' }),
      ),
    );

    const status = await apiClient.getAuthStatus();

    expect(status).toEqual({ enabled: true, authenticated: true, method: 'session', username: 'admin' });
  });

  it('throws when server returns an error', async () => {
    server.use(
      http.get('/api/v1/jobs', () =>
        HttpResponse.json({ error: 'Bad Request', message: 'boom' }, { status: 400 }),
      ),
    );

    const err = await captureApiError(apiClient.getJobs());

    expect(err.status).toBe(400);
    expect(err.message).toBe('boom');
  });

  it('getActionExecutions sends action and state filters', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.get('/api/v1/action-executions', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({
          items: [{ name: 'exec-1', action: 'test-action', job_name: 'job-1', state: 'Succeeded' }],
          total: 1,
          page: 1,
          page_size: 20,
        });
      }),
    );

    const result = await apiClient.getActionExecutions({ action: 'test-action', state: 'Succeeded' });

    expect(result).toEqual({
      items: [{ name: 'exec-1', action: 'test-action', job_name: 'job-1', state: 'Succeeded' }],
      total: 1,
      page: 1,
      page_size: 20,
    });
    expect(captured?.url).toContain('action=test-action');
    expect(captured?.url).toContain('state=Succeeded');
  });

  it('getActionExecutions omits empty filters', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.get('/api/v1/action-executions', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({ items: [], total: 0, page: 1, page_size: 20 });
      }),
    );

    await apiClient.getActionExecutions();

    expect(captured?.url).toBe('/api/v1/action-executions');
  });

  it('getActionExecutions sends page and page_size params', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.get('/api/v1/action-executions', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({ items: [], total: 0, page: 2, page_size: 50 });
      }),
    );

    await apiClient.getActionExecutions({ page: 2, page_size: 50 });

    expect(captured?.url).toContain('page=2');
    expect(captured?.url).toContain('page_size=50');
  });

  it('getJobs sends action and state filters', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.get('/api/v1/jobs', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({
          items: [{ name: 'job-1', action: 'test-action', state: 'Succeeded', state_kube: 'Succeeded', started_at: '', duration: 0 }],
          total: 1,
          page: 1,
          page_size: 20,
        });
      }),
    );

    const result = await apiClient.getJobs({ action: 'test-action', state: 'Succeeded' });

    expect(result).toEqual({
      items: [{ name: 'job-1', action: 'test-action', state: 'Succeeded', state_kube: 'Succeeded', started_at: '', duration: 0 }],
      total: 1,
      page: 1,
      page_size: 20,
    });
    expect(captured?.url).toContain('action=test-action');
    expect(captured?.url).toContain('state=Succeeded');
  });

  it('getJobs omits empty filters', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.get('/api/v1/jobs', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({ items: [], total: 0, page: 1, page_size: 20 });
      }),
    );

    await apiClient.getJobs();

    expect(captured?.url).toBe('/api/v1/jobs');
  });

  it('getJobs sends id filter', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.get('/api/v1/jobs', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({ items: [], total: 0, page: 1, page_size: 20 });
      }),
    );

    await apiClient.getJobs({ id: 'job-123' });

    expect(captured?.url).toContain('id=job-123');
  });

  it('getJobs sends trigger filter', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.get('/api/v1/jobs', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({ items: [], total: 0, page: 1, page_size: 20 });
      }),
    );

    await apiClient.getJobs({ trigger: 'schedule' });

    expect(captured?.url).toContain('trigger=schedule');
  });

  it('getJobs sends page and page_size params', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.get('/api/v1/jobs', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({ items: [], total: 0, page: 2, page_size: 50 });
      }),
    );

    await apiClient.getJobs({ page: 2, page_size: 50 });

    expect(captured?.url).toContain('page=2');
    expect(captured?.url).toContain('page_size=50');
  });

  it('getCronJobs sends action and state filters', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.get('/api/v1/cronjobs', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({
          items: [{ name: 'cronjob-1', action: 'test-action', schedule: '* * * * *', suspend: false, last_schedule_time: '', state: 'Active' }],
          total: 1,
          page: 1,
          page_size: 20,
        });
      }),
    );

    const result = await apiClient.getCronJobs({ action: 'test-action', state: 'Active' });

    expect(result).toEqual({
      items: [{ name: 'cronjob-1', action: 'test-action', schedule: '* * * * *', suspend: false, last_schedule_time: '', state: 'Active' }],
      total: 1,
      page: 1,
      page_size: 20,
    });
    expect(captured?.url).toContain('action=test-action');
    expect(captured?.url).toContain('state=Active');
  });

  it('getCronJobs omits empty filters', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.get('/api/v1/cronjobs', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({ items: [], total: 0, page: 1, page_size: 20 });
      }),
    );

    await apiClient.getCronJobs();

    expect(captured?.url).toBe('/api/v1/cronjobs');
  });

  it('getCronJobs sends page and page_size params', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.get('/api/v1/cronjobs', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({ items: [], total: 0, page: 2, page_size: 50 });
      }),
    );

    await apiClient.getCronJobs({ page: 2, page_size: 50 });

    expect(captured?.url).toContain('page=2');
    expect(captured?.url).toContain('page_size=50');
  });

  it('getActions sends enabled filter', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.get('/api/v1/actions', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({
          items: [{ name: 'enabled-action', spec: { params: { enabled: true } } }],
          total: 1,
          page: 1,
          page_size: 20,
        });
      }),
    );

    const result = await apiClient.getActions({ enabled: true });

    expect(result).toEqual({
      items: [{ name: 'enabled-action', spec: { params: { enabled: true } } }],
      total: 1,
      page: 1,
      page_size: 20,
    });
    expect(captured?.url).toContain('enabled=true');
  });

  // The console shows the Action domain spec (image, schedule, params) in the list columns, so it
  // must ask for the full view explicitly: the list API serves the safe summary by default.
  it('getActions asks for the full view and omits empty filters', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.get('/api/v1/actions', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({ items: [], total: 0, page: 1, page_size: 20 });
      }),
    );

    await apiClient.getActions();

    expect(captured?.url).toBe('/api/v1/actions?view=full');
  });

  it('getActions sends page and page_size params', async () => {
    let captured: CapturedRequest | undefined;

    server.use(
      http.get('/api/v1/actions', async ({ request }) => {
        captured = await captureRequest(request);
        return HttpResponse.json({ items: [], total: 0, page: 2, page_size: 50 });
      }),
    );

    await apiClient.getActions({ page: 2, page_size: 50 });

    expect(captured?.url).toContain('page=2');
    expect(captured?.url).toContain('page_size=50');
  });

/**
 * Sign-in methods (C1). Contract: `/auth/providers` may be absent (OSS build),
 * and `logout` returns the external logout `logoutURL` — the UI decides on the redirect.
 */
describe('ApiClient: sign-in methods (C1)', () => {
  beforeEach(() => {
    server.resetHandlers();
  });

  it('getAuthProviders returns the providers from the server', async () => {
    server.use(
      http.get('/api/v1/auth/providers', () =>
        HttpResponse.json({
          providers: [{ id: 'oidc', name: 'Keycloak', loginURL: '/api/v1/auth/providers/oidc/login' }],
          passwordEnabled: true,
        }),
      ),
    );

    const result = await apiClient.getAuthProviders();

    expect(result.passwordEnabled).toBe(true);
    expect(result.providers).toEqual([
      { id: 'oidc', name: 'Keycloak', loginURL: '/api/v1/auth/providers/oidc/login' },
    ]);
  });

  it('getAuthProviders treats 404 as "no providers" (OSS has no such endpoint)', async () => {
    server.use(
      http.get('/api/v1/auth/providers', () => new HttpResponse(null, { status: 404 })),
    );

    const result = await apiClient.getAuthProviders();

    expect(result.providers).toEqual([]);
    expect(result.passwordEnabled).toBe(true);
  });

  it('getAuthProviders degrades to the password form when the server fails', async () => {
    server.use(
      http.get('/api/v1/auth/providers', () => new HttpResponse(null, { status: 500 })),
    );

    await expect(apiClient.getAuthProviders()).resolves.toEqual({
      providers: [],
      passwordEnabled: true,
    });
  });

  it('getAuthProviders degrades to the password form when the network is down', async () => {
    server.use(http.get('/api/v1/auth/providers', () => HttpResponse.error()));

    await expect(apiClient.getAuthProviders()).resolves.toEqual({
      providers: [],
      passwordEnabled: true,
    });
  });

  it('getAuthProviders keeps the password enabled when the server omits the flag', async () => {
    server.use(
      http.get('/api/v1/auth/providers', () => HttpResponse.json({ providers: [] })),
    );

    const result = await apiClient.getAuthProviders();

    expect(result.passwordEnabled).toBe(true);
  });

  it('logout does not navigate by itself and returns the server answer', async () => {
    server.use(
      http.post('/api/v1/auth/logout', () => HttpResponse.json({ authenticated: false })),
    );

    const result = await apiClient.logout();

    expect(result).toEqual({ authenticated: false, logoutURL: undefined });
  });

  it('logout returns the external logout URL when the server sets it', async () => {
    server.use(
      http.post('/api/v1/auth/logout', () =>
        HttpResponse.json({ authenticated: false, logoutURL: 'https://idp.example/logout' }),
      ),
    );

    const result = await apiClient.logout();

    expect(result.logoutURL).toBe('https://idp.example/logout');
  });

  it('logout stays calm when the server cannot answer', async () => {
    server.use(
      http.post('/api/v1/auth/logout', () => new HttpResponse(null, { status: 500 })),
    );

    await expect(apiClient.logout()).resolves.toEqual({ authenticated: false });
  });
});

});