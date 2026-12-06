import { as, expect, expectAccessible, openDashboard, test, uid } from './support/fixtures';

// Phase 8 exit (spec 17.1): connections wizard (sandbox connection).
test.use({ storageState: as('owner') });

test('add connection wizard creates a sandbox connection', async ({ page }) => {
  await openDashboard(page, '/providers', 'Providers');
  await expectAccessible(page, 'providers');
  await page.getByRole('link', { name: 'Add connection' }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'Add connection' })).toBeVisible();
  await expectAccessible(page, 'connection wizard step 1');

  await page.getByRole('radio', { name: /PayMesh Sandbox/ }).check();
  const name = uid('Sandbox E2E');
  for (let step = 0; step < 6; step++) {
    const create = page.getByRole('button', { name: 'Create connection' });
    if (await create.isVisible()) break;
    const display = page.getByLabel('Display name');
    if (await display.isVisible()) await display.fill(name);
    // Fill any required credential field the adapter declares.
    for (const input of await page.locator('form input[required]:not([type=radio]):not([type=checkbox])').all()) {
      if (!(await input.inputValue())) await input.fill('whsec_e2e_0123456789abcdef0123456789');
    }
    await page.getByRole('button', { name: 'Continue' }).click();
    await expectAccessible(page, `connection wizard step ${step + 2}`);
  }
  await page.getByRole('button', { name: 'Create connection' }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'Connection created' })).toBeVisible();
  await expectAccessible(page, 'connection created');

  await openDashboard(page, '/providers', 'Providers');
  await expect(page.getByRole('link', { name })).toBeVisible();
});
