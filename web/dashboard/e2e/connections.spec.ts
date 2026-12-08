import { approveSandboxPayment, as, expect, expectAccessible, openDashboard, test, uid } from './support/fixtures';

// Phase 8 exit (spec 17.1): connections wizard (sandbox connection).
test.use({ storageState: as('owner') });

test('add connection wizard creates a sandbox connection, and a test payment proves it', async ({ page, api }) => {
  test.setTimeout(120_000);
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

  // Prove it: a payment through this connection only, its webhook, a status lookup and a refund.
  await page.getByRole('link', { name: 'Open connection and test it' }).click();
  const check = page.getByRole('region', { name: 'Connection check' });
  const step = (label: string) => check.getByRole('row').filter({ hasText: label });
  await expect(step('Keys accepted')).toContainText('Passed');
  await expect(step('Payment taken')).toContainText('Pending');
  await check.getByRole('button', { name: 'Make a test payment' }).click();
  const dialog = page.getByRole('dialog', { name: 'Make a test payment' });
  await expectAccessible(page, 'test payment dialog');
  await dialog.getByRole('button', { name: 'Continue' }).click();
  const popup = page.waitForEvent('popup');
  await dialog.getByRole('link', { name: 'Open the payment page' }).click();
  const pay = await popup;
  await expect(pay).toHaveURL(/\/checkout\/cs_[^?]+$/);
  const session = pay.url().split('/').pop()!;
  await pay.getByRole('radio', { name: 'UPI', exact: true }).check();
  await pay.getByRole('radio', { name: 'Pay with a UPI app on this device' }).check();
  await pay.getByRole('button', { name: /^Pay / }).click();
  await expect(pay.getByRole('heading', { name: 'Approve in your UPI app' })).toBeVisible();
  const { payment_id } = (await (await api.get(`/v1/checkout/sessions/${session}`)).json()) as { payment_id: string };
  await approveSandboxPayment(api, pay, payment_id);
  await pay.close();
  await dialog.getByRole('button', { name: 'Close', exact: true }).click();
  await expect(step('Payment taken')).toContainText('Passed', { timeout: 30_000 });
  await expect(step('Webhook received')).toContainText('Passed', { timeout: 30_000 });
  const ask = check.getByRole('button', { name: 'Ask the provider now' });
  if (await ask.isVisible()) await ask.click();
  await expect(step('Status lookup answered')).toContainText('Passed', { timeout: 30_000 });
  await expectAccessible(page, 'connection check');
  await check.getByRole('link', { name: 'Open the payment to refund it' }).click();
  await page.getByRole('button', { name: 'Refund', exact: true }).click();
  await page.getByRole('button', { name: 'Review refund' }).click();
  await page.getByRole('dialog').getByRole('button', { name: /^Refund/ }).click();
  await expect(page.getByRole('dialog')).toBeHidden();

  await openDashboard(page, '/providers', 'Providers');
  await expect(page.getByRole('row').filter({ has: page.getByRole('link', { name }) })).toContainText('Passed', { timeout: 30_000 });
});
