/*
 * Early boot script: runs synchronously in <head>, before the bundle.
 *
 * 1) The theme is applied before the first paint: React sets data-theme only after start,
 *    and without this the dark theme flashes a light background (FOUC).
 *
 * 2) CSP violations are collected here, because Faro initialises later (after the
 *    /frontend-config request), and its CSPInstrumentation misses everything blocked while
 *    the document loads. The queue is picked up by faro.ts right after initializeFaro.
 *
 * The file lives in public/ — Vite copies it to dist/ as is, and index.html includes
 * it via a <script src> tag in <head> (synchronous, blocking). So there is no inline
 * script in the markup and the CSP directive script-src 'self' covers it without a nonce.
 *
 * The localStorage key and the selection logic must match src/hooks/useTheme.ts.
 */
(function () {
  try {
    var saved = localStorage.getItem('theme');
    var dark = saved === 'dark' || (saved !== 'light' && window.matchMedia('(prefers-color-scheme: dark)').matches);
    document.documentElement.setAttribute('data-theme', dark ? 'dark' : 'light');
  } catch (err) {
    // localStorage/matchMedia are unavailable — the default light theme stays
  }

  try {
    window.__cspViolations = window.__cspViolations || [];

    document.addEventListener('securitypolicyviolation', function (e) {
      window.__cspViolations.push({
        directive: e.violatedDirective || e.effectiveDirective,
        sample: e.sample,
        sourceFile: e.sourceFile,
        lineNumber: e.lineNumber,
        columnNumber: e.columnNumber,
        blockedURI: e.blockedURI,
        disposition: e.disposition,
        documentURI: e.documentURI,
      });
    });
  } catch (err) {
    // Old browsers without securitypolicyviolation — simply collect no violations
  }
})();
