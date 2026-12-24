/// <reference types="vitest/config" />

import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

export default defineConfig({
  plugins: [react()],
  base: './',
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    // Maps are disabled: dist is embedded into the Go binary (//go:embed) and .map files (6.3 MB) bloated the image.
    // Turning them back on only makes sense if the maps are served by Alloy separately;
    // otherwise the Faro stack traces stay minified anyway.
    sourcemap: false,
    rolldownOptions: {
      // The ineffectiveChunkOptimization warning comes from an import cycle inside @grafana/faro
      // (a third-party package); the bundle is byte-identical with and without the check (same chunk hashes).
      checks: { ineffectiveChunkOptimization: false },
      output: {
        codeSplitting: {
          groups: [
            { name: 'vendor', test: /node_modules[\\/](react|react-dom|react-router|react-router-dom)[\\/]/, priority: 30 },
            { name: 'antd', test: /node_modules[\\/](antd|@ant-design)[\\/]/, priority: 20 },
            // Faro is loaded only via a dynamic import (see src/instrumentation/faro.ts):
            // a dedicated chunk name makes that visible in the audit and in the network panel.
            { name: 'faro', test: /node_modules[\\/]@grafana[\\/]/, priority: 10 },
          ],
        },
      },
    },
  },
  server: {
    port: 5173,
    proxy: {
      '/api': {
        target: 'http://localhost:8080',
        changeOrigin: true,
      },
      '/config': {
        target: 'http://localhost:8080',
        changeOrigin: true,
      },
      '/statuses': {
        target: 'http://localhost:8080',
        changeOrigin: true,
      },
      '/frontend-config': {
        target: 'http://localhost:8080',
        changeOrigin: true,
      },
      '/metrics': {
        target: 'http://localhost:8080',
        changeOrigin: true,
      },
      '/debug': {
        target: 'http://localhost:8080',
        changeOrigin: true,
      },
    },
  },
  test: {
    globals: true,
    environment: 'jsdom',
    setupFiles: ['./src/test-setup.ts'],
    testTimeout: 30000,
    hookTimeout: 30000,
    coverage: {
      provider: 'v8',
      reporter: ['text', 'html'],
      // The thresholds sit below the actual coverage (with headroom) and above zero:
      // they catch regressions without blocking small edits.
      thresholds: {
        statements: 80,
        branches: 70,
        functions: 75,
        lines: 80,
      },
      exclude: [
        'src/main.tsx',
        'src/test-setup.ts',
        'src/vite-env.d.ts',
        'src/mocks/**',
      ],
    },
  },
});