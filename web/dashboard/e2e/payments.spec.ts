import { as, approveSandboxPayment, expect, expectAccessible, openDashboard, sandboxPayment, test } from './support/fixtures';

// Phase 8 exit (spec 17.1): payments explorer + payment timeline.
test.use({ storageState: as('owner') });

test('payments explorer finds a sandbox payment and shows its attempt timeline', async ({ page, api }) => {
  const pay = await sandboxPayment(api, page);
  await approveSandboxPayment(api, page, pay.id);

  await openDashboard(page, '/', /./);
  await expectAccessible(page, 'home');

  await openDashboard(page, '/payments', 'Payments');
  await expect(page.getByRole('link', { name: pay.id })).toBeVisible();
  await expectAccessible(page, 'payments explorer');

  // Search by PayMesh ID opens the payment.
  await page.getByLabel('Search by PayMesh ID or order ID').fill(pay.id);
  await page.getByRole('button', { name: 'Search' }).click();
  await expect(page).toHaveURL(new RegExp(`/payments/${pay.id}`));
  await expect(page.getByRole('heading', { level: 1 })).toContainText(/₹|INR|1,250/);

  const timeline = page.getByRole('list', { name: 'Attempt timeline' });
  await expect(timeline).toBeVisible();
  await expect(timeline.getByRole('listitem').first()).toBeVisible();
  await expect(timeline).toContainText(/succeeded/i);
  await expectAccessible(page, 'payment detail (timeline)');
});
