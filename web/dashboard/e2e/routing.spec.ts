import { as, expect, expectAccessible, openDashboard, test, uid } from './support/fixtures';

// Phase 8 exit (spec 17.1): routing editor + simulator.
test.use({ storageState: as('owner') });

test('routing editor saves and activates a policy; the simulator explains a decision', async ({ page }) => {
  await openDashboard(page, '/routing', 'Routing');
  await expectAccessible(page, 'routing policies');
  await page.getByRole('link', { name: 'New policy' }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'New routing policy' })).toBeVisible();
  await expectAccessible(page, 'routing editor (new)');

  const name = uid('e2e-policy');
  await page.getByLabel('Policy name').fill(name);
  await page.getByRole('button', { name: 'Create policy' }).click();
  await expect(page).toHaveURL(/\/routing\/rtp_/);
  await expect(page.getByRole('heading', { level: 1, name })).toBeVisible();

  const activate = page.getByRole('button', { name: /^Activate/ }).first();
  await activate.click();
  await page.getByRole('dialog').getByRole('button', { name: /^Activate/ }).click();
  await expect(page.getByText(/Version 1 is now active/)).toBeVisible();
  await expectAccessible(page, 'routing editor (saved policy)');

  await page.getByRole('tab', { name: 'Simulate' }).click();
  await expectAccessible(page, 'routing simulator');
  await page.getByLabel(/^Amount/).fill('1500');
  await page.getByRole('button', { name: 'Simulate' }).click();
  await expect(page.getByRole('heading', { name: 'Simulation result (nothing was created)' })).toBeVisible();
  await expect(page.getByText(/Sandbox/).first()).toBeVisible();
  await expectAccessible(page, 'routing simulator result');
});
