/// <reference types="vitest" />

/** A CSP violation collected by the early boot script (public/theme-boot.js) */
export interface CspViolation {
  directive?: string;
  sample?: string;
  sourceFile?: string;
  lineNumber?: number;
  columnNumber?: number;
  blockedURI?: string;
  disposition?: string;
  documentURI?: string;
}

declare global {
  interface Window {
    __cspViolations?: CspViolation[];
  }
}

/** The minimal Faro API interface needed to send an event */
export interface EventApi {
  pushEvent: (name: string, attributes?: Record<string, string>) => void;
}

/**
 * Reports CSP violations accumulated before SDK initialisation to Faro.
 * Faro's own CSPInstrumentation subscribes to `securitypolicyviolation` only
 * during initializeFaro, so everything the browser blocked while loading the page goes past it —
 * theme-boot.js collects those cases and we report them here.
 * Violations after Faro initialisation are picked up by its own instrumentation
 * (the `sample` attribute holds the first characters of the blocked code).
 */
export function reportEarlyCSPViolations(api: EventApi): void {
  const violations = window.__cspViolations;
  if (!violations || violations.length === 0) {
    return;
  }

  for (const violation of violations) {
    const attributes: Record<string, string> = {};

    for (const [key, value] of Object.entries(violation)) {
      if (value !== undefined && value !== null && value !== '') {
        attributes[key] = String(value);
      }
    }

    api.pushEvent('securitypolicyviolation', attributes);
  }

  window.__cspViolations = [];
}
