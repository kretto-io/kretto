export interface JobResponse {
  name: string;
  // Task ID sent by the calling system (the job_id label).
  // Currently equals name (Job name = id), but is absent on a Job created from a CronJob template
  id?: string;
  action: string;
  state: string;
  state_kube: string;

  // parallelism — how many pods the Job holds (spec.parallelism, minimum 1).
  // This exact number occupies the Action limiter capacity; a single-pod Job has 1.
  parallelism?: number;

  // reason — the reason for the current status: the FailedCreate category (ServiceAccountNotFound/…),
  // the pod-pending reason (ImagePullBackOff/Unschedulable/…) or the Failed condition reason.
  // Absent when there is no reason (Created/Running/Succeeded etc.)
  reason?: string;

  suspend: boolean;

  // started_at is absent until the Job starts (no status.startTime in k8s yet): the UI shows "-".
  started_at?: string;

  // duration — nanoseconds as a number (the API contract for external systems).
  // duration_text — the same duration in canonical form ("1m30s"): formatted by the backend, shown as is.
  duration: number;
  duration_text?: string;
}

export interface JobListParams {
  action?: string;
  state?: string;
  id?: string;
  trigger?: string;
  page?: number;
  page_size?: number;
}

export interface JobPage {
  items: JobResponse[];
  total: number;
  page: number;
  page_size: number;
}

export interface JobTask {
  id: string;
  user_id: string;
  type: string;
  payload: unknown;
  meta: unknown;
}

export interface QueueLengthResponse {
  queue_type: string;
  job_type?: string;
  length: number;
  timestamp: string;
}

// QueueMessagesPage — a queue read page (DLQ / delayed): at most limit records, the full
// queue length (total) and the next page cursor (keyset pagination).
export interface QueueMessagesPage {
  messages: unknown[];
  total: number;
  truncated: boolean;
  limit: number;
  next_cursor?: string;
}

export interface ErrorResponse {
  error: string;
  message: string;
  code: number;
}

export interface ComponentStatus {
  status: string;
  components?: Record<string, string | Record<string, unknown>>;
  message?: string;
}

/**
 * The Redis connection state for the UI. Arrives as a separate `/statuses` section (`redis`)
 * rather than a health component: Redis is deliberately not part of `/readyz`.
 * `state` values are the `redisclient.Classify` buckets.
 */
export interface RedisStatusInfo {
  state: string; // serving | unreachable | not_serving | misconfigured
  checked_at: string; // RFC3339
  reason?: string; // last probe error text (for the tooltip); empty when serving
}

export interface StatusResponse {
  /**
   * Health-manager components. The backend returns a flat map (`{"dispatcher": "healthy"}`),
   * but historically the UI expected a `{status}` object — `utils/serviceStatus.ts` parses both.
   */
  components: Record<string, ComponentStatus | string>;
  overall: string;
  /** Redis state (not a health component — it takes no part in probes). May be absent. */
  redis?: RedisStatusInfo;
}

export interface FrontendConfig {
  faro_url: string;
  faro_environment: string;
  faro_api_key?: string;
  /** Server permission to capture console.* into Faro (default false: the console may contain tokens and PII). */
  faro_capture_console?: boolean;
  version?: string;
  commit?: string;
  build_time?: string;
}

/**
 * Machine-readable reasons from `internal/contracts/reasons.go`. The codes are part of the API contract:
 * the UI never derives a reason from the error text.
 */
export type RequeueReason =
  | 'undefined_type_task'
  | 'manual_run_disabled'
  | 'unrecognized_format'
  | 'attempts_exhausted'
  | 'payload_error'
  | 'validation_failed'
  | 'transfer_failed'
  | 'transfer_busy'
  | 'not_found'
  | 'unknown';

/** A message the server could not requeue from the DLQ, with the machine-readable failure reason. */
export interface RequeueSkip {
  id: string;
  reason: RequeueReason;
}

/** Response to POST /api/v1/queue/{type}/requeue. `skipped` is always present. */
export interface RequeueResponse {
  requeued: number;
  skipped: RequeueSkip[];
  // remaining — how many records are left in the queue after an explicit `all` pass
  // (the queue may be longer than one pass).
  remaining?: number;
}

export interface DLQMessage {
  id: string;
  error: string;
  /** Reason code; absent only on messages created before the field existed. */
  reason?: RequeueReason;
  created_at: string;
  updated_at: string;
  task: unknown;
}

export interface CronJobResponse {
  name: string;
  action: string;
  schedule: string;
  suspend: boolean;

  // last_schedule_time is absent until the CronJob has run on schedule.
  last_schedule_time?: string;

  state: string;
}

export interface CronJobListParams {
  action?: string;
  state?: string;
  page?: number;
  page_size?: number;
}

