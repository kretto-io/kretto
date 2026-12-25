import type { JobResponse, JobPage, JobListParams, QueueLengthResponse, StatusResponse, CronJobPage, CronJobListParams, CronJobRunResponse, ActionResponse, ActionPage, ActionListParams, ActionExecutionResponse, ActionExecutionPage, ActionExecutionListParams, FrontendConfig, QueueMessagesPage, AuthStatus, AuthProvidersResponse, LogoutResponse, RequeueResponse, ErrorResponse } from '../types';
import { apiPath } from '../basePath';

/**
 * An API error: server text + HTTP status. The UI needs the status to tell failure reasons
 * apart (401 — wrong credentials, 429 — brute-force protection kicked in) and not show
 * the same toast for different states.
 */
export class ApiError extends Error {
  readonly status: number;
  /** The Retry-After delay in seconds; undefined when the server did not send it. */
  readonly retryAfterSec?: number;

  constructor(message: string, status: number, retryAfterSec?: number) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.retryAfterSec = retryAfterSec;
  }
}

/**
 * The retry delay from the Retry-After header. The server sends whole seconds
 * (`web/auth.go`), but RFC 9110 also allows an HTTP date — both forms are parsed.
 */
function retryAfterSeconds(header: string | null): number | undefined {
  if (!header) {
    return undefined;
  }

  const value = header.trim();
  if (/^\d+$/.test(value)) {
    return Number(value);
  }

  const at = Date.parse(value);
  if (Number.isNaN(at)) {
    return undefined;
  }

  return Math.max(0, Math.ceil((at - Date.now()) / 1000));
}

/** An error from an unsuccessful response: the `{error, message, code}` body, the status and Retry-After. */
async function errorFromResponse(res: Response): Promise<ApiError> {
  const body = (await res.json().catch(() => null)) as Partial<ErrorResponse> | null;
  const message = body?.message || res.statusText || `HTTP ${res.status}`;

  return new ApiError(message, res.status, retryAfterSeconds(res.headers.get('Retry-After')));
}

/**
 * Sign-in methods when the server reports nothing: password only. The OSS build behaves
 * the same way, as `/auth/providers` is absent there (404) — and it matches what the UI
 * showed before SSO appeared, so this degradation is safe.
 */
const DEFAULT_AUTH_PROVIDERS: AuthProvidersResponse = { providers: [], passwordEnabled: true };

class ApiClient {
  private async request<T>(path: string, options?: RequestInit): Promise<T> {
    const headers: Record<string, string> = {
      ...(options?.headers as Record<string, string> || {}),
    };

    const res = await fetch(apiPath(path), {
      ...options,
      headers,
      credentials: 'include',
    });

    if (res.status === 401) {
      window.location.href = apiPath('/login');
      throw new Error('Unauthorized');
    }

    if (!res.ok) {
      throw await errorFromResponse(res);
    }

    if (res.headers.get('content-type')?.includes('application/json')) {
      return res.json();
    }

    return res.text() as unknown as T;
  }

  // Auth
  /**
   * Username/password sign-in. A refusal is not turned into `false`: the UI tells 401 (wrong
   * credentials) and 429 (brute-force protection, Retry-After present) apart by the ApiError
   * status — otherwise both states gave the same "Invalid credentials" toast.
   */
  async login(username: string, password: string): Promise<void> {
    const res = await fetch(apiPath('/api/v1/auth/login'), {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      credentials: 'include',
      body: JSON.stringify({ username, password }),
    });

    if (!res.ok) {
      throw await errorFromResponse(res);
    }
  }

  /**
   * Sign-out. Returns the server response as is: `logoutURL` (external IdP/proxy logout) means
   * the browser must be redirected there — that is up to the caller, not the client. A request
   * error is not turned into an exception: the local session may already be gone, and the user
   * must leave the page anyway.
   */
  async logout(): Promise<LogoutResponse> {
    const res = await fetch(apiPath('/api/v1/auth/logout'), {
      method: 'POST',
      credentials: 'include',
      headers: { Accept: 'application/json' },
    });

    if (!res.ok) {
      return { authenticated: false };
    }

    const body = (await res.json().catch(() => null)) as Partial<LogoutResponse> | null;

    return {
      authenticated: body?.authenticated ?? false,
      logoutURL: body?.logoutURL || undefined,
    };
  }

