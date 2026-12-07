import { mkdtempSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { defineConfig, devices } from '@playwright/test';
import { LOCAL_OWNER_EMAIL, LOCAL_PASSWORD } from './e2e/support/constants';

/**
 * Self-contained E2E suite (`npm run e2e:local`, roadmap phase 8 exit criteria): the global
 * setup builds the dashboard and the Go binary, creates a scratch PostgreSQL database from
 * PAYMESH_TEST_DATABASE_URL, runs `paymesh sandbox start` on a free port, seeds one user per
 * role and tears everything down afterwards. See e2e/support/global-setup.ts.
 *
 * The config file is evaluated in the runner and again in every worker: the scratch directory
 * and port are chosen once (in the runner) and handed to the workers through the environment.
 */
if (!process.env.PAYMESH_E2E_LOCAL_DIR) {
  process.env.PAYMESH_E2E_LOCAL_DIR = mkdtempSync(join(tmpdir(), 'paymesh-e2e-'));
  const port = process.env.PAYMESH_E2E_PORT ?? String(20000 + Math.floor(Math.random() * 20000));
  process.env.PAYMESH_E2E_PORT = port;
  // The existing live smoke test (e2e/smoke.spec.ts) runs against the local server too.
  // localhost, not 127.0.0.1: a WebAuthn relying party id cannot be an IP address. The server
  // itself still listens on 127.0.0.1 only.
  process.env.PAYMESH_E2E_URL = `http://localhost:${port}`;
  process.env.PAYMESH_E2E_EMAIL = LOCAL_OWNER_EMAIL;
  process.env.PAYMESH_E2E_PASSWORD = LOCAL_PASSWORD;
}

export default defineConfig({
  testDir: './e2e',
  globalSetup: './e2e/support/global-setup.ts',
  timeout: 120_000,
  expect: { timeout: 20_000 },
  retries: 0,
  fullyParallel: false,
  workers: Number(process.env.PAYMESH_E2E_WORKERS ?? 2),
  reporter: process.env.CI ? [['list'], ['junit', { outputFile: 'test-results/e2e-junit.xml' }]] : 'list',
  use: {
    ...devices['Desktop Chrome'],
    baseURL: process.env.PAYMESH_E2E_URL,
    trace: 'retain-on-failure',
  },
  projects: [
    { name: 'flows', testIgnore: /rbac-routes\.spec\.ts/ },
    // The route sweep sends every contract operation as every role; it runs after the UI flows
    // so its probe requests cannot interfere with them.
    { name: 'rbac-routes', testMatch: /rbac-routes\.spec\.ts/, dependencies: ['flows'] },
  ],
});
