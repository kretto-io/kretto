/// <reference types="vitest" />

import { describe, it, expect, beforeEach, vi } from 'vitest';
import { reportEarlyCSPViolations } from './csp';

// reportEarlyCSPViolations forwards violations queued before Faro initialised as string
// attributes and clears the queue, so early CSP breaks (for example a blocked asset) are not
// lost.
describe('reportEarlyCSPViolations', () => {
  const pushEvent = vi.fn();

  beforeEach(() => {
    pushEvent.mockReset();
    delete window.__cspViolations;
  });

  it('does nothing when the queue is empty', () => {
    reportEarlyCSPViolations({ pushEvent });

    expect(pushEvent).not.toHaveBeenCalled();
  });

  it('reports stored violations as string attributes and clears the queue', () => {
    window.__cspViolations = [
      {
        directive: "script-src 'self' 'nonce-abc'",
        sample: 'window.__evil = 1',
        sourceFile: 'sandbox eval code',
        lineNumber: 1060,
        columnNumber: 80,
        blockedURI: 'inline',
        disposition: 'enforce',
        documentURI: 'https://kretto.example.com/jobs',
      },
    ];

    reportEarlyCSPViolations({ pushEvent });

    expect(pushEvent).toHaveBeenCalledTimes(1);
    expect(pushEvent).toHaveBeenCalledWith('securitypolicyviolation', {
      directive: "script-src 'self' 'nonce-abc'",
      sample: 'window.__evil = 1',
      sourceFile: 'sandbox eval code',
      lineNumber: '1060',
      columnNumber: '80',
      blockedURI: 'inline',
      disposition: 'enforce',
      documentURI: 'https://kretto.example.com/jobs',
    });
    expect(window.__cspViolations).toEqual([]);
  });

  it('skips empty fields', () => {
    window.__cspViolations = [{ directive: "script-src 'self'", sample: '', lineNumber: undefined }];

    reportEarlyCSPViolations({ pushEvent });

    expect(pushEvent).toHaveBeenCalledWith('securitypolicyviolation', { directive: "script-src 'self'" });
  });
});
