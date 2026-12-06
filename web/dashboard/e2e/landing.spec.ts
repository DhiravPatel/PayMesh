import { expect, expectAccessible, test } from './support/fixtures';

// The public landing page: a second page of the dashboard build, served by the Go binary at the
// site root (internal/api/static.go, serveLanding). It needs no session.

test('landing page renders under the strict CSP, meets WCAG 2.2 AA and leads to the setup guide', async ({ page }) => {
  const problems: string[] = [];
  page.on('console', (msg) => {
    if (msg.type() === 'error') problems.push(msg.text());
  });
  page.on('pageerror', (err) => problems.push(err.message));

  // Motion is decorative; with it reduced, every section is visible at once for the audit.
  await page.emulateMedia({ reducedMotion: 'reduce' });
  const res = await page.goto('/');
  expect(res?.status()).toBe(200);
  expect(res?.headers()['content-security-policy']).toContain("script-src 'self'");
  await expect(page.getByRole('heading', { level: 1 })).toContainText('One API.');
  await expectAccessible(page, 'landing page');

  // Gateway switch: choosing a gateway (keyboard) moves the traffic to it, and taking the
  // active gateway down fails over to the next healthy one.
  await expect(page.locator('#sw-gw-0')).toHaveAttribute('data-state', 'active');
  await page.getByRole('radio', { name: /Razorpay/ }).focus();
  await page.keyboard.press('ArrowDown');
  await expect(page.getByRole('radio', { name: /Cashfree/ })).toBeChecked();
  await expect(page.locator('#sw-gw-1')).toHaveAttribute('data-state', 'active');
  await expect(page.locator('#sw-gw-0')).toHaveAttribute('data-state', 'standby');
  await expect(page.locator('#sw-flap')).toHaveText('CASHFREE');
  await page.getByRole('button', { name: 'Take Cashfree down' }).click();
  await expect(page.locator('#sw-gw-1')).toHaveAttribute('data-state', 'down');
  await expect(page.locator('#sw-gw-2')).toHaveAttribute('data-state', 'active');
  await expect(page.locator('#sw-badge')).toHaveText('Cashfree down · using Stripe');
  await expect(page.locator('#sw-switches')).toHaveText('2');
  await expect(page.locator('#sw-live')).toContainText('payments switched to Stripe');
  await expect(page.getByRole('button', { name: 'Take Stripe down' })).toBeVisible();

  // Sandbox explorer: choosing an amount shows that scenario's outcome.
  await page.getByRole('button', { name: /Declined/ }).click();
  await expect(page.locator('#lab-steps')).toContainText('Status: failed');
  await expect(page.locator('#lab-amount')).toHaveText('250001');
  await expectAccessible(page, 'landing page after interaction');
  // Checked here, before leaving the page: the dashboard's own session probe answers 401 to a
  // signed-out visitor, which the browser logs as an error.
  expect(problems, 'console errors on the landing page (CSP violations included)').toEqual([]);

  // PayMesh is open source: the public page has no account buttons, only the way to set it up.
  await expect(page.getByRole('link', { name: /sign in|dashboard/i })).toHaveCount(0);
  for (const name of ['How it works', 'Features', 'Gateways', 'Sandbox', 'Security', 'Help']) {
    await expect(page.locator('.nav__links').getByRole('link', { name, exact: true })).toBeVisible();
  }
  await page.getByRole('link', { name: 'Get started' }).click();
  await expect(page).toHaveURL(/\/help$/);
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Set up PayMesh, start to finish.');

  // The dashboard of an installation is still at /dashboard/, and its sign-in page links back.
  await page.goto('/dashboard/');
  await expect(page.getByRole('heading', { name: 'Sign in to your dashboard' })).toBeVisible();
  await page.getByRole('link', { name: 'See what it does' }).click();
  await expect(page).toHaveURL(/\/$/);
  await expect(page.getByRole('heading', { level: 1 })).toContainText('One API.');
});

test('landing page animations run without errors when motion is allowed', async ({ page }) => {
  const problems: string[] = [];
  page.on('console', (msg) => {
    if (msg.type() === 'error') problems.push(msg.text());
  });
  page.on('pageerror', (err) => problems.push(err.message));

  await page.emulateMedia({ reducedMotion: 'no-preference' });
  await page.goto('/');
  // The routing story writes to the event log and moves dots along the wires.
  await expect(page.locator('#flow-log li').last()).toContainText(/razorpay|cashfree/);
  await expect(page.locator('#flow-badge')).toHaveText('1 breaker open', { timeout: 30_000 });
  await expect(page.locator('#p-0')).toHaveAttribute('data-state', 'down');
  // Scrolling reveals the sections below the fold and runs the counters to their values.
  await page.locator('#features').scrollIntoViewIfNeeded();
  await expect(page.locator('.stat__num').nth(1)).toHaveText('170');
  await expect(page.locator('#features .card').first()).toHaveClass(/is-in/);
  await expect(page.locator('#nav')).toHaveClass(/is-stuck/);
  expect(problems, 'console errors (CSP violations included)').toEqual([]);
});
