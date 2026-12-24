import { initializeFaro, getWebInstrumentations, ReactIntegration } from '@grafana/faro-react';
import { TracingInstrumentation } from '@grafana/faro-web-tracing';
import { reportEarlyCSPViolations } from './csp';
import { APP_NAME } from '../theme/brand';
import type { FrontendConfig } from '../types';

/**
 * The heavy part of Faro initialisation: the SDK and instrumentations (~225 KB of minified JS).
 *
 * The module is separate on purpose: it is loaded by a dynamic import from `faro.ts` and only
 * with a non-empty `faro_url`, so on environments without Faro the chunk is not downloaded and
 * not paid for by the first paint.
 */
export function setupFaro(cfg: FrontendConfig): void {
  const faro = initializeFaro({
    url: cfg.faro_url,
    apiKey: cfg.faro_api_key,
    app: {
      // Faro dashboards filter the app label by the environment domain, so name holds the
      // current host, while the product name goes into the namespace (app_namespace; service.namespace in traces).
      name: window.location.hostname,
      namespace: `${APP_NAME}-ui`,
      version: cfg.version,
      environment: cfg.faro_environment || 'production',
    },
    instrumentations: [
      ...getWebInstrumentations({
        // console.* capture is allowed by the server (--faro-capture-console / FARO_CAPTURE_CONSOLE):
        // the browser console may contain tokens, task payloads and PII, and events go to Loki.
        // When the field is absent (older backend) — on in dev for debugging, off in production.
        captureConsole: cfg.faro_capture_console ?? import.meta.env.DEV,
      }),
      // Spans go to the same collector (Alloy faro.receiver → Tempo), and same-origin
      // requests to our API get the traceparent header — backend spans link up with the
      // frontend trace. propagateTraceHeaderCorsUrls needs no extension: by default
      // traceparent goes only to its own origin.
      new TracingInstrumentation(),
      new ReactIntegration(),
    ],
  });

  // CSP violations that happened before Faro initialisation (its CSPInstrumentation subscribes
  // only here) were collected by theme-boot.js — report them to the same collector
  reportEarlyCSPViolations(faro.api);
}
