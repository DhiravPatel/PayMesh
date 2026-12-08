/// <reference types="vitest/config" />
import { resolve } from 'node:path';
import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

const backend = process.env.PAYMESH_DEV_BACKEND ?? 'http://localhost:8080';

// The dashboard is embedded in the Go binary and served under /dashboard/.
export default defineConfig({
  base: '/dashboard/',
  plugins: [react()],
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    sourcemap: false,
    target: 'es2022',
    // No inline module-preload polyfill script: keeps index.html CSP-clean.
    modulePreload: { polyfill: false },
    assetsInlineLimit: 0,
    // Three pages share the build: the dashboard SPA (index.html) and two public pages that the
    // Go binary serves outside /dashboard/: the landing page (landing.html, at /) and the Help
    // page (help.html, at /help).
    rollupOptions: {
      input: {
        // `npm run site` builds the public pages alone.
        ...(process.env.PAYMESH_SITE ? {} : { index: resolve(import.meta.dirname, 'index.html') }),
        landing: resolve(import.meta.dirname, 'landing.html'),
        help: resolve(import.meta.dirname, 'help.html'),
      },
    },
  },
  server: {
    port: 5173,
    strictPort: true,
    proxy: {
      '/v1': { target: backend, changeOrigin: false },
      '/health': { target: backend, changeOrigin: false },
    },
  },
  test: {
    environment: 'jsdom',
    globals: true,
    setupFiles: ['./src/test/setup.ts'],
    include: ['src/**/*.test.{ts,tsx}'],
    css: false,
    restoreMocks: true,
  },
});
