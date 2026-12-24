import { http, HttpResponse } from 'msw';
import type { JsonBodyType } from 'msw';

const json = (body: JsonBodyType) =>
  HttpResponse.json(body, {
    headers: { 'content-type': 'application/json' },
  });

const text = (body: string) =>
  HttpResponse.text(body, {
    headers: { 'content-type': 'text/plain' },
  });

export const handlers = [
  // Jobs
  http.get('/api/v1/jobs', () =>
    json({ items: [{ name: 'job-1', id: 'job-1', action: 'test-action', state: 'Running', state_kube: 'Active', parallelism: 1, started_at: new Date().toISOString(), duration: 0 }], total: 1, page: 1, page_size: 20 })
  ),
  http.post('/api/v1/jobs', () =>
    json({ id: 'job-1', status: 'queued' })
  ),
  http.get('/api/v1/jobs/:id', () =>
    json({ name: 'job-1', id: 'job-1', action: 'test-action', state: 'Running', state_kube: 'Active', parallelism: 4, started_at: new Date().toISOString(), duration: 0 })
  ),
  http.delete('/api/v1/jobs/:id', () => json({})),

  // Queue length
  http.get('/api/v1/queue/length', () =>
    json({ queue_type: 'QueueJobs', length: 0, timestamp: new Date().toISOString() })
  ),

  // Statuses / config: the response shape matches the backend (a flat component map + a redis section;
  // Redis is NOT a health component: it takes no part in /readyz).
  http.get('/statuses', () =>
    json({
      components: { dispatcher: 'healthy', worker_manager: 'healthy' },
      overall: 'healthy',
      redis: { state: 'serving', checked_at: new Date().toISOString() },
    })
  ),
  http.get('/config', () => text('version: 1.0.0\n')),

  // CronJobs
  http.get('/api/v1/cronjobs', () =>
    json({ items: [{ name: 'cronjob-test-action', action: 'test-action', schedule: '*/5 * * * *', suspend: false, last_schedule_time: '', state: 'Active' }], total: 1, page: 1, page_size: 20 })
  ),
  http.post('/api/v1/cronjobs/:name/run', () =>
    json({ cronjob: 'cronjob-test-action', type: 'test-action', requestedAt: new Date().toISOString(), status: 'queued', message: 'CronJob successfully triggered' })
  ),

  // Actions
  http.get('/api/v1/actions', () =>
    json({ items: [{ name: 'test-action', spec: { params: { enabled: true } } }], total: 1, page: 1, page_size: 20 })
  ),
  http.get('/api/v1/actions/:name', () =>
    json({ name: 'test-action', spec: { params: { enabled: true } } })
  ),

  // Action executions
  http.get('/api/v1/action-executions', () =>
    json({ items: [{ name: 'exec-1', id: 'job-1', action: 'test-action', job_name: 'job-1', state: 'Succeeded', created_at: '2026-12-19T10:15:00Z' }], total: 1, page: 1, page_size: 20 })
  ),
  http.get('/api/v1/action-executions/:id', () =>
    json({ name: 'exec-1', id: 'job-1', action: 'test-action', job_name: 'job-1', state: 'Succeeded' })
  ),

  // Frontend config (Faro)
  http.get('/frontend-config', () =>
    json({
      faro_url: '',
      faro_environment: 'production',
      faro_capture_console: false,
      version: '1.0.0',
      commit: 'e06157fc80b5c5b33c754d24114c8497ca8f7db0',
      build_time: '2026-08-21T07:34:52Z',
    })
  ),

  // Debug
  http.get('/debug/limiter', () => text('limiter data')),
  http.get('/debug/kubernetes', () => text('k8s data')),

  // Queue messages (DLQ / delayed): reason is the machine code from internal/contracts/reasons.go
  // The response is a page: `messages` + `total`/`truncated`/`limit`.
  http.get('/api/v1/queue/:queueType/messages', () =>
    json({
      messages: [{ id: 'abc123', error: 'undefined type', reason: 'undefined_type_task', created_at: new Date().toISOString(), updated_at: new Date().toISOString(), task: {} }],
      total: 1,
      truncated: false,
      limit: 200,
    })
  ),
  http.delete('/api/v1/queue/:queueType/messages', () => json({ deleted: 1 })),
  http.put('/api/v1/queue/:queueType/messages/:id', () => json({ status: 'updated' })),
  http.post('/api/v1/queue/:queueType/requeue', () => json({ requeued: 1, skipped: [] })),

  // Auth
  http.post('/api/v1/auth/login', () =>
    json({ authenticated: true, username: 'admin' })
  ),
  // Sign-out: the mock has no logoutURL — a local sign-out (OSS). External logout is tested case by case.
  http.post('/api/v1/auth/logout', () => json({ authenticated: false })),
  // Sign-in methods: the OSS build has no endpoint (404 → "password only"); the mock returns an explicit empty
  // list so the login page behaves the same in tests and in the OSS build.
  http.get('/api/v1/auth/providers', () =>
    json({ providers: [], passwordEnabled: true })
  ),
  http.get('/api/v1/auth/status', () =>
    json({ enabled: false, authenticated: true })
  ),
];