export interface CronJobPage {
  items: CronJobResponse[];
  total: number;
  page: number;
  page_size: number;
}

export interface ActionResponse {
  name: string;
  spec: {
    params?: {
      enabled?: boolean;
      limit?: number;
      manualRun?: boolean;
    };
    cron?: {
      schedule?: string;
      timeZone?: string;
    };
    spec?: {
      container?: {
        image?: string;
      };
      // parallelism/completions — the execution shape:
      // parallelism — how many pods at once; completions — how many successful ones are needed
      // (unset — derived from parallelism).
      parallelism?: number;
      completions?: number;
    };
  };
}

export interface ActionListParams {
  enabled?: boolean;
  page?: number;
  page_size?: number;
}

export interface ActionPage {
  items: ActionResponse[];
  total: number;
  page: number;
  page_size: number;
}

export interface DeliveryAttempt {
  attemptNumber: number;
  timestamp: string;
  // The attempt URL and method. Stored as a delta: empty = "same as the previous attempt" (unchanged).
  url?: string;
  method?: string;
  // A manual replay record: no attempt was made, only the attempt budget reset is recorded
  replay?: boolean;
  statusCode: number;
  error?: string;
  duration: string;
}

export interface DeliveryStatus {
  state: string;
  attempts?: DeliveryAttempt[];
  lastAttemptAt?: string;
  nextRetryTime?: string;
}

export interface CronJobRunResponse {
  cronjob: string;
  type: string;
  requestedAt: string;
  status: string;
  message: string;
}

/**
 * The execution result passport (`status.outcome` in the CRD). Fixed once on the first final
 * outcome and never changes afterwards — this data cannot be recovered after the Job is deleted.
 * Until there is a result there is no passport at all: the `outcome` field is absent from the response.
 */
export interface ExecutionOutcome {
  /** Actual Job completion time; for a failed Job — the k8s verdict time (RFC3339) */
  finishedAt?: string;
  /** Actual duration in canonical Go-duration form ("2m5s"); shown as is */
  duration?: string;
  /**
   * The reason for the terminal outcome (`BackoffLimitExceeded`, `DeadlineExceeded`, `ServiceAccountNotFound`, …).
   * May be empty for a fixed outcome if the cluster did not publish the Job terminal condition
   * (k8s < 1.31) — there is no data to recover the reason from then.
   */
  reason?: string;
}

export interface ActionExecutionResponse {
  name: string;
  // The original task id (ActionExecution.spec.id)
  id?: string;
  action: string;
  job_name: string;
  state: string;
  // created_at — the ActionExecution record creation time (metadata.creationTimestamp); the list
  // shows it instead of the Job Name column (the Job name equals name).
  created_at?: string;
  start_time?: string;
  // outcome — the result passport: only present on an execution with a fixed outcome
  outcome?: ExecutionOutcome;
  delivery?: DeliveryStatus;
  // duration — a Go-duration string in canonical form ("168h", "1m40s"); shown as is
  duration?: string;
  attempts?: number;
  last_start_time?: string;
}

export interface ActionExecutionListParams {
  action?: string;
  state?: string;
  delivery?: string;
  id?: string;
  page?: number;
  page_size?: number;
}

export interface ActionExecutionPage {
  items: ActionExecutionResponse[];
  total: number;
  page: number;
  page_size: number;
  // Unique Action names from the record history, including those removed from the CRD: the Action
  // filter is built from them (the CRD list does not contain deleted ones). May be absent in an older backend.
  actions?: string[];
}

export interface AuthStatus {
  enabled: boolean;
  authenticated: boolean;
  method?: 'session' | 'bearer';
  username?: string;
}

/**
 * A sign-in provider the server offers to the UI (`GET /api/v1/auth/providers`).
 * The OSS build has no such endpoint at all — that is normal, not a failure
 * (see `apiClient.getAuthProviders`): the list is empty and the login page shows a password form.
 */
export interface AuthProvider {
  /** Machine identifier (`oidc`); not shown in the UI. */
  id: string;
  /** Human-readable name for the "Sign in with …" button (e.g. "Keycloak"). */
  name: string;
  /**
   * The login start path, already including the deployment base path — the server adds the prefix.
   * It must not be prefixed via `apiPath()` (that would double the base path).
   */
  loginURL: string;
}

/** Response to `GET /api/v1/auth/providers`. */
export interface AuthProvidersResponse {
  providers: AuthProvider[];
  /** Whether local password sign-in is available (may be disabled in a build with external sign-in methods). */
  passwordEnabled: boolean;
}

/** Response to `POST /api/v1/auth/logout`. */
export interface LogoutResponse {
  authenticated: boolean;
  /** External logout URL (IdP/proxy): when set, the browser is redirected there. */
  logoutURL?: string;
}