  /**
   * Sign-in methods for the login page. A missing endpoint (404 in the OSS build) is normal,
   * not a failure: a provider-less list with the password form enabled is returned. Any other
   * error also degrades to the password form: the login page must not break because of it.
   */
  async getAuthProviders(): Promise<AuthProvidersResponse> {
    let res: Response;

    try {
      res = await fetch(apiPath('/api/v1/auth/providers'), {
        credentials: 'include',
        headers: { Accept: 'application/json' },
      });
    } catch {
      return DEFAULT_AUTH_PROVIDERS;
    }

    if (!res.ok) {
      return DEFAULT_AUTH_PROVIDERS;
    }

    const body = (await res.json().catch(() => null)) as Partial<AuthProvidersResponse> | null;

    return {
      providers: Array.isArray(body?.providers) ? body.providers : [],
      // The field is absent on a server without SSO — the password form stays available (previous behaviour)
      passwordEnabled: body?.passwordEnabled ?? true,
    };
  }

  async getAuthStatus(): Promise<AuthStatus> {
    return this.request<AuthStatus>('/api/v1/auth/status');
  }

  // Jobs
  async getJobs(params: JobListParams = {}, signal?: AbortSignal): Promise<JobPage> {
    const q = new URLSearchParams();
    if (params.action) q.set('action', params.action);
    if (params.state) q.set('state', params.state);
    if (params.id) q.set('id', params.id);
    if (params.trigger) q.set('trigger', params.trigger);
    if (params.page !== undefined) q.set('page', String(params.page));
    if (params.page_size !== undefined) q.set('page_size', String(params.page_size));
    const qs = q.toString();
    return this.request<JobPage>(`/api/v1/jobs${qs ? `?${qs}` : ''}`, { signal });
  }

  async getJob(id: string, signal?: AbortSignal): Promise<JobResponse> {
    return this.request<JobResponse>(`/api/v1/jobs/${id}`, { signal });
  }

  async deleteJob(id: string): Promise<void> {
    await this.request<void>(`/api/v1/jobs/${id}`, { method: 'DELETE' });
  }

  async suspendJob(id: string): Promise<void> {
    await this.request<void>(`/api/v1/jobs/${id}/suspend`, { method: 'POST' });
  }

  async resumeJob(id: string): Promise<void> {
    await this.request<void>(`/api/v1/jobs/${id}/resume`, { method: 'POST' });
  }

