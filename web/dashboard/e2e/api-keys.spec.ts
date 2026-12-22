import { as, expect, expectAccessible, openDashboard, test, uid } from './support/fixtures';

// Phase 8 exit (spec 17.1): API keys (create, roll, revoke).
test.use({ storageState: as('owner') });

test('create, roll and revoke a restricted API key', async ({ page }) => {
  await openDashboard(page, '/developers/api-keys', 'Developers');
  await expectAccessible(page, 'API keys');

  const name = uid('E2E key');
  await page.getByRole('button', { name: 'Create API key' }).click();
  const dialog = page.getByRole('dialog', { name: 'Create test API key' });
  await dialog.getByLabel('Name').fill(name);
  await expectAccessible(page, 'create API key dialog');
  await dialog.getByRole('button', { name: /Create/ }).click();

  const secret = page.getByRole('dialog', { name: 'Your new API key' });
  await expect(secret.getByTestId('secret-value')).toHaveText(/^rk_test_/);
  await secret.getByLabel('I have stored this secret somewhere safe').check();
  await secret.getByRole('button', { name: 'Done' }).click();

  const row = page.getByRole('row').filter({ hasText: name });
  await expect(row).toContainText('Active');

  // Phase 59: set a daily refund limit after creation, then remove it again.
  await row.getByRole('button', { name: `Edit ${name}` }).click();
  const edit = page.getByRole('dialog', { name: `Edit key “${name}”` });
  await expect(edit.getByRole('button', { name: 'Save changes' })).toBeDisabled();
  await edit.getByLabel(/^Daily refund limit/).fill('2500');
  await expectAccessible(page, 'edit API key dialog');
  await edit.getByRole('button', { name: 'Save changes' }).click();
  await expect(edit).toBeHidden();
  await expect(row).toContainText('2,500');
  await row.getByRole('button', { name: `Edit ${name}` }).click();
  await edit.getByLabel(/^Daily refund limit/).fill('');
  await edit.getByRole('button', { name: 'Save changes' }).click();
  await expect(edit).toBeHidden();
  await expect(row).not.toContainText('2,500');

  await row.getByRole('button', { name: 'Roll' }).click();
  await page.getByRole('dialog', { name: `Roll key “${name}”` }).getByRole('button', { name: /Roll/ }).click();
  const rolled = page.getByRole('dialog', { name: 'Your new API key' });
  await expect(rolled.getByTestId('secret-value')).toHaveText(/^rk_test_/);
  await rolled.getByLabel('I have stored this secret somewhere safe').check();
  await rolled.getByRole('button', { name: 'Done' }).click();
  await expect(page.getByRole('row').filter({ hasText: name })).toHaveCount(2);

  // The old key still works during the overlap, so it can be revoked too.
  for (const [i, status] of ['Expiring', 'Active'].entries()) {
    await row.filter({ hasText: status }).getByRole('button', { name: 'Revoke' }).click();
    await page.getByRole('dialog', { name: `Revoke key “${name}”` }).getByRole('button', { name: /Revoke/ }).click();
    await expect(row.filter({ hasText: 'Revoked' })).toHaveCount(i + 1);
  }
  await expectAccessible(page, 'API keys after roll and revoke');
});
