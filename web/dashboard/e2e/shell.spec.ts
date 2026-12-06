import { as, expect, expectAccessible, openDashboard, sandboxPayment, test } from './support/fixtures';

// The application shell (sidebar, header, Home) on a desktop and on a phone, in both modes.
// It never signs out: the owner session is shared with the other specs.
test.use({ storageState: as('owner') });

test('shell: Home charts the day, live mode is labelled, and the phone drawer carries navigation and sign out', async ({ page, api }) => {
  await sandboxPayment(api, page);

  await openDashboard(page, '/', 'Home');
  const nav = page.getByRole('navigation', { name: 'Main' });
  await expect(nav.getByRole('link', { name: 'Home' })).toHaveAttribute('aria-current', 'page');
  await expect(page.getByRole('img', { name: /Payments created per hour, last 24 hours/ })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Sign out' })).toBeVisible();

  // Spec 14.4: live mode has its own header colour and a text label.
  const header = page.locator('header.header');
  const testColour = await header.evaluate((el) => getComputedStyle(el).backgroundColor);
  await page.getByRole('button', { name: 'Live' }).click();
  await expect(page.getByText('LIVE MODE', { exact: true })).toBeVisible();
  await expect(page.getByRole('heading', { level: 1, name: 'Home' })).toBeVisible();
  expect(await header.evaluate((el) => getComputedStyle(el).backgroundColor)).not.toBe(testColour);
  await expectAccessible(page, 'home in live mode');
  await page.getByRole('button', { name: 'Test' }).click();
  await expect(page.getByText('TEST MODE', { exact: true })).toBeVisible();

  // Phone: the account switcher keeps its name, the sidebar becomes a drawer, nothing scrolls sideways.
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(page.getByLabel('Account')).toBeVisible();
  await expect(page.getByRole('button', { name: 'Sign out' })).toBeHidden();
  await expectAccessible(page, 'home at 390 px');
  await page.getByRole('button', { name: 'Menu' }).click();
  await expect(page.getByRole('button', { name: 'Sign out' })).toBeVisible();
  await expectAccessible(page, 'navigation drawer at 390 px');
  await nav.getByRole('link', { name: 'Payments' }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'Payments' })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Sign out' })).toBeHidden();
  expect(await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBeLessThanOrEqual(0);
});
