// The SPA deployment base path. Source — the <base href> the server injects as the
// first element of <head> when serving index.html (see web/system.go, injectBasePath),
// e.g. "/dispatcher/". Without <base> (Vite dev mode) the base is the root "/".
function resolveBasePath(): string {
  const baseHref = document.querySelector('base[href]')?.getAttribute('href');

  const path = baseHref ? new URL(baseHref, window.location.origin).pathname : '/';

  // No trailing slash — used as the BrowserRouter basename.
  return path.replace(/\/+$/, '');
}

const BASE_PATH = resolveBasePath();

export const routerBasename = BASE_PATH || undefined;

// Prefixes API/static paths with the base path.
// The root ('/') returns the path unchanged; '/dispatcher/' adds the prefix.
export function apiPath(path: string): string {
  return `${BASE_PATH}${path}`;
}
