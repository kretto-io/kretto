/// <reference types="vitest" />

import { describe, it, expect, vi, beforeEach } from 'vitest';
import { initFaro } from './faro';
import { APP_NAME } from '../theme/brand';

// The minimal initializeFaro contract the call is checked against
interface FaroTestConfig {
  url?: string;
  apiKey?: string;
  app: { name?: string; namespace?: string; version?: string; environment?: string };
  instrumentations: { constructor: { name: string } }[];
}

const mockGetFrontendConfig = vi.fn();
const mockPushEvent = vi.fn();
// The mock follows the initializeFaro contract: the SDK returns an api with pushEvent
const mockInitializeFaro = vi.fn((_config: FaroTestConfig) => ({ api: { pushEvent: mockPushEvent } }));
// getWebInstrumentations options: verify that captureConsole is controlled by the server
const mockGetWebInstrumentations = vi.fn((_options?: { captureConsole?: boolean }) => []);

vi.mock('../api/client', () => ({
  apiClient: {
    getFrontendConfig: (...args: unknown[]) => mockGetFrontendConfig(...args),
  },
}));

vi.mock('@grafana/faro-react', () => ({
  initializeFaro: (config: unknown) => mockInitializeFaro(config as FaroTestConfig),
  getWebInstrumentations: (options?: { captureConsole?: boolean }) => mockGetWebInstrumentations(options),
  ReactIntegration: class {},
}));

vi.mock('@grafana/faro-web-tracing', () => ({
  TracingInstrumentation: class TracingInstrumentation {},
}));

// initFaro lazily initialises the RUM SDK from /frontend-config: it stays off when faro_url is
// empty, follows the server flags for console capture and tracing, and never breaks the app
// when the config request fails.
describe('initFaro', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it('does not initialize Faro when faro_url is empty', async () => {
    mockGetFrontendConfig.mockResolvedValue({ faro_url: '', faro_environment: 'production' });

    await initFaro();

    expect(mockInitializeFaro).not.toHaveBeenCalled();
  });

  it('initializes Faro when faro_url is set', async () => {
    mockGetFrontendConfig.mockResolvedValue({
      faro_url: 'https://faro.example.com/collect',
      faro_environment: 'staging',
      faro_api_key: 'secret-key',
      version: '1.2.3',
    });

    await initFaro();

    expect(mockInitializeFaro).toHaveBeenCalledTimes(1);

    const config = mockInitializeFaro.mock.calls[0][0];
    expect(config.url).toBe('https://faro.example.com/collect');
    expect(config.apiKey).toBe('secret-key');
    // The app label in Loki is built from app_name: dashboards filter it by domain,
    // so the app name = the current host, while the product goes into the namespace
    expect(config.app.name).toBe(window.location.hostname);
    expect(config.app.namespace).toBe(`${APP_NAME}-ui`);
    expect(config.app.version).toBe('1.2.3');
    expect(config.app.environment).toBe('staging');
  });

  it('initializes Faro without apiKey when it is absent', async () => {
    mockGetFrontendConfig.mockResolvedValue({
      faro_url: 'https://faro.example.com/collect',
      faro_environment: 'production',
    });

    await initFaro();

    const config = mockInitializeFaro.mock.calls[0][0];
    expect(config.apiKey).toBeUndefined();
  });

  it('disables console capture when the server does not allow it', async () => {
    mockGetFrontendConfig.mockResolvedValue({
      faro_url: 'https://faro.example.com/collect',
      faro_environment: 'production',
      faro_capture_console: false,
    });

    await initFaro();

    // false from the server beats the dev default (?? rather than ||): otherwise the production policy is bypassed by the build
    expect(mockGetWebInstrumentations).toHaveBeenCalledWith({ captureConsole: false });
  });

  it('enables console capture when the server allows it', async () => {
    mockGetFrontendConfig.mockResolvedValue({
      faro_url: 'https://faro.example.com/collect',
      faro_environment: 'production',
      faro_capture_console: true,
    });

    await initFaro();

    expect(mockGetWebInstrumentations).toHaveBeenCalledWith({ captureConsole: true });
  });

  it('falls back to the dev default when the server omits the flag', async () => {
    mockGetFrontendConfig.mockResolvedValue({
      faro_url: 'https://faro.example.com/collect',
      faro_environment: 'production',
    });

    await initFaro();

    expect(mockGetWebInstrumentations).toHaveBeenCalledWith({ captureConsole: import.meta.env.DEV });
  });

  it('does not throw when the config request fails', async () => {
    mockGetFrontendConfig.mockRejectedValue(new Error('network error'));

    await expect(initFaro()).resolves.toBeUndefined();
    expect(mockInitializeFaro).not.toHaveBeenCalled();
  });

  it('enables tracing instrumentation, so spans reach the collector', async () => {
    mockGetFrontendConfig.mockResolvedValue({
      faro_url: 'https://faro.example.com/collect',
      faro_environment: 'production',
    });

    await initFaro();

    const { instrumentations } = mockInitializeFaro.mock.calls[0][0];
    const names = instrumentations.map((i: { constructor: { name: string } }) => i.constructor.name);

    expect(names).toContain('TracingInstrumentation');
  });

  it('flushes CSP violations collected before Faro init', async () => {
    mockGetFrontendConfig.mockResolvedValue({ faro_url: 'https://faro.example.com/collect' });
    window.__cspViolations = [{ directive: "script-src 'self' 'nonce-abc'", sample: 'evil()', lineNumber: 1060 }];

    await initFaro();

    expect(mockPushEvent).toHaveBeenCalledWith('securitypolicyviolation', {
      directive: "script-src 'self' 'nonce-abc'",
      sample: 'evil()',
      lineNumber: '1060',
    });

    delete window.__cspViolations;
  });
});