  // duplicate: true — the id was already accepted earlier (the Job is alive or an execution record exists):
  // no new execution is created, the UI must not report "created".
  async createJob(job: { id: string; user_id: string; type: string; payload: unknown; meta: unknown }): Promise<{ id: string; status: string; duplicate?: boolean }> {
    return this.request<{ id: string; status: string; duplicate?: boolean }>('/api/v1/jobs', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(job),
    });
  }

  // Queue
  async getQueueLength(type: string, action?: string, signal?: AbortSignal): Promise<QueueLengthResponse> {
    const params = new URLSearchParams({ type });
    if (action) params.set('action', action);
    return this.request<QueueLengthResponse>(`/api/v1/queue/length?${params}`, { signal });
  }

  // Statuses
  async getStatuses(signal?: AbortSignal): Promise<StatusResponse> {
    return this.request<StatusResponse>('/statuses', {
      headers: { 'Accept': 'application/json' },
      signal,
    });
  }

  // Config (returns raw text)
  async getConfig(signal?: AbortSignal): Promise<string> {
    return this.request<string>('/config', {
      headers: { 'Accept': 'text/plain' },
      signal,
    });
  }

  // CronJobs
  async getCronJobs(params: CronJobListParams = {}, signal?: AbortSignal): Promise<CronJobPage> {
    const q = new URLSearchParams();
    if (params.action) q.set('action', params.action);
    if (params.state) q.set('state', params.state);
    if (params.page !== undefined) q.set('page', String(params.page));
    if (params.page_size !== undefined) q.set('page_size', String(params.page_size));
    const qs = q.toString();
    return this.request<CronJobPage>(`/api/v1/cronjobs${qs ? `?${qs}` : ''}`, { signal });
  }

  async runCronJob(name: string): Promise<CronJobRunResponse> {
    return this.request<CronJobRunResponse>(`/api/v1/cronjobs/${name}/run`, {
      method: 'POST',
    });
  }

  // Actions
  async getActions(params: ActionListParams = {}, signal?: AbortSignal): Promise<ActionPage> {
    const q = new URLSearchParams();
    // The console shows the Action domain spec (image, schedule, params): the list API returns the
    // safe summary (name, enabled, manual_run, limit, payload_fields) unless view=full is asked
    q.set('view', 'full');
    if (params.enabled !== undefined) q.set('enabled', String(params.enabled));
    if (params.page !== undefined) q.set('page', String(params.page));
    if (params.page_size !== undefined) q.set('page_size', String(params.page_size));
    const qs = q.toString();
    return this.request<ActionPage>(`/api/v1/actions${qs ? `?${qs}` : ''}`, { signal });
  }

  async getAction(name: string, signal?: AbortSignal): Promise<ActionResponse> {
    return this.request<ActionResponse>(`/api/v1/actions/${name}`, { signal });
  }

  // Action Executions
  async getActionExecutions(params: ActionExecutionListParams = {}, signal?: AbortSignal): Promise<ActionExecutionPage> {
    const q = new URLSearchParams();
    if (params.action) q.set('action', params.action);
    if (params.state) q.set('state', params.state);
    if (params.delivery) q.set('delivery', params.delivery);
    if (params.id) q.set('id', params.id);
    if (params.page !== undefined) q.set('page', String(params.page));
    if (params.page_size !== undefined) q.set('page_size', String(params.page_size));
    const qs = q.toString();
    return this.request<ActionExecutionPage>(`/api/v1/action-executions${qs ? `?${qs}` : ''}`, { signal });
  }

  async getActionExecution(id: string, signal?: AbortSignal): Promise<ActionExecutionResponse> {
    return this.request<ActionExecutionResponse>(`/api/v1/action-executions/${id}`, { signal });
  }

  // Manual delivery replay: allowed only when delivery.state === 'Failed' (otherwise the server returns 409)
  async replayDelivery(id: string): Promise<{ actionExecution: string; status: string }> {
    return this.request<{ actionExecution: string; status: string }>(`/api/v1/action-executions/${id}/delivery/replay`, {
      method: 'POST',
    });
  }

  // Frontend configuration (Grafana Faro)
  async getFrontendConfig(): Promise<FrontendConfig> {
    return this.request<FrontendConfig>('/frontend-config');
  }

  // Debug - limiter
  async getDebugLimiter(signal?: AbortSignal): Promise<string> {
    return this.request<string>('/debug/limiter', { signal });
  }

  // Debug - kubernetes
  async getDebugKubernetes(signal?: AbortSignal): Promise<string> {
    return this.request<string>('/debug/kubernetes', { signal });
  }

  // DLQ
  // getQueueMessages — a queue page: the server returns at most limit records (default 200, max 1000)
  // along with the full queue length and the next page cursor.
  async getQueueMessages(
    queueType: string,
    action?: string,
    signal?: AbortSignal,
    limit?: number,
    cursor?: string,
  ): Promise<QueueMessagesPage> {
    const params = new URLSearchParams();
    if (action) params.set('action', action);
    if (limit !== undefined) params.set('limit', String(limit));
    if (cursor) params.set('cursor', cursor);
    return this.request<QueueMessagesPage>(`/api/v1/queue/${queueType}/messages?${params}`, { signal });
  }

  async deleteQueueMessages(queueType: string, ids: string[], action?: string): Promise<{ deleted: number }> {
    const params = new URLSearchParams();
    if (action) params.set('action', action);
    return this.request<{ deleted: number }>(`/api/v1/queue/${queueType}/messages?${params}`, {
      method: 'DELETE',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ ids }),
    });
  }

  async updateQueueMessage(queueType: string, id: string, data: unknown): Promise<{ status: string }> {
    return this.request<{ status: string }>(`/api/v1/queue/${queueType}/messages/${id}`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(data),
    });
  }

  // requeueQueueMessages — requeue by id; an empty list means an explicit pass over the whole queue
  // (`all: true`): the server no longer implicitly treats an empty body as "requeue everything" and
  // replies with the `remaining` count.
  async requeueQueueMessages(queueType: string, ids: string[], action?: string): Promise<RequeueResponse> {
    const params = new URLSearchParams();
    if (action) params.set('action', action);
    const body = ids.length > 0 ? { ids } : { ids: [], all: true };
    return this.request<RequeueResponse>(`/api/v1/queue/${queueType}/requeue?${params}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    });
  }
}

export const apiClient = new ApiClient();