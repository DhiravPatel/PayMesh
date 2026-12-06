import { defineConfig } from '@playwright/test';

// Smoke tests run only against a live PayMesh server: set PAYMESH_E2E_URL
// (e.g. http://localhost:8080) plus PAYMESH_E2E_EMAIL / PAYMESH_E2E_PASSWORD.
export default defineConfig({
  testDir: './e2e',
  timeout: 30_000,
  retries: 0,
  reporter: 'list',
  use: {
    baseURL: process.env.PAYMESH_E2E_URL,
    trace: 'retain-on-failure',
  },
});
