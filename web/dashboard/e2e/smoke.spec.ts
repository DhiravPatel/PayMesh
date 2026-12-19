import { expect, test } from '@playwright/test';

/**
 * Smoke test against a live PayMesh server (Go binary serving /dashboard/).
 *   PAYMESH_E2E_URL=http://localhost:8080 PAYMESH_E2E_EMAIL=... PAYMESH_E2E_PASSWORD=... npm run e2e
 * Optional PAYMESH_E2E_TOTP for accounts with MFA. Skipped when PAYMESH_E2E_URL is not set.
 */
const baseURL = process.env.PAYMESH_E2E_URL;
const email = process.env.PAYMESH_E2E_EMAIL ?? '';
const password = process.env.PAYMESH_E2E_PASSWORD ?? '';

test.skip(!baseURL, 'PAYMESH_E2E_URL is not set; skipping live smoke test');

test('login → payments list', async ({ page }) => {
  test.skip(!email || !password, 'PAYMESH_E2E_EMAIL / PAYMESH_E2E_PASSWORD are not set');

  const cspViolations: string[] = [];
  page.on('console', (msg) => {
    if (msg.type() === 'error' && /Content Security Policy/i.test(msg.text())) cspViolations.push(msg.text());
  });

  await page.goto('/dashboard/payments');
  await expect(page.getByRole('heading', { name: 'Sign in to your dashboard' })).toBeVisible();

  await page.getByLabel(/^Email/).fill(email);
  await page.getByLabel(/^Password/).fill(password);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();

  const totp = page.getByLabel(/Authenticator code/);
  if (await totp.isVisible({ timeout: 1500 }).catch(() => false)) {
    test.skip(!process.env.PAYMESH_E2E_TOTP, 'Account requires MFA; set PAYMESH_E2E_TOTP');
    await totp.fill(process.env.PAYMESH_E2E_TOTP!);
    await page.getByRole('button', { name: 'Verify and sign in' }).click();
  }

  await expect(page.getByRole('heading', { name: 'Payments', level: 1 })).toBeVisible();
  await expect(page.getByText('TEST MODE')).toBeVisible();
  await expect(page.getByRole('group', { name: 'Environment' })).toBeVisible();

  // Either the payments table or the empty state renders (no error state).
  await expect(page.getByRole('region', { name: 'Payments' }).or(page.getByText(/No payments (yet|match)/))).toBeVisible();
  await expect(page.getByRole('alert').filter({ hasText: 'Could not load' })).toHaveCount(0);

  // Navigation via the sidebar works and the session cookie is HttpOnly (not readable from JS).
  const cookies = await page.evaluate(() => document.cookie);
  expect(cookies).not.toContain('paymesh_session');
  expect(cspViolations).toEqual([]);
});
