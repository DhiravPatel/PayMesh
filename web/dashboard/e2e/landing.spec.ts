import { expect, expectAccessible, test } from './support/fixtures';

// The public landing page: a second page of the dashboard build, served by the Go binary at the
// site root (internal/api/static.go, serveLanding). It needs no session.

test('landing page renders under the strict CSP, meets WCAG 2.2 AA and leads to the dashboard', async ({ page }) => {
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

  // Code samples: tabs switch with the keyboard and show this installation's address.
  const curl = page.getByRole('tab', { name: 'cURL' });
  await curl.focus();
  await page.keyboard.press('ArrowRight');
  await expect(page.getByRole('tab', { name: 'Node.js' })).toHaveAttribute('aria-selected', 'true');
  const panel = page.getByRole('tabpanel');
  await expect(panel).toContainText('@paymesh/node');
  await expect(panel).toContainText(new URL(page.url()).origin);

  // Sandbox explorer: choosing an amount shows that scenario's outcome.
  await page.getByRole('button', { name: /Declined/ }).click();
  await expect(page.locator('#lab-steps')).toContainText('Status: failed');
  await expect(page.locator('#lab-amount')).toHaveText('250001');
  await expectAccessible(page, 'landing page after interaction');
  // Checked here, before leaving the page: the dashboard's own session probe answers 401 to a
  // signed-out visitor, which the browser logs as an error.
  expect(problems, 'console errors on the landing page (CSP violations included)').toEqual([]);

  // The call to action opens the dashboard, which asks a signed-out visitor to sign in.
  await page.getByRole('link', { name: 'Open the dashboard' }).first().click();
  await expect(page.getByRole('heading', { name: 'Sign in to your dashboard' })).toBeVisible();
  // The sign-in page links back.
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
