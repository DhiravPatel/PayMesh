import { expect, expectAccessible, test } from './support/fixtures';

// The public Help page: the third page of the dashboard build, served by the Go binary at /help
// (internal/api/static.go, serveHelp). It needs no session. It walks through the setup and
// offers the production setup guide, a PDF among the dashboard's files.

const guidePath = '/dashboard/paymesh-production-setup-guide.pdf';

test('help page: reached from the landing navbar, renders under the strict CSP, meets WCAG 2.2 AA and offers the PDF guide', async ({ page }) => {
  const problems: string[] = [];
  page.on('console', (msg) => {
    if (msg.type() === 'error') problems.push(msg.text());
  });
  page.on('pageerror', (err) => problems.push(err.message));
  await page.emulateMedia({ reducedMotion: 'reduce' });

  // The landing page's navbar leads here.
  await page.goto('/');
  await page.getByRole('navigation', { name: 'Sections' }).getByRole('link', { name: 'Help' }).click();
  await expect(page).toHaveURL(/\/help$/);
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Set up PayMesh, start to finish.');
  await expect(page.getByRole('navigation', { name: 'Site' }).getByRole('link', { name: 'Help' })).toHaveAttribute('aria-current', 'page');

  const res = await page.goto('/help');
  expect(res?.status()).toBe(200);
  expect(res?.headers()['content-security-policy']).toContain("script-src 'self'");
  expect(res?.headers()['x-frame-options']).toBe('DENY');
  await expectAccessible(page, 'help page');

  // Seven numbered steps, each one a section the setup route links to.
  const route = page.locator('.route__list a');
  await expect(route).toHaveCount(7);
  for (const href of await route.evaluateAll((links) => links.map((a) => a.getAttribute('href') ?? ''))) {
    await expect(page.locator(href)).toHaveCount(1);
  }
  await expect(page.getByRole('heading', { level: 3, name: 'Start PayMesh' })).toBeVisible();
  await expect(page.getByRole('heading', { level: 3, name: 'Go live' })).toBeAttached();

  // The side rail follows the reader.
  const rail = page.getByRole('navigation', { name: 'Setup steps' });
  await rail.getByRole('link', { name: /Test payment/ }).click();
  await expect(page.locator('#step-3')).toBeInViewport();
  await expect(rail.locator('a[aria-current]')).toHaveText(/Test payment/);

  // Commands can be copied (the buttons appear only when the page's script runs).
  const copy = page.locator('#step-2').getByRole('button', { name: 'Copy' }).last();
  await page.context().grantPermissions(['clipboard-read', 'clipboard-write']);
  await copy.click();
  await expect(page.locator('#copy-status')).toHaveText('Copied to the clipboard.');
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe('export PAYMESH_SECRET_KEY=sk_test_...');

  // Troubleshooting answers open in place.
  const trouble = page.locator('.faq details').first();
  await trouble.locator('summary').click();
  await expect(trouble.locator('p')).toBeVisible();
  await expectAccessible(page, 'help page after interaction');

  // The guide: stated size, a download link, and a real PDF behind it.
  await expect(page.locator('#pdf-meta')).toHaveText(/^PDF · A4 · \d+ pages · [\d.]+ (KB|MB)$/);
  const download = page.getByRole('link', { name: 'Download the guide (PDF)' });
  await expect(download).toHaveAttribute('href', guidePath);
  await expect(download).toHaveAttribute('download', '');
  const [file] = await Promise.all([page.waitForEvent('download'), download.click()]);
  expect(file.suggestedFilename()).toBe('paymesh-production-setup-guide.pdf');
  const pdf = await page.request.get(guidePath);
  expect(pdf.status()).toBe(200);
  expect(pdf.headers()['content-type']).toBe('application/pdf');
  const body = await pdf.body();
  expect(body.subarray(0, 5).toString('latin1')).toBe('%PDF-');
  expect(body.length).toBeGreaterThan(100_000);

  expect(problems, 'console errors on the help page (CSP violations included)').toEqual([]);

  // A trailing slash still finds the page. Like the landing page, it has no account buttons
  // (PayMesh is open source; the steps name the reader's own dashboard address instead).
  await page.goto('/help/');
  await expect(page).toHaveURL(/\/help$/);
  await expect(page.getByRole('link', { name: /sign in|dashboard/i })).toHaveCount(0);
  await expect(page.locator('#step-2')).toContainText('http://localhost:8080/dashboard/');
});

test('help page on a phone: Help stays in the navbar, the setup route is the table of contents, nothing scrolls sideways', async ({ page }) => {
  await page.emulateMedia({ reducedMotion: 'reduce' });
  for (const width of [390, 320]) {
    await page.setViewportSize({ width, height: 844 });
    for (const path of ['/', '/help']) {
      await page.goto(path);
      await expect(page.locator('.nav__links').getByRole('link', { name: 'Help' })).toBeVisible();
      expect(
        await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth),
        `${path} at ${width} px scrolls sideways`,
      ).toBeLessThanOrEqual(0);
    }
  }
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto('/help');
  await expect(page.getByRole('navigation', { name: 'Setup steps' })).toBeHidden();
  await page.locator('.route__list').getByRole('link', { name: /Receive webhooks/ }).click();
  await expect(page.locator('#step-5')).toBeInViewport();
  await expectAccessible(page, 'help page at 390 px');
});
